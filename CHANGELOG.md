# Changelog — stumble-guys

## v0.6.1 — 2026-12-14

- Handle termination during service restarts. Allow active requests up to six seconds to finish. Long-lived connections can close at the deadline.

## v0.5.1 — 2026-12-02

- **Fix account-core event stream head discovery (`openpak/prds#141`):** `coreprofile.go` previously seeded `SubscribeAccountEvents` via `PollEvents(SinceVersion: 1<<62)`, which the account core clamps to `MaxVersion = max(MaxVersion, sinceVersion)`, preventing any `entitlement_changed` / `profile_updated` events from ever arriving. Walk `PollEvents` from `0` to the true high-water mark once at startup and preserve `since` across reconnects.

## v0.5.0 — 2026-12-02

- **OpenPak Rewards cosmetics adapter (`openpak/prds#141`):**
  - Added thin Rewards client (`cmd/stumbled/rewards.go`) reading `GET /internal/v1/adapter/inventory` for `game=stumble-guys` by Switch BAAS identity (`REWARDS_EVENTS_URL` / `REWARDS_EVENTS_KEY`, 60 s cache with `ETag` revalidation, 24 h stale outage fallback, starter base defaults always preserved).
  - Subscribed to `entitlement_changed` (`stumble-guys`), `account_banned`, `account_deleted`, and `link_unlinked` on the existing account-core event stream (`cmd/stumbled/coreprofile.go`) for immediate cache invalidation.
  - `POST /user/login` populates `User.Skins`, `User.Footsteps`, `User.Animations`, `User.Emotes` from starter base + Rewards entitlements and applies authoritative Rewards equipped slots (auto-resetting revoked/frozen items to starter defaults).
  - `POST /user-equipped-cosmetics/update` validates every slot against owned + base cosmetics, writes changed slots through to Rewards `PUT /internal/v1/adapter/equipped` (handling 409/403 cleanly), and returns `UserEquippedCosmeticsUpdateResponse` (`{"EquippedCosmetics": ..., "PhotonJwt": ...}`) matching client `CosmeticsService.UpdateUserState`.
  - Added `tools/catalog/gen_rewards.py` and curated `tools/catalog/stumble-rewards-import.json` (8 starter base items + 30 purely cosmetic unlocks across skins, footsteps, animations, and social emotes, with real Switch icon extraction).

## v0.4.5 — 2026-12-01

- **Populate `QuantumRuntimeConfig` frame schedule in `shared.json` (`openpak/prds#12`):** `Quantum.GameplaySystem.Update` (`REDACTED_ADDR`) increments `RoundTick` starting from `1` and checks exact equality (`==`) against `LevelPickFrame`, `LevelIntroFrame`, `StartTimerFrame`, `GameStartFrame - 3/2/1*fps`, and `GameStartFrame` before firing `EventGameStart`. With all four fields set to `0`, `EventGameStart` never fired and `SimulationStarter` stayed on `"Next up..."` until timeout despite healthy 30 fps Quantum lockstep ticks. Set to `15 / 60 / 120 / 210` (0.5 s / 2 s / 4 s / 7 s at 30 fps).

## v0.4.4 — 2026-12-01

- **`GET /bots` serves 64 bot definitions instead of 24 (`openpak/prds#12`):** In Switch 0.82 `SimulationStarter::SetupBots` (`REDACTED_ADDR`), when `botDefinitions.Count < botCount` (24 < 31 for a 32-player room with 1 human), the client's own fallback branch creates an empty `List<BotDefinition>(botCount)`, calls `AddRange(list)` on itself (leaving `Count == 0`), and indexes `list[24] = ...` (`List<T>.set_Item`), throwing `ArgumentOutOfRangeException` (`ClientException`) ~226 ms after Photon `START` before `QuantumRunner::StartGame`. Serving 64 bots keeps `SetupBots` on the normal random-selection path.

## v0.4.3 — 2026-11-30

- **`/user/login` forwards OpenPak `x-authorization` claims (`openpak`, `bs:did`) into `PhotonJwt` (`openpak/prds#12`)** so `openpak-photon` can verify public Switch clients directly without requiring LAN IP bypass.

## v0.4.2 — 2026-11-30

- **Fix all three JSON schema mismatches that stalled login in `shared.json` and `GET /bots` (`openpak/prds#12`):**
  - `LevelsSettings.BotVisuals[*]`: `Skins`, `Footsteps`, `SocialEmotes`, and `VictoryAnimations` are single `BotVisualCosmeticConfig` objects (`{"CosmeticIds": [...], "PercentageOfBotsUsingThem": 100}`), not 1-element arrays (verified in `BotsCosmetics::GetSkin`/`GetFootsteps`/`GetVictoryAnimation`/`GetSocialEmote` and `Stumble.Common.dll`). Also added `MultiplayerFlowMode: 0`.
  - `RoundLevels_v2[*]`: `AllowedRounds` is `List<AllowedRoundConfig>` (`[{"RoundNumber": 1, "Chance": 100.0}, ...]`), not `[]int`, and each entry now includes `Platforms: ["Switch"]`, `MinVersion: "0.0.0"`, `MaxVersion: "999.0.0"` (`RoundLevelV2Config`).
  - `GET /bots` (`cmd/stumbled/bots.go`): `BotDefinition.SocialEmoteIds` is `List<int>` (integer `InternalID`s from `Emotes_v2`, verified in `BotsCosmetics::GetSocialEmote` and `OverrideBotsCosmeticsInterceptor::BeforeStartSimulation`), not `[]string`.
  - Applied `tools/catalog/gen_catalog.py` to `cmd/stumbled/shared.json` (796 skins, 15 footsteps, 12 animations, 31 emotes, 1 BotVisuals entry, 6 RoundLevels_v2 entries) and added `TestSharedConfigSchemaMatchesClient`.

