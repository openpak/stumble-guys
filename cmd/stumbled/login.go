package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

const linkMessage = "Link your OpenPak account to play online (openpak.org/link)"

//go:embed user.json
var userTemplate []byte

// loginRequest is Backend.Login's body. Hash is a digest under a client-side constant; it proves
// nothing about the player, so it is not checked.
type loginRequest struct {
	Id, DeviceId, Version, StumbleId, NativeId string
	Timestamp                                  any
}

func (s *server) login(w http.ResponseWriter, r *http.Request, body []byte) {
	var req loginRequest
	json.Unmarshal(body, &req)
	id := requestIdentity(r)
	key := id.NSAID
	if key == "" && s.profiles != nil {
		// Link at first use: a console that sent no NSA token has no OpenPak account behind it.
		log.Printf("[stumble] login refused: no NSA token")
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "account_not_linked", "message": linkMessage})
		return
	}
	if key == "" {
		key = "device:" + req.DeviceId
	}
	if key == "device:" {
		log.Printf("[stumble] login without an NSA token or device id")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	if s.profiles != nil {
		if _, err := s.profiles.get(r.Context(), key); errors.Is(err, errNotLinked) {
			log.Printf("[stumble] login refused: not linked")
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "account_not_linked", "message": linkMessage})
			return
		} else if err != nil {
			log.Printf("[stumble] account core: %v", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable"})
			return
		}
	}
	a := s.users.get(key)
	if a == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable"})
		return
	}
	s.fill(r.Context(), a)
	verified := s.walletOwner(r, id.NSAID)
	inv := s.rewards.lookup(r.Context(), a.Key, verified)
	log.Printf("[stumble] login user=%d version=%s nsa=%t skins=%d emotes=%d", a.ID, req.Version, id.NSAID != "", len(inv.Skins), len(inv.Emotes))
	out := s.userResponse(a, req.Version, req.DeviceId, id, inv, verified)
	writeJSON(w, http.StatusOK, out)
}

// userResponse is the client's BackendUserResponse: {User, TermsOfServiceAccepted, PhotonJwt,
// ScopelyId, FeatureFlags, EquippedCosmetics, HelpshiftUserIdentity}.
// userResponse is a struct, not a map: the client only takes the user from a response whose text
// starts with {"User": (Backend.HandleResponse checks the prefix), and Go sorts map keys.
type userResponse struct {
	User                   map[string]any `json:"User"`
	TermsOfServiceAccepted bool           `json:"TermsOfServiceAccepted"`
	PhotonJwt              string         `json:"PhotonJwt"`
	ScopelyId              string         `json:"ScopelyId"`
	FeatureFlags           []any          `json:"FeatureFlags"`
	HelpshiftUserIdentity  string         `json:"HelpshiftUserIdentity"`
	EquippedCosmetics      any            `json:"EquippedCosmetics"`
}

func (s *server) userResponse(a *account, version, deviceID string, id identity, inv cosmeticsInventory, walletVerified bool) userResponse {
	photon := s.photonJWT(a, id)
	// Every field of the client's User, from the type's own shape (user.json): a null nested object
	// (BattlePass, XpRoad, Settings, ...) throws inside the client's login handling.
	var user map[string]any
	json.Unmarshal(userTemplate, &user)
	// Switch reads both Lucky Wheel balances during shop startup even when no spins are available.
	balances := []tokenBalance{{Name: "default_free_spins"}, {Name: "default_free_ad_spins"}}
	if walletVerified && inv.walletFresh && inv.Account != "" {
		balances = append(balances, tokenBalance{Name: walletCurrency, Amount: walletAmount(inv.Balance)})
	}
	user["Balances"] = balances
	for k, v := range map[string]any{
		"Id":                     a.ID,
		"StumbleId":              a.StumbleID,
		"DeviceId":               deviceID,
		"Username":               a.Username,
		"Country":                a.Country,
		"Region":                 a.Region,
		"Token":                  a.Token,
		"Version":                version,
		"Created":                a.Created,
		"LastLogin":              nowISO(),
		"Crowns":                 a.Crowns,
		"SkillRating":            a.SkillRating,
		"Experience":             a.XP,
		"Settings":               accountSettings(a),
		"Age":                    18,
		"TermsOfServiceAccepted": true,
		"SecondsSinceCreated":    secondsSince(a.Created),
		"PhotonJwt":              photon,
		"NativePlatformName":     "Switch",
		"Skins":                  inv.Skins,
		"Footsteps":              inv.Footsteps,
		"Animations":             inv.Animations,
		"Emotes":                 inv.Emotes,
	} {
		user[k] = v
	}
	var equipped any
	if s.rewards != nil && !strings.HasPrefix(a.Key, "device:") {
		eq := resolveEquipped(a.Equipped, inv)
		equipped = eq
		user["EquippedCosmetics"] = eq
	} else {
		equipped = user["EquippedCosmetics"]
		if len(a.Equipped) > 0 {
			equipped = a.Equipped
			user["EquippedCosmetics"] = a.Equipped
		}
	}
	return userResponse{
		User:                   user,
		TermsOfServiceAccepted: true,
		PhotonJwt:              photon,
		FeatureFlags:           []any{},
		EquippedCosmetics:      equipped,
	}
}

func secondsSince(iso string) int {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return 0
	}
	return int(time.Since(t).Seconds())
}

