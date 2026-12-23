package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// Highscore leaderboards:
//   - GET /highscore/crowns/list?start={0}&count={1}&country={2}&console={3} (Backend.ListCrowns, RVA 0x4FBB4A0)
//   - GET /highscore/rank/list?start={0}&count={1}&country={2}&console={3}   (Backend.ListRanks, RVA 0x4FBB270)
//
// RankingViewController.RankResult deserializes {"scores": [{"User": {...}}, ...]}, reading
// User.SkillRating (+0x98, RVA 0x4DE9060) for trophies and User.Crowns (+0x9C, RVA 0x4DE9070)
// for crowns.

type rankResult struct {
	Scores []rankLeaderboardItem `json:"scores"`
}

type rankLeaderboardItem struct {
	User map[string]any `json:"User"`
}

func (s *server) handleHighscore(w http.ResponseWriter, r *http.Request, orderBy string) {
	q := r.URL.Query()
	start := parseIntParam(q.Get("start"), 0, 0, 10000)
	count := parseIntParam(q.Get("count"), 50, 1, 100)
	country := strings.ToUpper(strings.TrimSpace(q.Get("country")))
	if country == "ALL" || country == "GLOBAL" {
		country = ""
	}
	if s.users == nil {
		writeJSON(w, http.StatusOK, rankResult{Scores: []rankLeaderboardItem{}})
		return
	}

	dbStart, dbCount := start, count
	if country != "" {
		// Country lives in the account core, not stumble_accounts, so fetch a top window and filter
		// after filling core profiles.
		dbStart, dbCount = 0, 500
	}
	accs, err := s.users.topAccounts(r.Context(), orderBy, dbStart, dbCount)
	if err != nil {
		log.Printf("[stumble] highscore %s: %v", orderBy, err)
		writeJSON(w, http.StatusOK, rankResult{Scores: []rankLeaderboardItem{}})
		return
	}

	items := make([]rankLeaderboardItem, 0, min(len(accs), count))
	matched := 0
	for _, a := range accs {
		s.fill(r.Context(), a)
		if country != "" && !strings.EqualFold(a.Country, country) {
			continue
		}
		if country != "" {
			if matched < start {
				matched++
				continue
			}
			matched++
		}
		items = append(items, rankLeaderboardItem{User: leaderboardUser(a)})
		if len(items) >= count {
			break
		}
	}
	writeJSON(w, http.StatusOK, rankResult{Scores: items})
}

func leaderboardUser(a *account) map[string]any {
	eq := defaultEquipped()
	if len(a.Equipped) > 0 {
		var saved equippedCosmetics
		if json.Unmarshal(a.Equipped, &saved) == nil {
			if saved.Skin != "" {
				eq.Skin = saved.Skin
			}
			if saved.Color != "" {
				eq.Color = saved.Color
			}
			if saved.Animation != "" {
				eq.Animation = saved.Animation
			}
			if saved.Footsteps != "" {
				eq.Footsteps = saved.Footsteps
			}
		}
	}
	return map[string]any{
		"Id":                 a.ID,
		"StumbleId":          a.StumbleID,
		"Username":           a.Username,
		"Country":            a.Country,
		"Region":             a.Region,
		"Crowns":             a.Crowns,
		"SkillRating":        a.SkillRating,
		"Experience":         a.XP,
		"NativePlatformName": "Switch",
		"EquippedCosmetics":  eq,
	}
}

func parseIntParam(raw string, def, minVal, maxVal int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return def
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}