## v0.4.1 — 2026-11-05

- GET /bots lists 24 bots whose cosmetics come from the served config (an empty list while the config has no cosmetics). Catalog generator: cosmetics carry Platforms [Switch], MinVersion 0.0.0, MaxVersion 999.0.0; an empty MinVersion stalled the client login (prds#12).

## v0.3.9 — 2026-11-05

- tools/catalog/gen_catalog.py: writes the cosmetics (skins, footsteps, animations, emotes), bot visuals and round levels of the shared config from the game's data.unity3d, so a game update is a re-run. Not applied to shared.json: the client stalls on "Logging in..." with these sections filled (prds#12), so the cause has to be found first.

## v0.3.8 — 2026-11-05

- BotVisuals is empty again (v0.3.7 reverted): with one entry the client stalled on "Logging in..." after fetching /user/config. The empty bot list is what raises "The sequence requires at least one element" before the simulation starts; a consistent cosmetics config is the next step (prds#12).

## v0.3.6 — 2026-11-05

- RoundLevels_v2 is empty again: with the two entries of v0.3.5 the client never finished logging in.

## v0.3.5 — 2026-11-05

- RoundLevels_v2 lists the two shipped race levels in each pool. With the list empty the client's round setup raised "The sequence requires at least one element" (read from the guest's heap) and dropped the player (prds#12).

## v0.4.1 — 2026-11-05

- Link at first use (prds#131): `/user/login` answers 403 `account_not_linked` ("Link your OpenPak account to play online") for a Switch credential no active OpenPak account owns, and for a login with no NSA token. With no account core configured (development) the old behaviour stands.
- Name and country come from the linked core account, cached five minutes and dropped at once on the core's `profile_updated`, `link_unlinked`, `account_deleted` and `account_banned` events. `stumble_accounts.username` and `.country` are dropped at startup (idempotent); crowns, xp and equipped cosmetics stay as game progress, covered by the erasure endpoint.

## v0.3.4 — 2026-11-05

- MatchmakingPools in the shared config lists three pools. The client picks a pool by id and falls back to the second entry when none matches; with an empty list the round setup threw and the player was dropped to the title screen (prds#12).

## v0.3.3 — 2026-11-05

- Photon app id mapping now names the Switch platform and a version range. The client sent an empty app id to Photon with the
  unbounded mapping, so the Quantum room was never recognised and the round never started (prds#12).

## v0.3.2 — 2026-11-05

- The API now matches a trailing slash: Stumble Guys calls `/matchmaking/create/signature/latest/`, which fell through to the
  empty default answer, so the client never held a ticket and posted `{}` to the matchmaker (prds#12).

## v0.3.1 — 2026-11-05

- Release-order repair (prds#120). v0.3.0 (account erasure, below) was tagged on its own commit, then v0.2.2 and v0.2.3
  were cut from main afterwards, so ghcr `:latest` stayed at 0.2.3 and the erase endpoint never reached production.
  main holds everything (erasure plus the matchmaker fixes); this tag is the first build that carries both and is
  newer than every earlier tag. No code change.

## v0.2.3 — 2026-11-04

- The newest-ticket fallback is kept under its own key: the API call that signs the ticket carried no session the
  matchmaker could match, so v0.2.2's lookups found nothing.

## v0.2.2 — 2026-11-04

- Matchmaker `POST /request` with an empty body: the signed ticket may ride in `Authorization` (claim `p`); the fallback
  chain is that, then the session's last ticket, then the newest ticket signed (the game's matchmaker session did not
  match the API session in v0.2.1's first test).

## v0.3.0 — 2026-11-04

- Account erasure (prds#120): `DELETE /internal/accounts/{account_id}/data` on the health listener (23552; `Authorization: Bearer $ACCOUNT_ERASE_KEY`, unset = 503). Looks up the account's BAAS ids in the core (`ACCOUNT_GRPC_ADDR`, `ACCOUNT_INTERNAL_KEY`, read-only ListAccountLinks; unconfigured = 500) and deletes the `stumble_accounts` rows keyed by them (profile, token, cosmetics, crowns, xp), the kept `stumble_collector` analytics bodies that contain the account's Stumble id, and the matchmaker's in-memory tickets and queued requests for it. Accounts created without an NSA token (`device:<id>` keys) cannot be tied to an OpenPak account and are not touched.

## v0.2.1 — 2026-11-04

- `POST /request` on the matchmaker: Stumble Guys on the Switch posts `{}` instead of the signed ticket. The request
  now falls back to the ticket last signed for that session (kept in memory, short-lived) and logs the request header
  names, so the real wire shape can be measured.

## v0.2.0 — 2026-11-03

**Accounts and kept analytics live in Postgres.** `users.json` and the `collector/` files are replaced by the tables
`stumble_accounts` and `stumble_collector` (small pool, 3 connections), so one database backup covers the service.

- New `STUMBLE_DATABASE_URL` (or `-database-url`). Without it the service refuses to start; nothing is kept in memory or on disk.
- `-data` now only names a legacy directory: at start `users.json` and `collector/*.json` found there are imported
  once (idempotent, `ON CONFLICT DO NOTHING`, the id sequence continues after the file's `nextId`). The files are never
  deleted or modified. The import logs added/total counts.
- Restart test and import test (`STUMBLE_TEST_DATABASE_URL`, skipped when unset).
