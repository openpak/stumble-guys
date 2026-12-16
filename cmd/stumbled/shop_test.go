package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	emit "github.com/openpak/rewards-emit"
)

func TestShopDocument(t *testing.T) {
	item := emit.Ref{Slot: "skin", GameRef: "SKIN6", Price: 30}
	owned := item
	owned.Owned = true
	base := []byte(`{"OneStopShop":{"ShopSections":[],"Offers":[],"Catalogs":[1]},"RoundRewards":[1],"ShopDef":{"Offers_v2":[],"Categories":[]},"PurchasableItems":[]}`)
	data, err := shopDocument(base, emit.Snapshot{Account: "owner", Items: []emit.Ref{item, owned, {Slot: "unknown", GameRef: "x", Price: 2}}})
	var doc struct {
		RoundRewards []int
		OneStopShop  struct{ Catalogs, Offers, ShopSections []int }
		ShopDef      struct {
			Offers []struct{ Category, PurchasableItem string } `json:"Offers_v2"`
		}
		PurchasableItems []struct {
			Name   string
			Prices []struct {
				Currency string
				Amount   int
			}
		}
	}
	if err != nil || json.Unmarshal(data, &doc) != nil || len(doc.PurchasableItems) != 1 || len(doc.RoundRewards) != 1 {
		t.Fatal(err, string(data))
	}
	p := doc.PurchasableItems[0]
	shop := doc.OneStopShop
	if len(shop.Catalogs) != 1 || len(shop.Offers) != 0 || len(shop.ShopSections) != 0 {
		t.Fatal(shop)
	}
	if len(doc.ShopDef.Offers) != 1 || doc.ShopDef.Offers[0].Category != "OFFERS" || doc.ShopDef.Offers[0].PurchasableItem != p.Name {
		t.Fatal(doc.ShopDef)
	}
	if p.Name != offerID("owner", item) || p.Name == offerID("other", item) || len(p.Prices) != 1 || p.Prices[0].Amount != 30 || p.Prices[0].Currency != "dust" {
		t.Fatal(p)
	}
}

func TestShopCheckout(t *testing.T) {
	s, err := newServer(testDSN(t), "", "", []byte("test"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.users.Close()
	a := s.users.get("owner")
	s.shared = []byte(`{"ShopDef":{}}`)
	token := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"owner"}`)) + ".sig"
	item := emit.Ref{Slot: "skin", GameRef: "SKIN6", Price: 30}
	code := offerID("linked", item)
	other := emit.Ref{Slot: "skin", GameRef: "SKIN3", Price: 60}
	buys := 0
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/switch/identity":
			fmt.Fprint(w, `{"baas_user_id":"owner"}`)
		case "/internal/v1/adapter/shop":
			json.NewEncoder(w).Encode(emit.Snapshot{Account: "linked", Balance: 129, Items: []emit.Ref{item, other}})
		case "/internal/v1/adapter/redeem":
			var b map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&b) != nil || b["trans_id"] != code || b["subject"] != "owner" || b["game_ref"] != "SKIN6" || b["expected_price"] != float64(30) {
				t.Error("wrong redeem")
			}
			buys++
			item.Owned = true
			fmt.Fprint(w, `{"receipt":1,"balance":99}`)
		case "/internal/v1/adapter/inventory":
			fmt.Fprint(w, `{"account":"linked","balance":99,"owned":[{"game_ref":"SKIN6","slot":"skin"}]}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer h.Close()
	s.rewards = newRewardsInventoryClient(h.URL, "key", h.Client())
	s.nxURL, s.nxKey = h.URL, "nx"
	call := func(route, session, offer string, want int) string {
		t.Helper()
		method := "GET"
		if offer != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, route, strings.NewReader(fmt.Sprintf(`{"ItemId":%q,"Price":0}`, offer)))
		r.Header.Set("authorization", fmt.Sprintf(`{"Token":%q}`, session))
		r.Header.Set("x-authorization", token)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s returned %d, want %d", route, rec.Code, want)
		}
		return rec.Body.String()
	}
	const buy = "/economy/purchaseV2"
	s.shopMode = "preview"
	if !strings.Contains(call("/user/config", a.Token, "", 200), code) {
		t.Fatal("missing offer")
	}
	call(buy, a.Token, code, 403)
	s.shopMode = "live"
	s.shopItem = "SKIN14"
	if strings.Contains(call("/user/config", a.Token, "", 200), code) {
		t.Fatal("unlisted offer")
	}
	call(buy, a.Token, code, 409)
	s.shopItem = "SKIN6"
	call(buy, "wrong", code, 403)
	call(buy, a.Token, "unknown", 400)
	item.Price = 31
	call(buy, a.Token, code, 409)
	item.Price = 30
	call(buy, a.Token, code, 409)
	s.shopItem = ""
	other.Owned = true
	if strings.Contains(call("/user/config", a.Token, "", 200), code) {
		t.Fatal("listed last offer")
	}
	call(buy, a.Token, code, 409)
	other.Owned = false
	if !strings.Contains(call("/user/config", a.Token, "", 200), code) || buys != 0 {
		t.Fatal("bad live offer set")
	}
	for _, route := range []string{buy, buy, "/user/refresheconomy"} {
		offer := code
		if route != buy {
			offer = ""
		}
		got := call(route, a.Token, offer, 200)
		var result struct {
			User struct {
				Balances []tokenBalance
				Rewards  []struct {
					Type, Amount, SourceType int
					TypeInfo                 string
				}
			}
		}
		if err := json.Unmarshal([]byte(got), &result); err != nil {
			t.Fatal(err)
		}
		checkBalances(t, result.User.Balances, 99)
		rewards := result.User.Rewards
		if route == buy {
			if len(rewards) != 1 || rewards[0].Type != 1 || rewards[0].TypeInfo != "SKIN6" || rewards[0].Amount != 1 || rewards[0].SourceType != 7 {
				t.Fatal(rewards)
			}
		} else if len(rewards) > 0 {
			t.Fatal("refresh replayed purchase")
		}
		if !strings.Contains(got, "SKIN6") || !strings.Contains(got, `"Amount":99`) {
			t.Fatal("missing grant or updated balance")
		}
	}
	if buys != 1 {
		t.Fatalf("%d debits", buys)
	}
}

func TestConfirmationCurrency(t *testing.T) {
	raw := json.RawMessage(`{"General":[{"Name":"gems","Icon":"Gem_Icon"}],"Event":[{"Name":"stars"}]}`)
	for i := 0; i < 2; i++ {
		var err error
		raw, err = withTokenCurrency(raw)
		if err != nil {
			t.Fatal(err)
		}
	}
	var groups map[string][]fields
	if json.Unmarshal(raw, &groups) != nil || len(groups["General"]) != 2 || len(groups["Event"]) != 1 {
		t.Fatal(string(raw))
	}
	g := groups["General"]
	if g[0]["Icon"] != "Gem_Icon" || g[1]["Name"] != "dust" || g[1]["Icon"] != "Dust_Icon" || g[1]["DefaultAmount"] != float64(0) {
		t.Fatal(g)
	}
}
