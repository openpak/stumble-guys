package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	emit "github.com/openpak/rewards-emit"
)

const (
	walletCurrency = "dust"
	switchPlatform = 8
	offerStart     = "2020-01-01T00:00:00Z"
	offerEnd       = "2099-01-01T00:00:00Z"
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

func eligible(it emit.Ref) bool {
	switch it.Slot {
	case "skin", "footsteps", "animation", "emote":
	default:
		return false
	}
	return it.Price > 0 && it.Price <= math.MaxInt32 && it.GameRef != ""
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
	var products, offers, categories []fields
	for key, dst := range map[string]*[]fields{"PurchasableItems": &products, "Offers_v2": &offers, "Categories": &categories} {
		raw := shop[key]
		if key == "PurchasableItems" {
			raw = doc[key]
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, dst); err != nil {
				return nil, err
			}
		}
	}
	var ids []string
	for _, it := range snap.Items {
		if !eligible(it) || it.Owned {
			continue
		}
		id := offerID(snap.Account, it)
		ids = append(ids, id)
		products = append(products, fields{"Name": id, "Source": 1, "VisualId": it.GameRef, "AnalyticsPrices": []any{},
			"Prices":  []fields{{"Currency": walletCurrency, "Amount": it.Price, "Type": "CURRENCY"}},
			"Rewards": []fields{{"Type": strings.ToUpper(it.Slot), "TypeInfo": it.GameRef, "Min": 1, "Max": 1, "Chance": 1}}})
		offers = append(offers, fields{"StartDateTime": offerStart, "EndDateTime": offerEnd, "PurchasableItem": id, "Header": it.GameRef, "Description": "OpenPak Rewards", "Category": 2, "Priority": len(ids), "Platforms": []int{switchPlatform}, "IsOneTimeOffer": true, "MaxBuyCount": 1, "BackgroundColor": "#2573BB"})
	}
	if len(ids) == 0 {
		return base, nil
	}
	categories = append(categories, fields{"Header": "OpenPak Rewards", "Items": ids, "Offers": offers[len(offers)-len(ids):], "UseGrid": true})
	shop["Categories"], _ = json.Marshal(categories)
	shop["Offers_v2"], _ = json.Marshal(offers)
	doc["ShopDef"], _ = json.Marshal(shop)
	doc["PurchasableItems"], _ = json.Marshal(products)
	if raw := doc["OneStopShop"]; len(raw) != 0 {
		updated, err := oneStopShop(raw, ids)
		if err != nil {
			return nil, err
		}
		doc["OneStopShop"] = updated
	}
	return json.Marshal(doc)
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
			if eligible(it) && offerID(snap.Account, it) == req.ItemId {
				item = it
				break
			}
		}
		if item.GameRef == "" {
			fail(409, "offer_changed")
			return
		}
		if !item.Owned {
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
	writeJSON(w, 200, out)
}

// OneStopShop resolves a section through its layout, offer and product.
// Both shop views refer to the same owner-bound product and quote.
func oneStopShop(raw json.RawMessage, ids []string) ([]byte, error) {
	var shop map[string]json.RawMessage
	if err := json.Unmarshal(raw, &shop); err != nil || shop == nil {
		return nil, errors.New("invalid OneStopShop")
	}
	var sections, offers []json.RawMessage
	if json.Unmarshal(shop["ShopSections"], &sections) != nil || json.Unmarshal(shop["Offers"], &offers) != nil {
		return nil, errors.New("invalid shop layout")
	}
	var layout []fields
	for i, id := range ids {
		layout = append(layout, fields{"OfferId": id, "Priority": i + 1, "CellType": 2})
		entry, _ := json.Marshal(fields{
			"Name": id, "PurchasableItem": id, "OfferType": 1, "MaxBuyCount": 1,
			"StartDateTime": offerStart, "EndDateTime": offerEnd, "Platforms": []int{switchPlatform},
			"StaticOfferData": fields{"Priority": i + 1, "Image": ""},
		})
		offers = append(offers, entry)
	}
	section, _ := json.Marshal(fields{
		"SectionID": "openpak_rewards", "SectionName": "OpenPak Rewards", "SectionType": 3, "Priority": 1,
		"StartTime": offerStart, "EndTime": offerEnd, "Platforms": []int{switchPlatform},
		"OffersLayout": layout, "Subsections": []any{}, "ExtrasIds": []string{},
	})
	shop["ShopSections"], _ = json.Marshal(append(sections, section))
	shop["Offers"], _ = json.Marshal(offers)
	return json.Marshal(shop)
}
