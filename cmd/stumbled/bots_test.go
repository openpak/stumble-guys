package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestBotDefinitionsUseTheServedCosmetics(t *testing.T) {
	s := &server{shared: []byte(`{"Skins_v4":[{"SkinID":"SKIN1"},{"SkinID":"SKIN2"}],"Footsteps_v2":[{"ID":"footsteps_smoke"}],"Animations_v2":[{"ID":"animation1"}],"Emotes_v2":[{"ID":"emote_a","InternalID":11},{"ID":"emote_b","InternalID":22}]}`)}
	bots := s.botDefinitions()
	if len(bots) < 32 || len(bots) != 64 || bots[1]["SkinId"] != "SKIN2" || bots[0]["FootstepsId"] != "footsteps_smoke" {
		t.Fatalf("bots = %v", bots[:2])
	}
	emotes, ok := bots[0]["SocialEmoteIds"].([]int)
	if !ok || len(emotes) != 2 || emotes[0] != 11 || emotes[1] != 22 {
		t.Fatalf("SocialEmoteIds must be []int InternalIDs, got %#v", bots[0]["SocialEmoteIds"])
	}
	if got := (&server{shared: []byte(`{}`)}).botDefinitions(); len(got) != 0 {
		t.Fatalf("no cosmetics should give no bots, got %d", len(got))
	}
}

func TestSharedConfigSchemaMatchesClient(t *testing.T) {
	raw, err := os.ReadFile("shared.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Skins          []struct{ SkinID, MinVersion, MaxVersion string } `json:"Skins_v4"`
		Footsteps      []struct{ ID, MinVersion, MaxVersion string }     `json:"Footsteps_v2"`
		Animations     []struct{ ID, MinVersion, MaxVersion string }     `json:"Animations_v2"`
		Emotes         []struct{ ID string; InternalID int }             `json:"Emotes_v2"`
		LevelsSettings struct {
			BotVisuals []struct {
				Skins             struct{ CosmeticIds []string; PercentageOfBotsUsingThem float64 }
				Footsteps         struct{ CosmeticIds []string; PercentageOfBotsUsingThem float64 }
				SocialEmotes      struct{ CosmeticIds []string; PercentageOfBotsUsingThem float64 }
				VictoryAnimations struct{ CosmeticIds []string; PercentageOfBotsUsingThem float64 }
			}
		} `json:"LevelsSettings"`
		RoundLevels []struct {
			LevelID         string
			MatchmakingPool int
			MinVersion      string
			MaxVersion      string
			Platforms       []string
			AllowedRounds   []struct {
				RoundNumber int
				Chance      float64
			}
		} `json:"RoundLevels_v2"`
		PhotonSettings struct {
			QuantumRuntimeConfig struct {
				LevelPickFrame  int
				LevelIntroFrame int
				StartTimerFrame int
				GameStartFrame  int
			}
		} `json:"PhotonSettings"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("shared.json does not match client C# config schema: %v", err)
	}
	if len(cfg.Skins) == 0 || len(cfg.Footsteps) == 0 || len(cfg.Animations) == 0 || len(cfg.Emotes) == 0 {
		t.Fatalf("missing cosmetics: skins=%d footsteps=%d anims=%d emotes=%d", len(cfg.Skins), len(cfg.Footsteps), len(cfg.Animations), len(cfg.Emotes))
	}
	if len(cfg.LevelsSettings.BotVisuals) == 0 || len(cfg.LevelsSettings.BotVisuals[0].Skins.CosmeticIds) == 0 {
		t.Fatalf("LevelsSettings.BotVisuals missing or malformed: %+v", cfg.LevelsSettings.BotVisuals)
	}
	if len(cfg.RoundLevels) == 0 || len(cfg.RoundLevels[0].AllowedRounds) == 0 || cfg.RoundLevels[0].MinVersion == "" {
		t.Fatalf("RoundLevels_v2 missing or malformed: %+v", cfg.RoundLevels)
	}
	qrc := cfg.PhotonSettings.QuantumRuntimeConfig
	if !(0 < qrc.LevelPickFrame && qrc.LevelPickFrame < qrc.LevelIntroFrame && qrc.LevelIntroFrame < qrc.StartTimerFrame && qrc.StartTimerFrame < qrc.GameStartFrame) {
		t.Fatalf("QuantumRuntimeConfig frames must be strictly increasing > 0 (GameplaySystem.Update uses exact == checks starting at tick 1): %+v", qrc)
	}
}