// photonJWT is the token the client hands Photon's custom authentication (auth type "jwt").
// Forward the console's OpenPak credential claims ("openpak" / "bs:did") from x-authorization so
// openpak-photon can resolve and verify the player's OpenPak account on the NameServer.
func (s *server) photonJWT(a *account, id identity) string {
	claims := map[string]any{
		"sub":  a.StumbleID,
		"uid":  a.ID,
		"name": a.Username,
		"iat":  time.Now().Unix(),
		"exp":  time.Now().Add(24 * time.Hour).Unix(),
	}
	if id.OpenPak != "" {
		claims["openpak"] = id.OpenPak
	}
	if id.BsDid != "" {
		claims["bs:did"] = id.BsDid
	}
	return s.signJWT(claims)
}

func (s *server) signJWT(claims map[string]any) string {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, _ := json.Marshal(claims)
	msg := head + "." + enc.EncodeToString(body)
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(msg))
	return msg + "." + enc.EncodeToString(m.Sum(nil))
}

// equip validates the client's UserEquippedCosmeticsRequest against Rewards entitlements (when
// configured), writes changed slots through to Rewards, caches the validated choice in Postgres,
// and replies with UserEquippedCosmeticsUpdateResponse {EquippedCosmetics, PhotonJwt}.
func (s *server) equip(w http.ResponseWriter, r *http.Request, body []byte) {
	id := requestIdentity(r)
	a := s.users.byToken(id.Session)
	if a == nil || !json.Valid(body) {
		logRequest("api equip (no session)", r, body)
		var eq equippedCosmetics
		if json.Unmarshal(body, &eq) == nil {
			writeJSON(w, http.StatusOK, equippedUpdateResponse{EquippedCosmetics: eq})
			return
		}
		writeJSON(w, http.StatusOK, equippedUpdateResponse{EquippedCosmetics: defaultEquipped()})
		return
	}
	var req equippedCosmetics
	if err := json.Unmarshal(body, &req); err != nil {
		logRequest("api equip (bad json)", r, body)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid equipped cosmetics"})
		return
	}
	s.fill(r.Context(), a)
	var eq equippedCosmetics
	if s.rewards != nil && !strings.HasPrefix(a.Key, "device:") {
		inv := s.rewards.inventory(r.Context(), a.Key)
		eq = s.applyEquip(r.Context(), a, req, inv)
	} else {
		eq = req
		if eq.Skin == "" {
			eq.Skin = defaultSkin
		}
		if eq.Color == "" {
			eq.Color = defaultColor
		}
		if eq.Animation == "" {
			eq.Animation = defaultAnimation
		}
		if eq.Footsteps == "" {
			eq.Footsteps = defaultFootsteps
		}
		if eq.Emote1 == "" {
			eq.Emote1 = defaultEmote1
		}
		if eq.Emote2 == "" {
			eq.Emote2 = defaultEmote2
		}
		if eq.Emote3 == "" {
			eq.Emote3 = defaultEmote3
		}
		if eq.Emote4 == "" {
			eq.Emote4 = defaultEmote4
		}
	}
	raw, _ := json.Marshal(eq)
	s.users.update(a, func(a *account) { a.Equipped = raw })
	writeJSON(w, http.StatusOK, equippedUpdateResponse{
		EquippedCosmetics: eq,
		PhotonJwt:         s.photonJWT(a, id),
	})
}

func (s *server) applyEquip(ctx context.Context, a *account, req equippedCosmetics, inv cosmeticsInventory) equippedCosmetics {
	prev := resolveEquipped(a.Equipped, inv)
	next := prev
	if req.Color != "" {
		next.Color = req.Color
	}
	next.ActionEmote1 = req.ActionEmote1
	next.ActionEmote2 = req.ActionEmote2
	next.ActionEmote3 = req.ActionEmote3
	next.ActionEmote4 = req.ActionEmote4

	type slotCheck struct {
		slotKey  string
		slotType string
		want     string
		dst      *string
	}
	checks := []slotCheck{
		{"skin", "skin", req.Skin, &next.Skin},
		{"footsteps", "footsteps", req.Footsteps, &next.Footsteps},
		{"animation", "animation", req.Animation, &next.Animation},
		{"emote:1", "emote", req.Emote1, &next.Emote1},
		{"emote:2", "emote", req.Emote2, &next.Emote2},
		{"emote:3", "emote", req.Emote3, &next.Emote3},
		{"emote:4", "emote", req.Emote4, &next.Emote4},
	}
	for _, c := range checks {
		if c.want == "" {
			continue
		}
		if !inv.owns(c.slotType, c.want) {
			log.Printf("[stumble] equip rejected (not owned): user=%d slot=%s ref=%q", a.ID, c.slotKey, c.want)
			continue
		}
		if c.want == inv.Equipped[c.slotKey] {
			*c.dst = c.want
			continue
		}
		updated, code, err := s.rewards.equip(ctx, a.Key, c.slotKey, c.want)
		switch {
		case err == nil:
			inv = updated
			*c.dst = c.want
		case errors.Is(err, errNotOwned):
			log.Printf("[stumble] equip rejected by rewards (409): user=%d slot=%s ref=%q", a.ID, c.slotKey, c.want)
			if len(updated.Skins) > 0 {
				inv = updated
			}
		case errors.Is(err, errFrozen):
			log.Printf("[stumble] equip rejected by rewards (frozen): user=%d slot=%s", a.ID, c.slotKey)
			inv = defaultInventory()
			inv.Frozen = true
			return validateEquipped(next, inv)
		default:
			log.Printf("[stumble] rewards equip write-through failed (code=%d): %v", code, err)
			*c.dst = c.want
		}
	}
	return validateEquipped(next, inv)
}
