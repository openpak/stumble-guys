package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// BackendBalance uses signed 32-bit amounts. Tokens never regenerate locally.
type tokenBalance struct {
	Name                                    string
	Amount                                  int32
	SecondsPerUnit, MaxAmount, SecondsSince int32
}

func walletAmount(points int64) int32 {
	return int32(min(max(points, 0), int64(math.MaxInt32)))
}

// The decoded request claims alone cannot authorize a wallet read. Ask the
// issuer to verify the complete ID token and match its linked owner.
func (s *server) walletOwner(r *http.Request, subject string) bool {
	if s.rewards == nil || s.nxURL == "" || s.nxKey == "" || subject == "" || strings.HasPrefix(subject, "device:") {
		return false
	}
	token := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("x-authorization")), "Bearer ")
	if token == "" {
		return false
	}
	payload, _ := json.Marshal(map[string]string{"id_token": token})
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.nxURL, "/")+"/internal/switch/identity", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", s.nxKey)
	resp, err := s.rewards.http.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var owner struct {
		Subject string `json:"baas_user_id"`
	}
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&owner) == nil && owner.Subject == subject
}
