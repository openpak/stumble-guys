package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Matchmaking has two halves. The API signs a ticket (/matchmaking/create/signature/latest):
// MatchMakingCreationResponse {Parameters, Signature}. The client posts that JSON unchanged to the
// matchmaker (POST /request) and polls GET /request/{RequestId} until the result is Matched, then
// joins the Photon room the result names. Photon Quantum runs the round; nothing here simulates.

// mmParams is MatchMakingParameters, as signed by the API and echoed back to the matchmaker.
type mmParams struct {
	RequestId                    string
	UserId                       int
	UserName                     string
	UserSkin                     string
	UserMMR                      int
	SecureMainMmr                string
	Region                       string
	Platform                     string
	Version                      string
	UserVersion                  string
	GameMode                     string
	Variant                      string
	Suffix                       string
	IsCrossPlatform              bool
	AllowInsufficientPlayerCount bool
	MaxPlayers                   int
	IncludedLocally              int
	InclusionList                map[string]any
	ClientAppVersion             string
}

// MatchMakingResultStatus.
const (
	mmError      = 0
	mmInProgress = 1
	mmMatched    = 2
	mmNotFound   = 3
	mmExpired    = 4
)

// fillWait is how long a lobby waits for more players before it starts with the ones it has
// (the game fills the rest with bots).
var fillWait = 15 * time.Second

// mmTTL bounds how long finished lobbies and requests stay in memory.
const mmTTL = 15 * time.Minute

type mmRequest struct {
	p       mmParams
	created time.Time
	lobby   *lobby
}

type lobby struct {
	key     string
	room    string
	opened  time.Time
	max     int
	members []*mmRequest
	closed  bool
}

type matchmaker struct {
	mu       sync.Mutex
	requests map[string]*mmRequest
	open     map[string]*lobby
	tickets  map[string]mmParams // the last ticket signed for a session, for a request that arrives without it
}

func newMatchmaker() *matchmaker {
	return &matchmaker{requests: map[string]*mmRequest{}, open: map[string]*lobby{}, tickets: map[string]mmParams{}}
}

// matchmakingTicket answers the API's ticket call with signed parameters for this player.
func (s *server) matchmakingTicket(w http.ResponseWriter, r *http.Request, body []byte) {
	logRequest("api", r, body)
	var req struct {
		Region, GameMode, Variant string
		IncludedLocally           int
		StumblePartyParameters    *struct{ MaxPlayers int }
	}
	json.Unmarshal(body, &req)
	a := s.users.byToken(requestIdentity(r).Session)
	p := mmParams{
		RequestId:       randHex(16),
		Region:          req.Region,
		Platform:        "Switch",
		Version:         r.URL.Query().Get("version"),
		GameMode:        req.GameMode,
		Variant:         req.Variant,
		IsCrossPlatform: true,
		// The client asks to start short of a full lobby; bots take the empty slots.
		AllowInsufficientPlayerCount: true,
		MaxPlayers:                   32,
		IncludedLocally:              req.IncludedLocally,
		InclusionList:                map[string]any{},
		ClientAppVersion:             r.URL.Query().Get("version"),
	}
	if req.StumblePartyParameters != nil && req.StumblePartyParameters.MaxPlayers > 0 {
		p.MaxPlayers = req.StumblePartyParameters.MaxPlayers
	}
	if a != nil {
		s.fill(r.Context(), a)
		p.UserId, p.UserName = a.ID, a.Username
		p.UserMMR = a.SkillRating
		p.UserSkin = equippedSkin(a)
	} else {
		p.UserSkin = defaultSkin
	}
	pj, _ := json.Marshal(p)
	// Keyed by session when the call carries one, and always as the newest ticket.
	s.mm.mu.Lock()
	if sess := requestIdentity(r).Session; sess != "" {
		s.mm.tickets[sess] = p
	}
	s.mm.tickets["_newest"] = p
	s.mm.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"Parameters": p, "Signature": s.signJWT(map[string]any{"p": string(pj)})})
}

// matchmakingCreateLobby answers POST /matchmaking/create-lobby (LobbyCreationRequest ->
// LobbyCreationResponse {Ticket}) used by Custom Party, Normal Party, and UGC room creation.
func (s *server) matchmakingCreateLobby(w http.ResponseWriter, r *http.Request, id identity, body []byte) {
	logRequest("api", r, body)
	var req struct {
		LobbyType string `json:"LobbyType"`
		VariantId string `json:"VariantId"`
	}
	json.Unmarshal(body, &req)
	claims := map[string]any{
		"lobbyType": req.LobbyType,
		"variant":   req.VariantId,
		"iat":       time.Now().Unix(),
		"exp":       time.Now().Add(10 * time.Minute).Unix(),
	}
	if s.users != nil && id.Session != "" {
		if a := s.users.byToken(id.Session); a != nil {
			claims["uid"] = a.ID
			claims["sub"] = a.StumbleID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"Ticket": s.signJWT(claims)})
}

// matchmakingFilter answers GET /matchmaking/filter/?optInCrossPlatform=...&isClosedBeta=...&deviceId=...
// with MatchmakingFilterResponse {MatchmakingFilter}.
func (s *server) matchmakingFilter(w http.ResponseWriter, r *http.Request) {
	filter := "openpak_crossplay"
	if strings.EqualFold(r.URL.Query().Get("optInCrossPlatform"), "false") {
		filter = "openpak_switch"
	}
	writeJSON(w, http.StatusOK, map[string]any{"MatchmakingFilter": filter})
}

