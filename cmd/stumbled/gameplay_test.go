package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// memStore is a thread-safe in-memory accountStore for unit tests that run without Postgres.
type memStore struct {
	mu      sync.Mutex
	nextID  int
	byKey   map[string]*account
	byTok   map[string]*account
	entries [][]byte
}

func newMemStore() *memStore {
	return &memStore{
		nextID: 1001,
		byKey:  map[string]*account{},
		byTok:  map[string]*account{},
	}
}

func cloneAccount(a *account) *account {
	if a == nil {
		return nil
	}
	cp := *a
	if len(a.Equipped) > 0 {
		cp.Equipped = append(json.RawMessage(nil), a.Equipped...)
	}
	if len(a.Settings) > 0 {
		cp.Settings = append(json.RawMessage(nil), a.Settings...)
	}
	return &cp
}

func (m *memStore) get(key string) *account {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.byKey[key]; ok {
		return cloneAccount(a)
	}
	a := &account{
		ID:        m.nextID,
		Key:       key,
		StumbleID: "sid-" + itoa(m.nextID),
		Token:     "tok-" + itoa(m.nextID),
		Created:   "2026-01-01T00:00:00Z",
		Region:    "eu",
	}
	m.nextID++
	m.byKey[key] = a
	m.byTok[a.Token] = a
	return cloneAccount(a)
}

func (m *memStore) byToken(tok string) *account {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneAccount(m.byTok[tok])
}

func (m *memStore) update(a *account, f func(*account)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := m.byKey[a.Key]
	if stored == nil {
		f(a)
		return
	}
	f(stored)
	*a = *cloneAccount(stored)
}

func (m *memStore) keepCollector(_ string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, append([]byte(nil), body...))
}

func (m *memStore) eraseBaas(_ context.Context, baas []string) (int, []int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []int
	n := 0
	for _, k := range baas {
		if a, ok := m.byKey[k]; ok {
			ids = append(ids, a.ID)
			delete(m.byKey, k)
			delete(m.byTok, a.Token)
			n++
		}
	}
	return n, ids, nil
}

func (m *memStore) topAccounts(_ context.Context, orderBy string, start, count int) ([]*account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := make([]*account, 0, len(m.byKey))
	for _, a := range m.byKey {
		all = append(all, cloneAccount(a))
	}
	sort.Slice(all, func(i, j int) bool {
		if orderBy == "skill_rating" {
			if all[i].SkillRating != all[j].SkillRating {
				return all[i].SkillRating > all[j].SkillRating
			}
			if all[i].Crowns != all[j].Crowns {
				return all[i].Crowns > all[j].Crowns
			}
			return all[i].ID < all[j].ID
		}
		if all[i].Crowns != all[j].Crowns {
			return all[i].Crowns > all[j].Crowns
		}
		if all[i].SkillRating != all[j].SkillRating {
			return all[i].SkillRating > all[j].SkillRating
		}
		return all[i].ID < all[j].ID
	})
	if start >= len(all) {
		return []*account{}, nil
	}
	end := min(start+count, len(all))
	return all[start:end], nil
}

func (m *memStore) Close() {}

func newTestServer(shared string) (*server, *memStore) {
	ms := newMemStore()
	if shared == "" {
		shared = `{}`
	}
	return &server{
		users:  ms,
		shared: json.RawMessage(shared),
		key:    []byte("test-jwt-key"),
		mm:     newMatchmaker(),
		rounds: newRoundTracker(),
	}, ms
}

func authedReq(method, host, target, token, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = host
	if token != "" {
		req.Header.Set("authorization", `{"Token":"`+token+`"}`)
	}
	return req
}

