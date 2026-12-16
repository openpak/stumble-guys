package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// The client keeps the user only from a response that starts with {"User": (Backend.HandleResponse).
func TestLoginResponseStartsWithUser(t *testing.T) {
	s, err := newServer(testDSN(t), "", "", []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/user/login", strings.NewReader(`{"DeviceId":"d","Version":"0.81.0.21"}`))
	req.Host = "api.stumbleguys.com"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), `{"User":`) {
		t.Fatalf("code %d body %.80s", rec.Code, rec.Body.String())
	}
	var out struct {
		User struct{ Balances []tokenBalance }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	checkBalances(t, out.User.Balances, -1)
	for _, k := range []string{`"BattlePass":{`, `"PhotonJwt":"ey`, `"StumbleId":"`} {
		if !strings.Contains(rec.Body.String(), k) {
			t.Errorf("missing %s", k)
		}
	}
}

func TestLoginForwardsOpenPakClaimsIntoPhotonJWT(t *testing.T) {
	s, err := newServer(testDSN(t), "", "", []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"nsa-1","openpak":"nx2.123.user.9999999999.sig","bs:did":"deadbeef"}`))
	req := httptest.NewRequest("POST", "/user/login", strings.NewReader(`{"DeviceId":"d","Version":"0.82"}`))
	req.Host = "api.stumbleguys.com"
	req.Header.Set("x-authorization", "eyJhbGciOiJSUzI1NiJ9."+payload+".sig")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
	}
	var out struct {
		PhotonJwt string `json:"PhotonJwt"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if got := jwtClaim(out.PhotonJwt, "openpak"); got != "nx2.123.user.9999999999.sig" {
		t.Fatalf("openpak claim = %q", got)
	}
	if got := jwtClaim(out.PhotonJwt, "bs:did"); got != "deadbeef" {
		t.Fatalf("bs:did claim = %q", got)
	}
}

func TestPhotonJWTForwardsOpenPakClaims(t *testing.T) {
	s := &server{key: []byte("k")}
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"nsa-1","openpak":"nx2.123.user.9999999999.sig","bs:did":"deadbeef"}`))
	req := httptest.NewRequest("POST", "/user/login", nil)
	req.Header.Set("x-authorization", "eyJhbGciOiJSUzI1NiJ9."+payload+".sig")
	id := requestIdentity(req)
	tok := s.photonJWT(&account{ID: 7, StumbleID: "S7", Username: "Test"}, id)
	if got := jwtClaim(tok, "openpak"); got != "nx2.123.user.9999999999.sig" {
		t.Fatalf("openpak claim = %q", got)
	}
	if got := jwtClaim(tok, "bs:did"); got != "deadbeef" {
		t.Fatalf("bs:did claim = %q", got)
	}
}
