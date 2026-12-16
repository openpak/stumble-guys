package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	emit "github.com/openpak/rewards-emit"
)

const (
	walletCurrency = "dust"

	offerStart = "2020-01-01T00:00:00Z"
	offerEnd   = "2037-01-01T00:00:00Z"
)

func (s *server) shopUser(r *http.Request, id identity) *account {
	if id.Session == "" || id.NSAID == "" || s.rewards == nil || s.users == nil {
		return nil
	}
	a := s.users.byToken(id.Session)
	if a == nil || a.Key != id.NSAID || !s.walletOwner(r, a.Key) {
		return nil
	}
	return a
}

func (s *server) pointsWallet() emit.Wallet {
	return emit.Wallet{URL: s.rewards.base, Key: s.rewards.key, HTTP: s.rewards.http, Profile: emit.Profile{Game: rewardsGame, Namespace: "switch", Currency: walletCurrency, Inventory: true, Shop: true, Redeem: s.shopMode == "live"}}
}

// Switch sends an ItemId but no guaranteed quoted amount. Name each offer
// by its owner, cosmetic and price. Only a current catalogue match may debit.
func offerID(owner string, it emit.Ref) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d", owner, it.Slot, it.GameRef, it.Price)))
	return fmt.Sprintf("op_%x", h[:16])
}

// Switch 0.82 BackendReward.RewardType values.
var rewardTypes = map[string]int{"skin": 1, "animation": 2, "emote": 3, "footsteps": 4}

func eligible(it emit.Ref) bool {
	if rewardTypes[it.Slot] == 0 {
		return false
	}
	return it.Price > 0 && it.Price <= math.MaxInt32 && it.GameRef != ""
}

// Switch 0.82 returns to the offers list after checkout. If buying the
// last card empties the list, OK cannot leave the reward screen.
func hasReturnOffer(snap emit.Snapshot, selected string) bool {
	for _, it := range snap.Items {
		if eligible(it) && !it.Owned && it.GameRef != selected {
			return true
		}
	}
	return false
}

type fields = map[string]any

func shopDocument(base []byte, snap emit.Snapshot) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(base, &doc); err != nil {
		return nil, err
	}
	var shop map[string]json.RawMessage
	if err := json.Unmarshal(doc["ShopDef"], &shop); err != nil || shop == nil {
		return nil, errors.New("missing ShopDef")
	}
	// Switch 0.82 reads SharedShopTimedItem.Category as a string and
	// builds its own categories. Keep unrelated layouts and products intact.
	var products, offers []json.RawMessage
	for _, part := range []struct {
		raw  json.RawMessage
		list *[]json.RawMessage
	}{
		{doc["PurchasableItems"], &products}, {shop["Offers_v2"], &offers},
	} {
		if len(part.raw) > 0 {
			if err := json.Unmarshal(part.raw, part.list); err != nil {
				return nil, err
			}
		}
	}
	start := len(offers)
	for _, it := range snap.Items {
		if !eligible(it) || it.Owned {
			continue
		}
		id := offerID(snap.Account, it)
		product, err := json.Marshal(fields{
			"Name": id, "VisualId": it.GameRef,
			"prices":  []fields{{"currency": walletCurrency, "amount": it.Price, "type": "currency"}},
			"rewards": []fields{{"type": strings.ToUpper(it.Slot), "typeInfo": it.GameRef, "min": 1, "chance": 1}},
		})
		if err != nil {
			return nil, err
		}
		offer, err := json.Marshal(fields{
			"StartDateTime": offerStart, "EndDateTime": offerEnd, "PurchasableItem": id,
			"Header": "OpenPak Rewards", "Description": "Stumble Tokens", "Category": "OFFERS",
			"Priority": len(offers) + 1, "Platforms": []string{"Switch"}, "Version": "0.1",
			"IsOneTimeOffer": true, "MaxBuyCount": 1, "BackgroundColor": "#2573BB",
		})
		if err != nil {
			return nil, err
		}
		products = append(products, product)
		offers = append(offers, offer)
	}
	if len(offers) == start {
		return base, nil
	}
	// The offer card chooses the Token icon by currency name. The confirmation
	// dialog instead resolves its sprite from Currencies.General. With no
	// matching entry it falls back to the first currency (usually Gems).
	currencies, err := withTokenCurrency(doc["Currencies"])
	if err != nil {
		return nil, err
	}
	doc["Currencies"] = currencies
	shop["Offers_v2"], _ = json.Marshal(offers)
	doc["ShopDef"], _ = json.Marshal(shop)
	doc["PurchasableItems"], _ = json.Marshal(products)
	return json.Marshal(doc)
}

