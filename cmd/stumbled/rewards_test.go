package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestRewardsInventoryMergeCacheETagAndDrop(t *testing.T) {
	var (
		mu       sync.Mutex
		calls    int
		etag     = `"1-false-1-acct-1"`
		owned    = []rewardsGameItem{{GameRef: "SKIN21", Slot: "skin"}, {GameRef: "footsteps_fire", Slot: "footsteps"}}
		equipped = map[string]string{"skin": "SKIN21"}
		down     bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-Internal-Key") != "secret" {
			w.WriteHeader(401)
			return
		}
		if down {
			w.WriteHeader(503)
			return
		}
		calls++
		if r.URL.Query().Get("game") != "stumble-guys" || r.URL.Query().Get("namespace") != "switch" {
			t.Errorf("unexpected query: %s", r.URL.RawQuery)
		}
		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", etag)
		json.NewEncoder(w).Encode(rewardsWireInventory{
			Account:  "acct-1",
			Balance:  250,
			Rev:      1,
			Owned:    owned,
			Equipped: equipped,
			Base:     []rewardsGameItem{{GameRef: "SKIN1", Slot: "skin"}},
		})
	}))
	defer srv.Close()

	ri := newRewardsInventoryClient(srv.URL, "secret", srv.Client())
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ri.now = func() time.Time { return now }
	ctx := context.Background()

	// First read fetches from Rewards and merges starter defaults + owned.
	inv := ri.inventory(ctx, "BAAS-1")
	if !slices.Contains(inv.Skins, "SKIN1") || !slices.Contains(inv.Skins, "SKIN21") {
		t.Fatalf("skins = %v", inv.Skins)
	}
	if !slices.Contains(inv.Footsteps, "footsteps_smoke") || !slices.Contains(inv.Footsteps, "footsteps_fire") {
		t.Fatalf("footsteps = %v", inv.Footsteps)
	}
	if !slices.Contains(inv.Animations, "animation1") || !slices.Contains(inv.Emotes, "emote_cry") {
		t.Fatalf("starter defaults missing: anims=%v emotes=%v", inv.Animations, inv.Emotes)
	}
	if inv.Equipped["skin"] != "SKIN21" {
		t.Fatalf("equipped = %v", inv.Equipped)
	}

	// Second read within 60 s hits cache (no extra HTTP call).
	now = now.Add(30 * time.Second)
	ri.inventory(ctx, "baas-1")
	mu.Lock()
	c1 := calls
	mu.Unlock()
	if c1 != 1 {
		t.Fatalf("expected 1 call while cached, got %d", c1)
	}

	// After 60 s, sends If-None-Match and handles 304 Not Modified without losing items.
	now = now.Add(31 * time.Second)
	inv2 := ri.inventory(ctx, "baas-1")
	if !slices.Contains(inv2.Skins, "SKIN21") {
		t.Fatalf("304 lost items: %v", inv2.Skins)
	}
	mu.Lock()
	c2 := calls
	mu.Unlock()
	if c2 != 2 {
		t.Fatalf("expected 2 calls after TTL, got %d", c2)
	}

	// Grant + entitlement_changed drop invalidates immediately (before TTL expires).
	mu.Lock()
	owned = append(owned, rewardsGameItem{GameRef: "emote_crown", Slot: "emote"})
	etag = `"2-false-1-acct-1"`
	mu.Unlock()
	if n := ri.drop("acct-1"); n != 1 {
		t.Fatalf("drop = %d, want 1", n)
	}
	inv3 := ri.inventory(ctx, "baas-1")
	if !slices.Contains(inv3.Emotes, "emote_crown") {
		t.Fatalf("expected newly granted emote_crown after drop, got %v", inv3.Emotes)
	}

	// Outage within 24 h serves stale cache; after 24 h falls back to starter base set only.
	mu.Lock()
	down = true
	mu.Unlock()
	now = now.Add(2 * time.Hour)
	invStale := ri.inventory(ctx, "baas-1")
	if !slices.Contains(invStale.Skins, "SKIN21") {
		t.Fatalf("expected stale cache during outage, got %v", invStale.Skins)
	}
	now = now.Add(23 * time.Hour)
	invExpired := ri.inventory(ctx, "baas-1")
	if slices.Contains(invExpired.Skins, "SKIN21") || !slices.Contains(invExpired.Skins, "SKIN1") {
		t.Fatalf("expected base-only after 24h outage, got %v", invExpired.Skins)
	}
}