func equippedSkin(a *account) string {
	if a != nil && len(a.Equipped) > 0 {
		var eq equippedCosmetics
		if json.Unmarshal(a.Equipped, &eq) == nil && eq.Skin != "" {
			return eq.Skin
		}
	}
	return defaultSkin
}

// matchmaking serves matchmaking.stumbleguys.com.
func (s *server) matchmaking(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	logRequest("mm", r, body)
	names := make([]string, 0, len(r.Header))
	for k := range r.Header {
		names = append(names, k)
	}
	log.Printf("[stumble] mm request headers: %s", strings.Join(names, ","))
	switch {
	case r.Method == http.MethodPost && strings.TrimSuffix(path, "/") == "/request":
		var t struct {
			Parameters mmParams
			Signature  string
		}
		if json.Unmarshal(body, &t) != nil || t.Parameters.RequestId == "" {
			// Stumble Guys on the Switch posts "{}" here (measured 2026-11-04): the ticket it was
			// handed does not survive its own serializer. The ticket this session was just signed
			// stands in for it.
			// The ticket may ride in the Authorization header as the signed token (claim "p");
			// otherwise the session's last ticket, otherwise the newest one signed.
			var p mmParams
			ok := false
			if pj := jwtClaim(r.Header.Get("Authorization"), "p"); pj != "" && json.Unmarshal([]byte(pj), &p) == nil && p.RequestId != "" {
				ok = true
			}
			s.mm.mu.Lock()
			if !ok {
				p, ok = s.mm.tickets[requestIdentity(r).Session]
			}
			if !ok {
				p, ok = s.mm.tickets["_newest"]
			}
			s.mm.mu.Unlock()
			if ok {
				log.Printf("[stumble] mm POST /request without parameters; using the session's last ticket")
				writeJSON(w, http.StatusOK, s.mm.add(p, s))
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"Status": mmError})
			return
		}
		writeJSON(w, http.StatusOK, s.mm.add(t.Parameters, s))
	case strings.HasPrefix(path, "/request/") && strings.HasSuffix(path, "/cancel"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/request/"), "/cancel")
		s.mm.cancel(id)
		writeJSON(w, http.StatusOK, map[string]any{"Success": true, "Error": ""})
	case strings.HasPrefix(path, "/request/"):
		writeJSON(w, http.StatusOK, s.mm.status(strings.TrimPrefix(path, "/request/"), s))
	case strings.HasPrefix(path, "/invitation/") && strings.HasSuffix(path, "/join"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/invitation/"), "/join")
		writeJSON(w, http.StatusOK, s.mm.status(id, s))
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"Status": mmNotFound})
	}
}

func (m *matchmaker) add(p mmParams, s *server) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(time.Now())
	if q, ok := m.requests[p.RequestId]; ok {
		return m.resultLocked(q, s)
	}
	key := strings.Join([]string{p.GameMode, p.Variant, p.Region, p.Version}, "|")
	l := m.open[key]
	if l == nil || l.closed {
		l = &lobby{key: key, room: "OP_" + randHex(8), opened: time.Now(), max: p.MaxPlayers}
		m.open[key] = l
		log.Printf("[stumble] mm new lobby %s for %s", l.room, key)
	}
	q := &mmRequest{p: p, created: time.Now(), lobby: l}
	l.members = append(l.members, q)
	m.requests[p.RequestId] = q
	if len(l.members) >= l.max {
		l.closed = true
	}
	return m.resultLocked(q, s)
}

func (m *matchmaker) pruneLocked(now time.Time) {
	cutoff := now.Add(-mmTTL)
	for id, q := range m.requests {
		if q.created.Before(cutoff) {
			delete(m.requests, id)
		}
	}
	for key, l := range m.open {
		if l.closed && l.opened.Before(cutoff) {
			delete(m.open, key)
		}
	}
}

func (m *matchmaker) status(id string, s *server) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, ok := m.requests[id]
	if !ok {
		return map[string]any{"Status": mmNotFound}
	}
	return m.resultLocked(q, s)
}

func (m *matchmaker) cancel(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, ok := m.requests[id]
	if !ok {
		return
	}
	delete(m.requests, id)
	if l := q.lobby; !l.closed {
		for i, x := range l.members {
			if x == q {
				l.members = append(l.members[:i], l.members[i+1:]...)
				break
			}
		}
	}
}

func (m *matchmaker) resultLocked(q *mmRequest, s *server) map[string]any {
	l := q.lobby
	if !l.closed && time.Since(l.opened) >= fillWait {
		l.closed = true
		log.Printf("[stumble] mm lobby %s starts with %d player(s)", l.room, len(l.members))
	}
	if !l.closed {
		return map[string]any{"Status": mmInProgress, "Room": "", "Users": []any{}, "Ticket": "", "Region": q.p.Region}
	}
	users := make([]map[string]any, 0, len(l.members))
	for _, x := range l.members {
		users = append(users, map[string]any{"UserId": x.p.UserId, "UserName": x.p.UserName, "UserSkin": x.p.UserSkin, "SuitableCandidatesCount": len(l.members)})
	}
	return map[string]any{
		"Status":           mmMatched,
		"Room":             l.room,
		"Users":            users,
		"Ticket":           s.signJWT(map[string]any{"room": l.room, "uid": q.p.UserId, "exp": time.Now().Add(10 * time.Minute).Unix()}),
		"ClientAppVersion": q.p.Version,
		"Region":           q.p.Region,
	}
}
