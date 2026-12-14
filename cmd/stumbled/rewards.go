package main

// Stumble Guys cosmetics backed by OpenPak Rewards (openpak/prds#141).
//
// Rewards is the authority for what a player owns and has equipped. This service stays a thin
// adapter: it reads GET /internal/v1/adapter/inventory for the player's Switch BAAS identity,
// caches for 60 s (with ETag revalidation and immediate invalidation on the account core's
// entitlement_changed event), and writes equip choices through to PUT /internal/v1/adapter/equipped.
// A Rewards outage falls back to the cached copy for up to 24 h, then the starter base set;
// login is never blocked and ownership is never fabricated.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	rewardsGame = "stumble-guys"

	defaultSkin      = "SKIN1"
	defaultColor     = "COLOR1"
	defaultAnimation = "animation1"
	defaultFootsteps = "footsteps_smoke"
	defaultEmote1    = "emote_cry"
	defaultEmote2    = "emote_hi"
	defaultEmote3    = "emote_gg"
	defaultEmote4    = "emote_haha"
)

var (
	baseSkins      = []string{defaultSkin}
	baseFootsteps  = []string{defaultFootsteps}
	baseAnimations = []string{defaultAnimation}
	baseEmotes     = []string{"emote_cry", "emote_gg", "emote_haha", "emote_happy", "emote_hi"}

	errNotOwned = errors.New("cosmetic not owned")
	errFrozen   = errors.New("rewards account frozen")
)

// equippedCosmetics mirrors Stumble.Common.Runtime.Dto.UserEquippedCosmetics.UserEquippedCosmeticsDto.
type equippedCosmetics struct {
	Skin         string  `json:"Skin"`
	Color        string  `json:"Color"`
	Animation    string  `json:"Animation"`
	Footsteps    string  `json:"Footsteps"`
	Emote1       string  `json:"Emote1"`
	Emote2       string  `json:"Emote2"`
	Emote3       string  `json:"Emote3"`
	Emote4       string  `json:"Emote4"`
	ActionEmote1 *string `json:"ActionEmote1"`
	ActionEmote2 *string `json:"ActionEmote2"`
	ActionEmote3 *string `json:"ActionEmote3"`
	ActionEmote4 *string `json:"ActionEmote4"`
}

// equippedUpdateResponse mirrors Stumble.Common.Runtime.Dto.UserEquippedCosmetics.Response.UserEquippedCosmeticsUpdateResponse.
type equippedUpdateResponse struct {
	EquippedCosmetics equippedCosmetics `json:"EquippedCosmetics"`
	PhotonJwt         string            `json:"PhotonJwt"`
}

func defaultEquipped() equippedCosmetics {
	return equippedCosmetics{
		Skin:      defaultSkin,
		Color:     defaultColor,
		Animation: defaultAnimation,
		Footsteps: defaultFootsteps,
		Emote1:    defaultEmote1,
		Emote2:    defaultEmote2,
		Emote3:    defaultEmote3,
		Emote4:    defaultEmote4,
	}
}

// cosmeticsInventory is the player's effective Stumble Guys inventory (starter base + Rewards owned).
type cosmeticsInventory struct {
	walletFresh bool
	Account     string
	Balance     int64
	Rev         int64
	Frozen      bool
	ETag        string
	Skins       []string
	Footsteps   []string
	Animations  []string
	Emotes      []string
	Equipped    map[string]string
}

func defaultInventory() cosmeticsInventory {
	return cosmeticsInventory{
		Skins:      append([]string(nil), baseSkins...),
		Footsteps:  append([]string(nil), baseFootsteps...),
		Animations: append([]string(nil), baseAnimations...),
		Emotes:     append([]string(nil), baseEmotes...),
		Equipped:   map[string]string{},
	}
}

func (c cosmeticsInventory) clone() cosmeticsInventory {
	out := c
	out.Skins = append([]string(nil), c.Skins...)
	out.Footsteps = append([]string(nil), c.Footsteps...)
	out.Animations = append([]string(nil), c.Animations...)
	out.Emotes = append([]string(nil), c.Emotes...)
	out.Equipped = make(map[string]string, len(c.Equipped))
	for k, v := range c.Equipped {
		out.Equipped[k] = v
	}
	return out
}

