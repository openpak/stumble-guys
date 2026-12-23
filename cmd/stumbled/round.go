package main

import (
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Round finish endpoints and progression (verified in Switch 0.81.0.21):
//   - POST /round/finish/v4            (GameEndRewardsNetworkController.RoundFinishV4, RVA 0x51A9AD0)
//   - POST /round/eventfinish/v4       (GameEndRewardsNetworkController.RoundFinishV4GameEvents, RVA 0x51A9C10)
//   - POST /round/tournament/finish/*  (RoundFinishV4TournamentsX 0x51A9D50, v3 0x52CB020, v1 0x4FBC9B0)
//   - POST /round/finish/v3/*          (Backend.FinishRound, RVA 0x4FBC870)
//   - POST /round/customroundfinish/*  (GameEndRewardsNetworkController.FinishCustomPartyRound, RVA 0x51A9E90)
//
// All of these run through Backend.HandleResponse (RVA 0x4FB9A60), which updates User.Me whenever
// the JSON response begins with {"User": (BackendUserResponse).

type roundKind int

const (
	roundKindV4 roundKind = iota
	roundKindV3
	roundKindCustom
	roundKindEvent
	roundKindTournament
)

// Client RewardType enum values (TypeDefIndex 885, used by BackendReward).
const (
	rewardTypePassTokens = 5
	rewardTypeXP         = 6
	rewardTypeTrophies   = 7
	rewardTypeCrowns     = 8
)

// Client RewardSource enum values (TypeDefIndex 1445).
const (
	rewardSourceUnknown    = 0
	rewardSourceEventRound = 3
	rewardSourceTournament = 6
)

type roundRewardSpec struct {
	PassTokens int `json:"PassTokens"`
	Trophies   int `json:"Trophies"`
	XP         int `json:"XP"`
	GlobalLTC  int `json:"GlobalLTC"`
	Crowns     int `json:"Crowns"`
}

// defaultRoundRewards is used when the served SharedData omits RoundRewards.
var defaultRoundRewards = []roundRewardSpec{
	{XP: 100, Trophies: 5, PassTokens: 10, Crowns: 0},  // eliminated in round 1 (0 rounds won)
	{XP: 150, Trophies: 10, PassTokens: 20, Crowns: 0}, // eliminated in round 2 (1 round won)
	{XP: 200, Trophies: 20, PassTokens: 30, Crowns: 0}, // eliminated in round 3 (2 rounds won)
	{XP: 300, Trophies: 30, PassTokens: 40, Crowns: 1}, // won final round (3 rounds won)
}

type roundFinishV4Request struct {
	SignedPayload        string                `json:"SignedPayload"`
	ClientViewPlacements *clientViewPlacements `json:"ClientViewPlacements"`
	ClientViewPayload    *gamePayload          `json:"ClientViewPayload"`
	LevelIds             []string              `json:"LevelIds"`
	FriendsCount         *int                  `json:"FriendsCount"`
	MissionsProgression  map[string]int        `json:"MissionsProgression"`
}

type clientViewPlacements struct {
	Round      int         `json:"Round"`
	GameId     string      `json:"GameId"`
	Placements map[int]int `json:"Placements"`
}

type gamePayload struct {
	GameType       string                   `json:"GameType"`
	VariantId      string                   `json:"VariantId"`
	GameId         string                   `json:"GameId"`
	ExpectedRounds int                      `json:"ExpectedRounds"`
	CurrentRound   int                      `json:"CurrentRound"`
	StartingUsers  int                      `json:"StartingUsers"`
	UsersLastRound map[int]int              `json:"UsersLastRound"`
	RoundPayloads  map[int]roundPayloadWire `json:"RoundPayloads"`
	Placements     map[int]int              `json:"Placements"`
	FrameNumber    int                      `json:"FrameNumber"`
}

type roundPayloadWire struct {
	LevelId           string      `json:"LevelId"`
	Placements        map[int]int `json:"Placements"`
	EliminatedPlayers []int       `json:"EliminatedPlayers"`
	Type              string      `json:"Type"`
}

type roundFinishV3Request struct {
	Round               int            `json:"Round"`
	CollectedCurrencies map[string]int `json:"CollectedCurrencies"`
	GameId              string         `json:"GameId"`
	GameType            any            `json:"GameType"`
	GameTypeId          string         `json:"GameTypeId"`
	PartyType           any            `json:"PartyType"`
	LevelIds            []string       `json:"LevelIds"`
	SignedPayload       string         `json:"SignedPayload"`
	MissionsProgression map[string]int `json:"MissionsProgression"`
	FriendsCount        int            `json:"FriendsCount"`
}

type roundKey struct {
	userID int
	gameID string
}

// roundTracker prevents duplicate round-finish requests for the same (user, game) from
// double-awarding crowns, trophies, or XP.
type roundTracker struct {
	mu   sync.Mutex
	seen map[roundKey]struct{}
}

func newRoundTracker() *roundTracker {
	return &roundTracker{seen: map[roundKey]struct{}{}}
}

func (rt *roundTracker) claim(userID int, gameID string) bool {
	if rt == nil || gameID == "" {
		return true
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	k := roundKey{userID: userID, gameID: gameID}
	if _, exists := rt.seen[k]; exists {
		return false
	}
	if len(rt.seen) >= 10000 {
		rt.seen = map[roundKey]struct{}{}
	}
	rt.seen[k] = struct{}{}
	return true
}

func (s *server) roundRewardFor(roundsWon int) roundRewardSpec {
	list := defaultRoundRewards
	if len(s.shared) > 0 {
		var doc struct {
			RoundRewards []roundRewardSpec `json:"RoundRewards"`
		}
		if json.Unmarshal(s.shared, &doc) == nil && len(doc.RoundRewards) > 0 {
			list = doc.RoundRewards
		}
	}
	if roundsWon < 0 {
		roundsWon = 0
	}
	if roundsWon >= len(list) {
		roundsWon = len(list) - 1
	}
	return list[roundsWon]
}

func roundsWonFromV4(req roundFinishV4Request, userID int) (roundsWon int, gameID string, isCustom bool) {
	if p := req.ClientViewPayload; p != nil {
		gameID = p.GameId
		gt := strings.ToUpper(strings.TrimSpace(p.GameType))
		if gt == "CUSTOM_PARTY" || gt == "CUSTOMPARTY" {
			isCustom = true
		}
		if lastRound, ok := p.UsersLastRound[userID]; ok && lastRound > 0 {
			roundsWon = resolveRoundOutcome(lastRound, p.ExpectedRounds, userID, p.RoundPayloads, p.Placements)
			return clampRounds(roundsWon), gameID, isCustom
		}
		// Fallback: scan RoundPayloads for highest round containing this player.
		bestRound := 0
		for rn, rp := range p.RoundPayloads {
			if rn > bestRound {
				if _, ok := rp.Placements[userID]; ok || slices.Contains(rp.EliminatedPlayers, userID) {
					bestRound = rn
				}
			}
		}
		if bestRound > 0 {
			roundsWon = resolveRoundOutcome(bestRound, p.ExpectedRounds, userID, p.RoundPayloads, p.Placements)
			return clampRounds(roundsWon), gameID, isCustom
		}
		if place, ok := p.Placements[userID]; ok {
			r := p.CurrentRound
			if r <= 0 {
				r = p.ExpectedRounds
			}
			if place == 1 && r > 0 {
				return clampRounds(r), gameID, isCustom
			}
			return clampRounds(r - 1), gameID, isCustom
		}
		if p.CurrentRound > 0 {
			return clampRounds(p.CurrentRound - 1), gameID, isCustom
		}
	}
	if cvp := req.ClientViewPlacements; cvp != nil {
		if gameID == "" {
			gameID = cvp.GameId
		}
		if place, ok := cvp.Placements[userID]; ok && place == 1 && cvp.Round > 0 {
			return clampRounds(cvp.Round), gameID, isCustom
		}
		if cvp.Round > 0 {
			return clampRounds(cvp.Round - 1), gameID, isCustom
		}
	}
	return 0, gameID, isCustom
}

func resolveRoundOutcome(lastRound, expectedRounds, userID int, payloads map[int]roundPayloadWire, legacyPlacements map[int]int) int {
	if rp, ok := payloads[lastRound]; ok {
		if slices.Contains(rp.EliminatedPlayers, userID) {
			return lastRound - 1
		}
		if place, hasPlace := rp.Placements[userID]; hasPlace {
			if place == 1 {
				return lastRound
			}
			return lastRound - 1
		}
		if expectedRounds > 0 && lastRound >= expectedRounds {
			return lastRound
		}
		return lastRound - 1
	}
	if place, ok := legacyPlacements[userID]; ok {
		if place == 1 {
			return lastRound
		}
		return lastRound - 1
	}
	if expectedRounds > 0 && lastRound >= expectedRounds {
		return lastRound
	}
	return lastRound - 1
}

func clampRounds(n int) int {
	if n < 0 {
		return 0
	}
	if n > 3 {
		return 3
	}
	return n
}

func isCustomPartyType(v any) bool {
	switch x := v.(type) {
	case string:
		u := strings.ToUpper(strings.TrimSpace(x))
		return u == "CUSTOM" || u == "CUSTOM_PARTY" || u == "CUSTOMPARTY"
	case float64:
		return int(x) == 2 // PartyType.CUSTOM = 2
	}
	return false
}

func (s *server) handleRoundFinish(w http.ResponseWriter, r *http.Request, id identity, body []byte, kind roundKind) {
	logRequest("api round", r, body)
	if s.users == nil || id.Session == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	a := s.users.byToken(id.Session)
	if a == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var (
		roundsWon int
		gameID    string
		isCustom  = kind == roundKindCustom
	)
	switch kind {
	case roundKindV4, roundKindEvent, roundKindTournament:
		var req roundFinishV4Request
		if len(body) > 0 && json.Unmarshal(body, &req) == nil {
			var customPayload bool
			roundsWon, gameID, customPayload = roundsWonFromV4(req, a.ID)
			if customPayload {
				isCustom = true
			}
		}
		// Tournament v1/v3 may post RoundFinishV3Request shape instead of V4.
		if kind == roundKindTournament && gameID == "" && roundsWon == 0 {
			var v3 roundFinishV3Request
			if len(body) > 0 && json.Unmarshal(body, &v3) == nil {
				roundsWon = clampRounds(v3.Round)
				gameID = v3.GameId
			}
		}
	case roundKindV3, roundKindCustom:
		var req roundFinishV3Request
		if len(body) > 0 && json.Unmarshal(body, &req) == nil {
			roundsWon = clampRounds(req.Round)
			gameID = req.GameId
			if isCustomPartyType(req.PartyType) {
				isCustom = true
			}
		}
	}

	rewards := []fields{}
	if !isCustom && s.rounds.claim(a.ID, gameID) {
		rw := s.roundRewardFor(roundsWon)
		s.users.update(a, func(a *account) {
			a.Crowns += rw.Crowns
			a.SkillRating += rw.Trophies
			a.XP += rw.XP
		})
		src := rewardSourceUnknown
		switch kind {
		case roundKindEvent:
			src = rewardSourceEventRound
		case roundKindTournament:
			src = rewardSourceTournament
		}
		addReward := func(rt, amount int) {
			if amount > 0 {
				rewards = append(rewards, fields{
					"Type":          rt,
					"TypeInfo":      "",
					"Amount":        amount,
					"SourceType":    src,
					"NestedRewards": []any{},
				})
			}
		}
		addReward(rewardTypeCrowns, rw.Crowns)
		addReward(rewardTypeTrophies, rw.Trophies)
		addReward(rewardTypeXP, rw.XP)
		addReward(rewardTypePassTokens, rw.PassTokens)
		log.Printf("[stumble] round finish user=%d kind=%d game=%q won=%d +%dcrowns +%dtrophies +%dxp",
			a.ID, kind, gameID, roundsWon, rw.Crowns, rw.Trophies, rw.XP)
	}

	s.fill(r.Context(), a)
	verified := s.walletOwner(r, id.NSAID)
	inv := s.rewards.lookup(r.Context(), a.Key, verified)
	out := s.userResponse(a, "", "", id, inv, verified)
	out.User["Rewards"] = rewards
	writeJSON(w, http.StatusOK, out)
}