func TestUserResponseMergesInventoryAndResetsRevokedEquip(t *testing.T) {
	s := &server{key: []byte("k"), rewards: newRewardsInventoryClient("http://127.0.0.1:1", "k", nil)}
	a := &account{
		ID:        1001,
		Key:       "baas-1",
		StumbleID: "S1",
		Username:  "Leia",
		Country:   "US",
		Region:    "eu",
		Created:   "2026-01-01T00:00:00Z",
		// Cached DB state still has revoked SKIN55 and valid COLOR3.
		Equipped: json.RawMessage(`{"Skin":"SKIN55","Color":"COLOR3","Animation":"animation10","Footsteps":"footsteps_smoke","Emote1":"emote_crown","Emote2":"emote_hi","Emote3":"emote_gg","Emote4":"emote_haha"}`),
	}
	// Rewards says account owns SKIN21 and animation10 (SKIN55 and emote_crown were revoked!).
	inv := buildInventory(rewardsWireInventory{
		Account: "acct-1",
		Owned: []rewardsGameItem{
			{GameRef: "SKIN21", Slot: "skin"},
			{GameRef: "animation10", Slot: "animation"},
		},
		Equipped: map[string]string{"skin": "SKIN21"},
	}, "")

	resp := s.userResponse(a, "0.81.0.21", "dev1", identity{NSAID: "baas-1"}, inv, false)
	skins, _ := resp.User["Skins"].([]string)
	if !slices.Contains(skins, "SKIN1") || !slices.Contains(skins, "SKIN21") || slices.Contains(skins, "SKIN55") {
		t.Fatalf("User.Skins = %v", skins)
	}
	eq, ok := resp.EquippedCosmetics.(equippedCosmetics)
	if !ok {
		t.Fatalf("EquippedCosmetics type = %T", resp.EquippedCosmetics)
	}
	// Rewards equipped SKIN21 wins; COLOR3 kept; owned animation10 kept; revoked emote_crown reset to default emote_cry.
	if eq.Skin != "SKIN21" || eq.Color != "COLOR3" || eq.Animation != "animation10" || eq.Emote1 != defaultEmote1 {
		t.Fatalf("resolved equipped = %+v", eq)
	}
}