func TestRoundFinishV4WinLossDedupAndCustomParty(t *testing.T) {
	s, ms := newTestServer(`{}`)
	a := ms.get("nsa:p1")

	// Unauthorized without session token.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/finish/v4", "", `{}`))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing session: got %d want 401", rec.Code)
	}

	// Win all 3 rounds in a Regular match.
	winBody := `{
		"ClientViewPayload": {
			"GameType": "REGULAR",
			"GameId": "game-win-1",
			"ExpectedRounds": 3,
			"CurrentRound": 3,
			"UsersLastRound": {"` + itoa(a.ID) + `": 3},
			"RoundPayloads": {
				"3": {"LevelId": "level3_blockdash", "Placements": {"` + itoa(a.ID) + `": 1}, "EliminatedPlayers": []}
			}
		}
	}`
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/finish/v4", a.Token, winBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("v4 win code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Body.String(), `{"User":`) {
		t.Fatalf("v4 response must start with {\"User\":, got %.60s", rec.Body.String())
	}
	var resp struct {
		User struct {
			Crowns      int
			SkillRating int
			Experience  int
			Rewards     []struct {
				Type       int
				Amount     int
				SourceType int
			}
		}
		PhotonJwt string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.User.Crowns != 1 || resp.User.SkillRating != 30 || resp.User.Experience != 300 {
		t.Fatalf("unexpected progression after win: %+v", resp.User)
	}
	if len(resp.User.Rewards) != 4 {
		t.Fatalf("expected 4 rewards (crowns, trophies, xp, pass tokens), got %+v", resp.User.Rewards)
	}
	if resp.PhotonJwt == "" {
		t.Fatal("missing refreshed PhotonJwt")
	}

	// Duplicate submission for the same GameId must not double-award.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/finish/v4", a.Token, winBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate code=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.User.Crowns != 1 || resp.User.SkillRating != 30 || resp.User.Experience != 300 || len(resp.User.Rewards) != 0 {
		t.Fatalf("duplicate double-awarded: %+v", resp.User)
	}

	// Eliminated in round 2 (1 round won): 0 crowns, +10 trophies, +150 XP.
	lossBody := `{
		"ClientViewPayload": {
			"GameType": "REGULAR",
			"GameId": "game-loss-2",
			"ExpectedRounds": 3,
			"CurrentRound": 2,
			"UsersLastRound": {"` + itoa(a.ID) + `": 2},
			"RoundPayloads": {
				"2": {"LevelId": "level2_honey", "Placements": {}, "EliminatedPlayers": [` + itoa(a.ID) + `]}
			}
		}
	}`
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/finish/v4", a.Token, lossBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("v4 loss code=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.User.Crowns != 1 || resp.User.SkillRating != 40 || resp.User.Experience != 450 {
		t.Fatalf("unexpected progression after round 2 elimination: %+v", resp.User)
	}

	// Custom party finish must not grant crowns, trophies, or XP, but returns valid BackendUserResponse.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/customroundfinish/extra", a.Token, `{"Round":3,"GameId":"custom-1","PartyType":2}`))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), `{"User":`) {
		t.Fatalf("custom finish code=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.User.Crowns != 1 || resp.User.SkillRating != 40 || resp.User.Experience != 450 || len(resp.User.Rewards) != 0 {
		t.Fatalf("custom party altered progression: %+v", resp.User)
	}

	// Round check endpoint.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/check", a.Token, `{"UserIDs":[1001]}`))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Valid":true`) {
		t.Fatalf("round check: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRoundFinishReadsSharedDataRoundRewards(t *testing.T) {
	shared := `{"RoundRewards":[
		{"PassTokens":5,"Trophies":1,"XP":50,"Crowns":0},
		{"PassTokens":10,"Trophies":5,"XP":100,"Crowns":0},
		{"PassTokens":15,"Trophies":15,"XP":200,"Crowns":0},
		{"PassTokens":50,"Trophies":45,"XP":500,"Crowns":2}
	]}`
	s, ms := newTestServer(shared)
	a := ms.get("nsa:p2")

	// V3 endpoint with trailing extra params.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/finish/v3/3", a.Token, `{"Round":3,"GameId":"v3-1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("v3 code=%d body=%s", rec.Code, rec.Body.String())
	}
	got := ms.byToken(a.Token)
	if got.Crowns != 2 || got.SkillRating != 45 || got.XP != 500 {
		t.Fatalf("shared RoundRewards not applied: %+v", got)
	}

	// Event finish uses SourceType=3.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/eventfinish/v4", a.Token,
		`{"ClientViewPlacements":{"Round":1,"GameId":"ev-1","Placements":{"`+itoa(a.ID)+`":2}}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("event finish code=%d", rec.Code)
	}
	var out struct {
		User struct {
			Rewards []struct{ SourceType int }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.User.Rewards) == 0 || out.User.Rewards[0].SourceType != rewardSourceEventRound {
		t.Fatalf("expected event SourceType=3, got %+v", out.User.Rewards)
	}
}

func TestHighscoreLeaderboardsAndCountryFilter(t *testing.T) {
	s, ms := newTestServer(`{}`)
	p1 := ms.get("nsa:a")
	p2 := ms.get("nsa:b")
	p3 := ms.get("nsa:c")
	ms.update(p1, func(a *account) { a.Crowns = 5; a.SkillRating = 500; a.Equipped = json.RawMessage(`{"Skin":"SKIN9"}`) })
	ms.update(p2, func(a *account) { a.Crowns = 12; a.SkillRating = 200 })
	ms.update(p3, func(a *account) { a.Crowns = 8; a.SkillRating = 900 })

	s.profiles = newProfileCache(&fakeProfiles{byKey: map[string]profile{
		"nsa:a": {AccountID: "1", Name: "Alice", Country: "US"},
		"nsa:b": {AccountID: "2", Name: "Bruno", Country: "BR"},
		"nsa:c": {AccountID: "3", Name: "Carla", Country: "US"},
	}}, time.Minute)

	// Crowns leaderboard: Bruno (12), Carla (8), Alice (5).
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/highscore/crowns/list?start=0&count=2&country=&console=Switch", "", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("crowns code=%d", rec.Code)
	}
	var res struct {
		Scores []struct {
			User struct {
				Id          int
				Username    string
				Country     string
				Crowns      int
				SkillRating int
			}
		} `json:"scores"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 2 || res.Scores[0].User.Username != "Bruno" || res.Scores[0].User.Crowns != 12 || res.Scores[1].User.Username != "Carla" {
		t.Fatalf("unexpected crowns order: %+v", res.Scores)
	}

	// Trophy (SkillRating) leaderboard filtered by country=US: Carla (900), Alice (500).
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/highscore/rank/list?start=0&count=10&country=US&console=Switch", "", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("rank code=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 2 || res.Scores[0].User.Username != "Carla" || res.Scores[0].User.SkillRating != 900 || res.Scores[1].User.Username != "Alice" {
		t.Fatalf("unexpected US rank order: %+v", res.Scores)
	}
}