func withTokenCurrency(raw json.RawMessage) (json.RawMessage, error) {
	groups := map[string]json.RawMessage{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &groups); err != nil || groups == nil {
			return nil, errors.New("invalid currency groups")
		}
	}
	var general []fields
	if rows := groups["General"]; len(rows) > 0 {
		if err := json.Unmarshal(rows, &general); err != nil {
			return nil, err
		}
	}
	found := false
	for _, row := range general {
		if row["Name"] == walletCurrency {
			found = true
			row["Icon"] = "Dust_Icon"
		}
	}
	if !found {
		general = append(general, fields{"Name": walletCurrency, "FriendlyName": "Stumble Tokens", "Description": "OpenPak Rewards", "Icon": "Dust_Icon", "DefaultAmount": 0, "MaxAmount": 0, "SecondsPerUnit": 0})
	}
	rows, err := json.Marshal(general)
	if err != nil {
		return nil, err
	}
	groups["General"] = rows
	return json.Marshal(groups)
}

func (s *server) shopConfig(w http.ResponseWriter, r *http.Request, id identity) bool {
	if s.shopMode != "preview" && s.shopMode != "live" {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a := s.shopUser(r, id)
	if a == nil || (s.shopPlayer != "" && s.shopPlayer != itoa(a.ID)) {
		return false
	}
	snap, err := s.pointsWallet().Offers(r.Context(), a.Key)
	if err != nil || snap.Account == "" {
		return false
	}
	if s.shopItem != "" {
		snap.Items = slices.DeleteFunc(snap.Items, func(it emit.Ref) bool { return it.GameRef != s.shopItem })
	}
	if s.shopMode == "live" {
		first := slices.IndexFunc(snap.Items, func(it emit.Ref) bool { return eligible(it) && !it.Owned })
		if first < 0 || !hasReturnOffer(snap, snap.Items[first].GameRef) {
			return false
		}
	}
	body, err := shopDocument(s.shared, snap)
	if err != nil {
		return false
	}
	tag := fmt.Sprintf("%q", fmt.Sprintf("%x", sha256.Sum256(body)))
	w.Header().Set("ETag", tag)
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(304)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
	return true
}

func (s *server) economy(w http.ResponseWriter, r *http.Request, id identity, body []byte) {
	w.Header().Set("Cache-Control", "private, no-store")
	fail := func(code int, msg string) { writeJSON(w, code, fields{"error": msg}) }
	if body != nil && s.shopMode != "live" {
		fail(403, "shop_disabled")
		return
	}
	a := s.shopUser(r, id)
	if a == nil || (body != nil && s.shopPlayer != "" && s.shopPlayer != itoa(a.ID)) {
		fail(403, "unverified")
		return
	}
	var purchased emit.Ref
	if body != nil {
		var req struct{ ItemId string }
		if json.Unmarshal(body, &req) != nil || !strings.HasPrefix(req.ItemId, "op_") {
			fail(400, "invalid_offer")
			return
		}
		wallet := s.pointsWallet()
		snap, err := wallet.Offers(r.Context(), a.Key)
		if err != nil || snap.Account == "" {
			fail(503, "unavailable")
			return
		}
		var item emit.Ref
		for _, it := range snap.Items {
			if (s.shopItem == "" || it.GameRef == s.shopItem) && eligible(it) && offerID(snap.Account, it) == req.ItemId {
				item = it
				break
			}
		}
		if item.GameRef == "" {
			fail(409, "offer_changed")
			return
		}
		if !item.Owned {
			if s.shopItem != "" || !hasReturnOffer(snap, item.GameRef) {
				fail(http.StatusConflict, "last_offer")
				return
			}
			receipt, err := wallet.Buy(r.Context(), a.Key, item.GameRef, req.ItemId, item.Price)
			if err != nil {
				var refusal *emit.Refusal
				if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
					fail(refusal.Status, refusal.Code)
					return
				}
				fail(503, "unavailable")
				return
			}
			if receipt.Receipt <= 0 {
				fail(503, "unconfirmed")
				return
			}
		}
		purchased = item
		s.rewards.dropSubject(a.Key)
	}
	inv := s.rewards.lookup(r.Context(), a.Key, true)
	if !inv.walletFresh || inv.Account == "" {
		fail(503, "unavailable")
		return
	}
	s.fill(r.Context(), a)
	out := s.userResponse(a, "", "", id, inv)
	out.User["Balances"] = []tokenBalance{{Name: walletCurrency, Amount: walletAmount(inv.Balance)}}
	if purchased.GameRef != "" {
		// The purchase ceremony reads User.Rewards. The inventory lists
		// establish ownership, but do not populate the reward presentation.
		out.User["Rewards"] = []fields{{
			"Type": rewardTypes[purchased.Slot], "TypeInfo": purchased.GameRef,
			"Amount": 1, "SourceType": 7, "NestedRewards": []any{},
		}}
	}
	writeJSON(w, 200, out)
}