func TestApplyEquipValidatesWritesThroughAndHandles409AndFrozen(t *testing.T) {
	var (
		mu          sync.Mutex
		owned       = map[string]string{"SKIN21": "skin", "emote_crown": "emote"}
		equipped    = map[string]string{}
		frozen      bool
		equipWrites []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/adapter/inventory":
			json.NewEncoder(w).Encode(makeWire(owned, equipped, frozen))
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/adapter/equipped":
			var in struct {
				Slot    string `json:"slot"`
				GameRef string `json:"game_ref"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			equipWrites = append(equipWrites, in.Slot+"="+in.GameRef)
			if frozen {
				w.WriteHeader(403)
				return
			}
			// Allow base defaults or currently owned items.
			isBase := in.GameRef == defaultSkin || in.GameRef == defaultFootsteps || in.GameRef == defaultAnimation ||
				slices.Contains(baseEmotes, in.GameRef)
			if !isBase && owned[in.GameRef] == "" {
				w.WriteHeader(409)
				json.NewEncoder(w).Encode(map[string]any{
					"error":     "not owned",
					"inventory": makeWire(owned, equipped, frozen),
				})
				return
			}
			equipped[in.Slot] = in.GameRef
			json.NewEncoder(w).Encode(makeWire(owned, equipped, frozen))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	ri := newRewardsInventoryClient(srv.URL, "secret", srv.Client())
	s := &server{key: []byte("k"), rewards: ri}
	a := &account{ID: 1001, Key: "baas-1"}
	ctx := context.Background()

	// 1. Equip owned SKIN21 + owned emote_crown + unowned footsteps_rainbow.
	inv := ri.inventory(ctx, a.Key)
	got := s.applyEquip(ctx, a, equippedCosmetics{
		Skin:      "SKIN21",
		Color:     "COLOR4",
		Animation: "animation1",
		Footsteps: "footsteps_rainbow", // NOT owned -> rejected
		Emote1:    "emote_crown",
		Emote2:    "emote_hi",
		Emote3:    "emote_gg",
		Emote4:    "emote_haha",
	}, inv)
	if got.Skin != "SKIN21" || got.Color != "COLOR4" || got.Footsteps != defaultFootsteps || got.Emote1 != "emote_crown" {
		t.Fatalf("after valid+invalid equip: %+v", got)
	}
	raw, _ := json.Marshal(got)
	a.Equipped = raw

	// 2. Revoke SKIN21 in Rewards while cache still thinks SKIN21 is owned -> 409 resets to SKIN1.
	mu.Lock()
	delete(owned, "SKIN21")
	delete(equipped, "skin")
	mu.Unlock()
	// Pass stale inv where SKIN21 looks owned, forcing write-through 409.
	staleInv := buildInventory(rewardsWireInventory{
		Account: "acct-1",
		Owned:   []rewardsGameItem{{GameRef: "SKIN21", Slot: "skin"}, {GameRef: "emote_crown", Slot: "emote"}},
	}, "")
	got2 := s.applyEquip(ctx, a, equippedCosmetics{
		Skin:      "SKIN21",
		Color:     "COLOR4",
		Animation: "animation1",
		Footsteps: "footsteps_smoke",
		Emote1:    "emote_crown",
		Emote2:    "emote_hi",
		Emote3:    "emote_gg",
		Emote4:    "emote_haha",
	}, staleInv)
	if got2.Skin != defaultSkin {
		t.Fatalf("expected 409 to reset revoked skin to %s, got %+v", defaultSkin, got2)
	}

	// 3. Frozen account -> 403 resets everything to starter defaults.
	mu.Lock()
	frozen = true
	mu.Unlock()
	staleInv2 := buildInventory(rewardsWireInventory{
		Account: "acct-1",
		Owned:   []rewardsGameItem{{GameRef: "emote_crown", Slot: "emote"}},
	}, "")
	got3 := s.applyEquip(ctx, a, equippedCosmetics{
		Skin:      "SKIN1",
		Color:     "COLOR4",
		Animation: "animation1",
		Footsteps: "footsteps_smoke",
		Emote1:    "emote_crown",
		Emote2:    "emote_hi",
		Emote3:    "emote_gg",
		Emote4:    "emote_haha",
	}, staleInv2)
	if got3.Emote1 != defaultEmote1 {
		t.Fatalf("expected 403 frozen to reset emote1 to %s, got %+v", defaultEmote1, got3)
	}
}

func makeWire(owned map[string]string, equipped map[string]string, frozen bool) rewardsWireInventory {
	w := rewardsWireInventory{
		Account:  "acct-1",
		Frozen:   frozen,
		Equipped: map[string]string{},
		Base: []rewardsGameItem{
			{GameRef: defaultSkin, Slot: "skin"},
			{GameRef: defaultFootsteps, Slot: "footsteps"},
			{GameRef: defaultAnimation, Slot: "animation"},
		},
	}
	if !frozen {
		for ref, slot := range owned {
			w.Owned = append(w.Owned, rewardsGameItem{GameRef: ref, Slot: slot})
		}
		for k, v := range equipped {
			w.Equipped[k] = v
		}
	}
	return w
}

func TestEquipUpdateResponseWireShapeAndConcurrentCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(makeWire(map[string]string{"SKIN21": "skin"}, map[string]string{"skin": "SKIN21"}, false))
	}))
	defer srv.Close()

	ri := newRewardsInventoryClient(srv.URL, "secret", srv.Client())
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			inv := ri.inventory(ctx, "baas-race")
			if !slices.Contains(inv.Skins, "SKIN21") {
				t.Errorf("missing SKIN21: %v", inv.Skins)
			}
			ri.drop("acct-1")
		}()
	}
	wg.Wait()

	s := &server{key: []byte("k"), rewards: ri}
	tok := s.photonJWT(&account{ID: 7, StumbleID: "S7", Username: "Leia"}, identity{OpenPak: "nx2.1.u.9.s"})
	b, err := json.Marshal(equippedUpdateResponse{EquippedCosmetics: defaultEquipped(), PhotonJwt: tok})
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["EquippedCosmetics"].(map[string]any); !ok {
		t.Fatalf("missing EquippedCosmetics object: %s", b)
	}
	if got, _ := wire["PhotonJwt"].(string); got != tok {
		t.Fatalf("PhotonJwt mismatch: %q", got)
	}
}
