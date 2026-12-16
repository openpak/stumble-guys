package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerifiedTokenLogin(t *testing.T) {
	s, err := newServer(testDSN(t), "", "", []byte("test"))
	if err != nil {
		t.Fatal(err)
	}
	token := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"owner"}`)) + ".signature"
	var owner = "owner"
	points := 129
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/switch/identity":
			var in map[string]string
			if r.Method != "POST" || r.Header.Get("X-Internal-Key") != "nx" || json.NewDecoder(r.Body).Decode(&in) != nil || in["id_token"] != token {
				t.Error("identity check")
			}
			fmt.Fprintf(w, `{"baas_user_id":%q}`, owner)
		case "/internal/v1/adapter/inventory":
			if r.Method != "GET" || r.URL.Query().Get("subject") != "owner" || r.Header.Get("X-Internal-Key") != "rewards" {
				t.Error("wrong inventory request")
			}
			if points < 0 {
				w.WriteHeader(503)
				return
			}
			w.Header().Set("ETag", fmt.Sprintf(`"%d"`, points))
			fmt.Fprintf(w, `{"account":"linked","balance":%d}`, points)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer h.Close()
	s.rewards = newRewardsInventoryClient(h.URL, "rewards", h.Client())
	s.nxURL, s.nxKey = h.URL, "nx"
	login := func(want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/user/login", strings.NewReader(`{"DeviceId":"d","Version":"0.82"}`))
		r.Host = "api.stumbleguys.com"
		r.Header.Set("x-authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		var out struct {
			User struct{ Balances []tokenBalance }
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatal(rec.Code)
		}
		b := out.User.Balances
		if want < 0 {
			if len(b) != 0 {
				t.Fatal("unverified or stale balance disclosed")
			}
			return
		}
		if len(b) != 1 || b[0].Name != "tokens" || int(b[0].Amount) != want {
			t.Fatalf("balances %+v, want %d", b, want)
		}
	}
	login(129)
	points = 49
	login(49)
	owner = "other"
	login(-1)
	owner = "owner"
	points = -1
	login(-1)
	s.nxKey = ""
	login(-1)
}