func TestMatchmakingCreateLobbyFilterAndUserSkin(t *testing.T) {
	s, ms := newTestServer(`{}`)
	a := ms.get("nsa:mm1")
	ms.update(a, func(a *account) {
		a.SkillRating = 350
		a.Equipped = json.RawMessage(`{"Skin":"SKIN42","Color":"COLOR2"}`)
	})

	// POST /matchmaking/create-lobby returns signed Ticket.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/matchmaking/create-lobby", a.Token, `{"LobbyType":"CustomParty","VariantId":"v1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("create-lobby code=%d body=%s", rec.Code, rec.Body.String())
	}
	var lobbyResp struct{ Ticket string }
	if err := json.Unmarshal(rec.Body.Bytes(), &lobbyResp); err != nil || lobbyResp.Ticket == "" {
		t.Fatalf("create-lobby bad response: %s", rec.Body.String())
	}
	if got := jwtClaim(lobbyResp.Ticket, "lobbyType"); got != "CustomParty" {
		t.Fatalf("lobbyType claim = %q", got)
	}

	// GET /matchmaking/filter/
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/matchmaking/filter/?optInCrossPlatform=True&isClosedBeta=False&deviceId=d", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"MatchmakingFilter":"openpak_crossplay"`) {
		t.Fatalf("filter crossplay: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/matchmaking/filter/?optInCrossPlatform=False&isClosedBeta=False&deviceId=d", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"MatchmakingFilter":"openpak_switch"`) {
		t.Fatalf("filter switch-only: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// POST /matchmaking/create/signature/latest populates UserSkin and UserMMR.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/matchmaking/create/signature/latest?version=0.81.0.21", a.Token, `{"Region":"eu","GameMode":"Normal","Variant":"default"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("ticket code=%d", rec.Code)
	}
	var ticketResp struct {
		Parameters mmParams
		Signature  string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ticketResp); err != nil {
		t.Fatal(err)
	}
	if ticketResp.Parameters.UserSkin != "SKIN42" || ticketResp.Parameters.UserMMR != 350 || ticketResp.Parameters.ClientAppVersion != "0.81.0.21" {
		t.Fatalf("ticket params: %+v", ticketResp.Parameters)
	}

	// POST /request on matchmaking host + PUT /invitation/{id}/join check.
	reqBody, _ := json.Marshal(ticketResp)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "matchmaking.stumbleguys.com", "/request", a.Token, string(reqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("mm POST /request code=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPut, "matchmaking.stumbleguys.com", "/invitation/"+ticketResp.Parameters.RequestId+"/join", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Status":1`) {
		t.Fatalf("mm PUT /invitation/join code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Pruning clears expired entries.
	s.mm.mu.Lock()
	s.mm.requests[ticketResp.Parameters.RequestId].created = time.Now().Add(-time.Hour)
	s.mm.requests[ticketResp.Parameters.RequestId].lobby.closed = true
	s.mm.requests[ticketResp.Parameters.RequestId].lobby.opened = time.Now().Add(-time.Hour)
	s.mm.pruneLocked(time.Now())
	remainingReqs, remainingOpen := len(s.mm.requests), len(s.mm.open)
	s.mm.mu.Unlock()
	if remainingReqs != 0 || remainingOpen != 0 {
		t.Fatalf("prune did not clear expired state: reqs=%d open=%d", remainingReqs, remainingOpen)
	}
}

func TestUserSettingsPhotonRegionAndStructuredResponses(t *testing.T) {
	s, ms := newTestServer(`{}`)
	a := ms.get("nsa:set1")

	// PUT /usersettings/photonregion persists region.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPut, "api.stumbleguys.com", "/usersettings/photonregion", a.Token, `{"PhotonRegion":"USW"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("photonregion code=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := ms.byToken(a.Token).Region; got != "usw" {
		t.Fatalf("region = %q want usw", got)
	}

	// Invalid region rejected with 400.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPut, "api.stumbleguys.com", "/usersettings/photonregion", a.Token, `{"PhotonRegion":"../bad"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid region code=%d want 400", rec.Code)
	}

	// POST /usersettings updates notification settings, GET /usersettings reads both back.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/usersettings", a.Token,
		`{"FriendIsOnlinePush":true,"InvitedToPartyPush":true,"PartyInviteToastNotification":true,"PartyInviteInGameToastNotification":false}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /usersettings code=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/usersettings", a.Token, ""))
	var us userSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &us); err != nil {
		t.Fatal(err)
	}
	if !us.FriendIsOnlinePush || !us.InvitedToPartyPush || !us.PartyInviteToastNotification || us.PartyInviteInGameToastNotification || us.PhotonServerRegion != "usw" {
		t.Fatalf("unexpected settings: %+v", us)
	}

	// POST /user/terms-of-service returns BackendUserResponse with persisted Settings.PhotonServerRegion.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/user/terms-of-service", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), `{"User":`) || !strings.Contains(rec.Body.String(), `"PhotonServerRegion":"usw"`) {
		t.Fatalf("terms response: code=%d body=%.200s", rec.Code, rec.Body.String())
	}

	// Array-shaped endpoints must return JSON arrays (not {}).
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/user/news"},
		{http.MethodGet, "/news/getall"},
		{http.MethodGet, "/discoverability/interactions?matchType=0"},
		{http.MethodPost, "/discoverability/interactions"},
	} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, authedReq(tc.method, "api.stumbleguys.com", tc.path, a.Token, ""))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("%s %s: code=%d body=%q", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Social interactions, playcount, and missions return their expected object schemas.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/social/interactions", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Friends":[]`) || !strings.Contains(rec.Body.String(), `"PartyInvites":[]`) {
		t.Fatalf("social interactions: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/playcount?matchIds=event1,event2", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"event1":0`) || !strings.Contains(rec.Body.String(), `"event2":0`) {
		t.Fatalf("playcount: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/missions", a.Token, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"MissionsProgressionsUpdated":[]`) {
		t.Fatalf("missions: %s", rec.Body.String())
	}
}

func TestGameplayConcurrentRace(t *testing.T) {
	s, ms := newTestServer(`{}`)
	a := ms.get("nsa:race")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			gid := "g-" + itoa(i)
			for j := 0; j < 2; j++ {
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/round/finish/v4", a.Token,
					`{"ClientViewPayload":{"GameType":"REGULAR","GameId":"`+gid+`","ExpectedRounds":3,"CurrentRound":3,"UsersLastRound":{"`+itoa(a.ID)+`":3}}}`))
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, authedReq(http.MethodPut, "api.stumbleguys.com", "/usersettings/photonregion", a.Token, `{"PhotonRegion":"eu"}`))
			rec = httptest.NewRecorder()
			s.ServeHTTP(rec, authedReq(http.MethodGet, "api.stumbleguys.com", "/highscore/crowns/list?start=0&count=10", "", ""))
			rec = httptest.NewRecorder()
			s.ServeHTTP(rec, authedReq(http.MethodPost, "api.stumbleguys.com", "/matchmaking/create-lobby", a.Token, `{"LobbyType":"CustomParty"}`))
		}()
	}
	wg.Wait()
	if got := ms.byToken(a.Token).Crowns; got != 8 {
		t.Fatalf("concurrent dedup crowns = %d, want 8", got)
	}
}
