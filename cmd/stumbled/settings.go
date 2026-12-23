package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// User settings, Photon region preference, policy acceptance, and lightweight metadata routes:
//   - GET/POST /usersettings              (UserSettingsNetworkController, RVA 0x4E04230 / 0x4E049A0)
//   - PUT /usersettings/photonregion      (PhotonRegionDataStorer.SavePhotonRegionOnBackend, RVA 0x51D9790)
//   - POST /user/terms-of-service         (TOSPopupHelper 0x4DB4790 / AgeAndPrivacyPopupHelper 0x4D91CF0)
//   - POST /user/age                      (AgeAndPrivacyPopupHelper.Confirm, RVA 0x4D91AB0)
//   - GET /playcount?matchIds=...         (PlayCountNetworkController.RequestPlayCount, RVA 0x4EFBB00)

// userSettings mirrors UserSettingsResponse (TypeDefIndex 1878).
type userSettings struct {
	FriendIsOnlinePush                 bool   `json:"FriendIsOnlinePush"`
	InvitedToPartyPush                 bool   `json:"InvitedToPartyPush"`
	PartyInviteToastNotification       bool   `json:"PartyInviteToastNotification"`
	PartyInviteInGameToastNotification bool   `json:"PartyInviteInGameToastNotification"`
	PhotonServerRegion                 string `json:"PhotonServerRegion"`
}

func accountSettings(a *account) userSettings {
	out := userSettings{PhotonServerRegion: "eu"}
	if a == nil {
		return out
	}
	if len(a.Settings) > 0 {
		_ = json.Unmarshal(a.Settings, &out)
	}
	if a.Region != "" {
		out.PhotonServerRegion = a.Region
	}
	return out
}

func (s *server) handleUserSettings(w http.ResponseWriter, r *http.Request, id identity, body []byte) {
	var a *account
	if s.users != nil && id.Session != "" {
		a = s.users.byToken(id.Session)
	}
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, accountSettings(a))
		return
	}
	var req struct {
		FriendIsOnlinePush                 bool `json:"FriendIsOnlinePush"`
		InvitedToPartyPush                 bool `json:"InvitedToPartyPush"`
		PartyInviteToastNotification       bool `json:"PartyInviteToastNotification"`
		PartyInviteInGameToastNotification bool `json:"PartyInviteInGameToastNotification"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid settings"})
			return
		}
	}
	out := accountSettings(a)
	out.FriendIsOnlinePush = req.FriendIsOnlinePush
	out.InvitedToPartyPush = req.InvitedToPartyPush
	out.PartyInviteToastNotification = req.PartyInviteToastNotification
	out.PartyInviteInGameToastNotification = req.PartyInviteInGameToastNotification
	if a != nil {
		raw, _ := json.Marshal(out)
		s.users.update(a, func(a *account) { a.Settings = raw })
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handlePhotonRegion(w http.ResponseWriter, r *http.Request, id identity, body []byte) {
	var req struct {
		PhotonRegion string `json:"PhotonRegion"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid region"})
		return
	}
	region := strings.ToLower(strings.TrimSpace(req.PhotonRegion))
	if !validRegion(region) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid region"})
		return
	}
	var a *account
	if s.users != nil && id.Session != "" {
		a = s.users.byToken(id.Session)
	}
	if a != nil {
		s.users.update(a, func(a *account) { a.Region = region })
	}
	out := accountSettings(a)
	out.PhotonServerRegion = region
	writeJSON(w, http.StatusOK, out)
}

func validRegion(region string) bool {
	if region == "" || len(region) > 32 {
		return false
	}
	for i := 0; i < len(region); i++ {
		c := region[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (s *server) handleTermsOrAge(w http.ResponseWriter, r *http.Request, id identity) {
	if s.users != nil && id.Session != "" {
		if a := s.users.byToken(id.Session); a != nil {
			s.fill(r.Context(), a)
			verified := s.walletOwner(r, id.NSAID)
			inv := s.rewards.lookup(r.Context(), a.Key, verified)
			writeJSON(w, http.StatusOK, s.userResponse(a, "", "", id, inv, verified))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"TermsOfServiceAccepted": true})
}

func (s *server) handlePlayCount(w http.ResponseWriter, r *http.Request) {
	counts := map[string]int{}
	if raw := strings.TrimSpace(r.URL.Query().Get("matchIds")); raw != "" {
		for _, id := range strings.Split(raw, ",") {
			if id = strings.TrimSpace(id); id != "" {
				counts[id] = 0
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"PlayCounts": counts})
}