func (c cosmeticsInventory) owns(slotType, ref string) bool {
	if ref == "" {
		return false
	}
	var list []string
	switch slotType {
	case "skin":
		list = c.Skins
	case "footsteps":
		list = c.Footsteps
	case "animation":
		list = c.Animations
	case "emote":
		list = c.Emotes
	default:
		return false
	}
	for _, x := range list {
		if x == ref {
			return true
		}
	}
	return false
}

// rewardsWireInventory matches Rewards' GET /internal/v1/adapter/inventory response.
type rewardsWireInventory struct {
	Account  string            `json:"account"`
	Balance  int64             `json:"balance"`
	Rev      int64             `json:"rev"`
	Frozen   bool              `json:"frozen"`
	Owned    []rewardsGameItem `json:"owned"`
	Equipped map[string]string `json:"equipped"`
	Base     []rewardsGameItem `json:"base"`
}

type rewardsGameItem struct {
	GameRef string `json:"game_ref"`
	Slot    string `json:"slot"`
}

func buildInventory(w rewardsWireInventory, etag string) cosmeticsInventory {
	inv := cosmeticsInventory{
		Account:  strings.ToLower(w.Account),
		Balance:  w.Balance,
		Rev:      w.Rev,
		Frozen:   w.Frozen,
		ETag:     etag,
		Equipped: map[string]string{},
	}
	for k, v := range w.Equipped {
		if v != "" {
			inv.Equipped[k] = v
		}
	}
	skins := map[string]bool{}
	steps := map[string]bool{}
	anims := map[string]bool{}
	emotes := map[string]bool{}
	for _, x := range baseSkins {
		skins[x] = true
	}
	for _, x := range baseFootsteps {
		steps[x] = true
	}
	for _, x := range baseAnimations {
		anims[x] = true
	}
	for _, x := range baseEmotes {
		emotes[x] = true
	}
	add := func(slot, ref string) {
		if ref == "" {
			return
		}
		switch slot {
		case "skin":
			skins[ref] = true
		case "footsteps":
			steps[ref] = true
		case "animation":
			anims[ref] = true
		case "emote":
			emotes[ref] = true
		}
	}
	for _, b := range w.Base {
		add(b.Slot, b.GameRef)
	}
	if !w.Frozen {
		for _, o := range w.Owned {
			add(o.Slot, o.GameRef)
		}
	}
	inv.Skins = sortedKeys(skins)
	inv.Footsteps = sortedKeys(steps)
	inv.Animations = sortedKeys(anims)
	inv.Emotes = sortedKeys(emotes)
	return inv
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// resolveEquipped builds the validated UserEquippedCosmeticsDto from cached local state plus
// authoritative Rewards state. Rewards equipped slots take precedence, and any slot whose item
// is no longer owned (revoked or frozen) falls back to its starter default.
func resolveEquipped(cached json.RawMessage, inv cosmeticsInventory) equippedCosmetics {
	eq := defaultEquipped()
	if len(cached) > 0 {
		var c equippedCosmetics
		if json.Unmarshal(cached, &c) == nil {
			if c.Skin != "" {
				eq.Skin = c.Skin
			}
			if c.Color != "" {
				eq.Color = c.Color
			}
			if c.Animation != "" {
				eq.Animation = c.Animation
			}
			if c.Footsteps != "" {
				eq.Footsteps = c.Footsteps
			}
			if c.Emote1 != "" {
				eq.Emote1 = c.Emote1
			}
			if c.Emote2 != "" {
				eq.Emote2 = c.Emote2
			}
			if c.Emote3 != "" {
				eq.Emote3 = c.Emote3
			}
			if c.Emote4 != "" {
				eq.Emote4 = c.Emote4
			}
			eq.ActionEmote1 = c.ActionEmote1
			eq.ActionEmote2 = c.ActionEmote2
			eq.ActionEmote3 = c.ActionEmote3
			eq.ActionEmote4 = c.ActionEmote4
		}
	}
	if v := inv.Equipped["skin"]; v != "" {
		eq.Skin = v
	}
	if v := inv.Equipped["footsteps"]; v != "" {
		eq.Footsteps = v
	}
	if v := inv.Equipped["animation"]; v != "" {
		eq.Animation = v
	}
	if v := inv.Equipped["emote:1"]; v != "" {
		eq.Emote1 = v
	}
	if v := inv.Equipped["emote:2"]; v != "" {
		eq.Emote2 = v
	}
	if v := inv.Equipped["emote:3"]; v != "" {
		eq.Emote3 = v
	}
	if v := inv.Equipped["emote:4"]; v != "" {
		eq.Emote4 = v
	}
	return validateEquipped(eq, inv)
}

func validateEquipped(eq equippedCosmetics, inv cosmeticsInventory) equippedCosmetics {
	if !inv.owns("skin", eq.Skin) {
		eq.Skin = defaultSkin
	}
	if eq.Color == "" {
		eq.Color = defaultColor
	}
	if !inv.owns("animation", eq.Animation) {
		eq.Animation = defaultAnimation
	}
	if !inv.owns("footsteps", eq.Footsteps) {
		eq.Footsteps = defaultFootsteps
	}
	if !inv.owns("emote", eq.Emote1) {
		eq.Emote1 = defaultEmote1
	}
	if !inv.owns("emote", eq.Emote2) {
		eq.Emote2 = defaultEmote2
	}
	if !inv.owns("emote", eq.Emote3) {
		eq.Emote3 = defaultEmote3
	}
	if !inv.owns("emote", eq.Emote4) {
		eq.Emote4 = defaultEmote4
	}
	return eq
}

type invCacheEntry struct {
	inv   cosmeticsInventory
	fresh time.Time
	stale time.Time
}

type rewardsInventory struct {
	base, key string
	http      *http.Client
	now       func() time.Time
	mu        sync.Mutex
	by        map[string]invCacheEntry // lowercase BAAS subject -> cached inventory
}

// newRewardsInventory reads REWARDS_EVENTS_URL / REWARDS_EVENTS_KEY (matching kleid) with
// STUMBLE_REWARDS_URL / STUMBLE_REWARDS_KEY fallbacks. Returns nil when unconfigured.
func newRewardsInventory() *rewardsInventory {
	base := firstNonEmpty(os.Getenv("REWARDS_EVENTS_URL"), os.Getenv("STUMBLE_REWARDS_URL"))
	key := firstNonEmpty(
		os.Getenv("REWARDS_EVENTS_KEY"),
		readSecretFile(os.Getenv("REWARDS_EVENTS_KEY_FILE")),
		os.Getenv("STUMBLE_REWARDS_KEY"),
		readSecretFile(os.Getenv("STUMBLE_REWARDS_KEY_FILE")),
	)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || key == "" {
		return nil
	}
	return newRewardsInventoryClient(base, key, nil)
}

func newRewardsInventoryClient(base, key string, hc *http.Client) *rewardsInventory {
	if hc == nil {
		hc = &http.Client{Timeout: 4 * time.Second}
	}
	return &rewardsInventory{
		base: strings.TrimRight(base, "/"),
		key:  key,
		http: hc,
		now:  time.Now,
		by:   map[string]invCacheEntry{},
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func readSecretFile(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// inventory returns the player's Stumble Guys cosmetics inventory (starter base + Rewards owned).
// Uses a 60 s cache with ETag revalidation and falls back to stale cache (up to 24 h) or the
// starter base set if Rewards is unreachable.
func (r *rewardsInventory) inventory(ctx context.Context, baas string) cosmeticsInventory {
	return r.lookup(ctx, baas, false)
}

func (r *rewardsInventory) lookup(ctx context.Context, baas string, refresh bool) cosmeticsInventory {
	if r == nil {
		return defaultInventory()
	}
	subj := strings.ToLower(strings.TrimSpace(baas))
	if subj == "" || strings.HasPrefix(subj, "device:") {
		return defaultInventory()
	}
	r.mu.Lock()
	e, ok := r.by[subj]
	r.mu.Unlock()
	now := r.now()
	if !refresh && ok && now.Before(e.fresh) {
		return e.inv.clone()
	}
	var etag string
	if ok {
		etag = e.inv.ETag
	}
	inv, notModified, err := r.fetch(ctx, subj, etag)
	if err != nil {
		log.Printf("[stumble] rewards inventory: %v", err)
		if ok && now.Before(e.stale) {
			stale := e.inv.clone()
			stale.Balance = 0
			stale.walletFresh = false
			return stale
		}
		return defaultInventory()
	}
	if notModified && ok {
		inv = e.inv
	}
	inv.walletFresh = true
	r.mu.Lock()
	if len(r.by) > 20000 {
		r.by = map[string]invCacheEntry{}
	}
	r.by[subj] = invCacheEntry{
		inv:   inv,
		fresh: now.Add(time.Minute),
		stale: now.Add(24 * time.Hour),
	}
	r.mu.Unlock()
	return inv.clone()
}

func (r *rewardsInventory) fetch(ctx context.Context, subj, etag string) (cosmeticsInventory, bool, error) {
	q := url.Values{"namespace": {"switch"}, "subject": {subj}, "game": {rewardsGame}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/internal/v1/adapter/inventory?"+q.Encode(), nil)
	if err != nil {
		return cosmeticsInventory{}, false, err
	}
	req.Header.Set("X-Internal-Key", r.key)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return cosmeticsInventory{}, false, fmt.Errorf("rewards unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return cosmeticsInventory{}, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return cosmeticsInventory{}, false, fmt.Errorf("rewards answered %d", resp.StatusCode)
	}
	var wire rewardsWireInventory
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&wire); err != nil {
		return cosmeticsInventory{}, false, fmt.Errorf("rewards reply: %w", err)
	}
	return buildInventory(wire, resp.Header.Get("ETag")), false, nil
}

// equip writes one slot choice through to Rewards PUT /internal/v1/adapter/equipped.
func (r *rewardsInventory) equip(ctx context.Context, baas, slot, gameRef string) (cosmeticsInventory, int, error) {
	subj := strings.ToLower(strings.TrimSpace(baas))
	payload, _ := json.Marshal(map[string]string{
		"namespace": "switch",
		"subject":   subj,
		"game":      rewardsGame,
		"slot":      slot,
		"game_ref":  gameRef,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.base+"/internal/v1/adapter/equipped", bytes.NewReader(payload))
	if err != nil {
		return cosmeticsInventory{}, 0, err
	}
	req.Header.Set("X-Internal-Key", r.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return cosmeticsInventory{}, 0, fmt.Errorf("rewards unreachable: %w", err)
	}
	defer resp.Body.Close()
	now := r.now()
	switch resp.StatusCode {
	case http.StatusOK:
		var wire rewardsWireInventory
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&wire); err != nil {
			r.dropSubject(subj)
			return cosmeticsInventory{}, resp.StatusCode, fmt.Errorf("rewards equip reply: %w", err)
		}
		inv := buildInventory(wire, "")
		r.updateCache(subj, inv, now)
		return inv.clone(), resp.StatusCode, nil
	case http.StatusConflict:
		var conflict struct {
			Error     string               `json:"error"`
			Inventory rewardsWireInventory `json:"inventory"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&conflict); err == nil {
			inv := buildInventory(conflict.Inventory, "")
			r.updateCache(subj, inv, now)
			return inv.clone(), resp.StatusCode, errNotOwned
		}
		r.dropSubject(subj)
		return cosmeticsInventory{}, resp.StatusCode, errNotOwned
	case http.StatusForbidden:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		r.dropSubject(subj)
		return cosmeticsInventory{}, resp.StatusCode, errFrozen
	default:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		r.dropSubject(subj)
		return cosmeticsInventory{}, resp.StatusCode, fmt.Errorf("rewards equip answered %d", resp.StatusCode)
	}
}

func (r *rewardsInventory) updateCache(subj string, inv cosmeticsInventory, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if prev, ok := r.by[subj]; ok && inv.Account == "" {
		inv.Account = prev.inv.Account
	}
	r.by[subj] = invCacheEntry{
		inv:   inv,
		fresh: now.Add(time.Minute),
		stale: now.Add(24 * time.Hour),
	}
}

// drop marks cached inventories for account as stale so the next read revalidates with Rewards.
func (r *rewardsInventory) drop(account string) int {
	if r == nil || account == "" {
		return 0
	}
	acct := strings.ToLower(account)
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for k, e := range r.by {
		if e.inv.Account == acct {
			e.fresh = time.Time{}
			e.inv.ETag = ""
			r.by[k] = e
			n++
		}
	}
	return n
}

func (r *rewardsInventory) dropSubject(subj string) {
	if r == nil || subj == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.by[subj]; ok {
		e.fresh = time.Time{}
		e.inv.ETag = ""
		r.by[subj] = e
	}
}

func (r *rewardsInventory) clear() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.by {
		e.fresh = time.Time{}
		e.inv.ETag = ""
		r.by[k] = e
	}
}
