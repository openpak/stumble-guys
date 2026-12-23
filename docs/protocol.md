# Protocol

What the Switch client (update v393216, client 0.81.0.21) expects, read from the client.

## Hosts

`https://api.stumbleguys.com`, `https://matchmaking.stumbleguys.com` and
`https://localization.stumbleguys.com`, from the client's live environment settings. JSON bodies;
the client may gzip a request body.

## Authentication

- Every backend request carries the console's NSA id token in `x-authorization`.
- After login, an `authorization` header carries a JSON object that includes the session `Token`
  the login returned (plus device and timestamp fields).

## Sign-in

`POST /user/login` with `{Id, DeviceId, Version, FacebookId, AppleId, GoogleId, Timestamp,
AdvertisingId, StumbleId, ScopelyId, NativeId, Hash}`. The answer is
`{User, TermsOfServiceAccepted, PhotonJwt, ScopelyId, FeatureFlags, EquippedCosmetics,
HelpshiftUserIdentity}`; `User` holds the profile (Id, Username, Country, Region, Token,
balances, cosmetics, inventory, battle pass...).

`GET /user/config` returns the game config (levels, round levels, matchmaking pools, cosmetics,
shop, Photon settings including the AppId mapping and regions).

Login, checkout and economy refresh always include `default_free_spins` and
`default_free_ad_spins` in `User.Balances`. The Switch shop reads both during
startup. Both amounts and regeneration rates stay at zero. Only a verified
wallet with a fresh linked Rewards balance adds `dust` (Stumble Tokens).

## Cosmetics and Rewards

- `User.Skins`, `User.Footsteps`, `User.Animations`, and `User.Emotes` are plain `List<string>`
  arrays of cosmetic IDs (verified in `Rewards.UserInventoryCache.CopyUserCosmetics`, RVA
  `0x4EF4030`). Starter defaults (`SKIN1`, `footsteps_smoke`, `animation1`, `emote_happy`,
  `emote_cry`, `emote_hi`, `emote_gg`, `emote_haha`) are merged with owned Rewards entitlements
  from `GET /internal/v1/adapter/inventory?namespace=switch&subject=<baas>&game=stumble-guys`
  (60 s cache with `ETag` revalidation, immediate invalidation on `entitlement_changed`, 24 h
  stale fallback on Rewards outage).
- `POST /user-equipped-cosmetics/update` receives `UserEquippedCosmeticsDto` (`Skin`, `Color`,
  `Animation`, `Footsteps`, `Emote1`–`Emote4`, `ActionEmote1`–`ActionEmote4`), validates each
  Rewards-managed slot against owned + starter base cosmetics, writes changed slots through to
  Rewards `PUT /internal/v1/adapter/equipped`, and replies with
  `UserEquippedCosmeticsUpdateResponse` (`{"EquippedCosmetics": {...}, "PhotonJwt": "..."}`,
  verified in `CosmeticsService.DeserializeResponse` / `UpdateUserState`, RVA `0x5032460` /
  `0x5032510`). Revoked or unowned slots are automatically reset to starter defaults.

## Matchmaking

1. `api`: `GET /matchmaking/filter/?optInCrossPlatform={0}&isClosedBeta={1}&deviceId={2}`
   (`MatchmakingFilterService.RequestMatchmakingFilter`, RVA `0x4F0B0A0`, callback `0x4F0B370`)
   returns `MatchmakingFilterResponse` (`{"MatchmakingFilter": "<pool>"}`).
2. `api`: `POST /matchmaking/create/signature/latest` (or `/matchmaking/tournamentX/signature`)
   with `{Region, GameMode, Variant, IncludedLocally, InclusionList, ExclusionList,
   StumblePartyParameters}` returns `{Parameters, Signature}`; `Parameters` is the matchmaking
   request (`RequestId`, `UserId`, `UserName`, `UserSkin`, `UserMMR`, `Region`, `GameMode`,
   `Variant`, `MaxPlayers`, `ClientAppVersion`, ...).
3. `api`: `POST /matchmaking/create-lobby`
   (`MatchmakingNetworkController.RequestPhotonTicketForLobby`, RVA `0x4F09E50`, callback
   `0x4F0A030`; called by `CustomPartyRoomFinder` at `0x4F2D2C0` and `CreateUGCRoom` at
   `0x4F2BEB0`) receives `LobbyCreationRequest` (`{LobbyType, VariantId}`) and returns
   `LobbyCreationResponse` (`{"Ticket": "<jwt>"}`) for Custom Party, Normal Party, and UGC rooms.
4. `matchmaking`: `POST /request` with that object. `GET /request/{RequestId}` is polled,
   `PUT /invitation/{RequestId}/join` (`CheckInviteStatus`, RVA `0x4F09C50`) checks invite status,
   and `POST /request/{RequestId}/cancel` cancels. A result is `{Status, Room, Users, Ticket,
   ClientAppVersion, Region}`; Status is 0 Error, 1 InProgress, 2 Matched, 3 NotFound,
   4 Expired. On Matched the client joins the named Photon room.

## Round Finish and Progression

All backend responses are intercepted by `Backend.HandleResponse` (RVA `0x4FB9A60`): any 200
response whose JSON starts with `{"User":` is deserialized as `BackendUserResponse` and applied
through `Backend.UpdateBackendUser` (RVA `0x4FB9E00`).

- `POST /round/finish/v4` (`GameEndRewardsNetworkController.RoundFinishV4`, RVA `0x51A9AD0`),
  `POST /round/eventfinish/v4` (`0x51A9C10`), and `POST /round/tournament/finish/v4` (`0x51A9D50`)
  send `RoundFinishV4Request` (`{SignedPayload, ClientViewPayload, ClientViewPlacements, LevelIds,
  FriendsCount, MissionsProgression}`). `ClientViewPayload` (`GamePayload`, populated by
  `ClientPayloadService.SetClientViewPayload`, RVA `0x51A54B0` and `TryUpdateLastRoundWinners`,
  RVA `0x51A5B80`) carries `GameType`, `GameId`, `ExpectedRounds`, `CurrentRound`,
  `UsersLastRound` (`userId -> round`), and `RoundPayloads` (`round -> {LevelId, Placements,
  EliminatedPlayers}`).
- `POST /round/customroundfinish/{extraParams}` (`FinishCustomPartyRound`, RVA `0x51A9E90`),
  `POST /round/finish/v3/{extraParams}` (`Backend.FinishRound`, RVA `0x4FBC870`), and legacy
  tournament finish (`/round/tournament/finish/v3` `0x52CB020`, `/v1` `0x4FBC9B0`) send
  `RoundFinishV3Request` (`{Round, CollectedCurrencies, GameId, GameType, PartyType, ...}`).
- The server derives rounds won (`0..3`), deduplicates per `(userId, GameId)`, looks up the
  matching `RoundRewards` entry in the served `SharedData` (falling back to standard defaults),
  persists `Crowns`, `SkillRating` (trophies), and `Experience` (skipping progression on Custom
  Party), and returns `BackendUserResponse` with `User.Rewards` populated using client
  `RewardType` values (`5` PassTokens, `6` XP, `7` Trophies, `8` Crowns).
- `POST /round/check` (`Backend.CheckPlayers`, RVA `0x4FBCAD0`) replies `{"Valid": true}`.

## Highscore Leaderboards

- `GET /highscore/crowns/list?start={0}&count={1}&country={2}&console={3}`
  (`Backend.ListCrowns`, RVA `0x4FBB4A0`) and
  `GET /highscore/rank/list?start={0}&count={1}&country={2}&console={3}`
  (`Backend.ListRanks`, RVA `0x4FBB270`).
- `RankingViewController.ProcessRanksResponse` (RVA `0x4DE7D90`) deserializes `RankResult` as
  `{"scores": [{"User": {...}}, ...]}`. `<GetTrophyRanks>b__20_1` (RVA `0x4DE9060`) reads
  `User.SkillRating` (`+0x98`) and `<GetCrownRanks>b__21_1` (RVA `0x4DE9070`) reads
  `User.Crowns` (`+0x9C`).

## User Settings and Metadata Endpoints

- `GET /usersettings` (`UserSettingsNetworkController.GetUserNotificationSettings`, RVA `0x4E04230`)
  and `POST /usersettings` (`UpdateUserNotificationSettings`, RVA `0x4E049A0`) read and persist
  `UserSettingsResponse` (`{FriendIsOnlinePush, InvitedToPartyPush, PartyInviteToastNotification,
  PartyInviteInGameToastNotification, PhotonServerRegion}`).
- `PUT /usersettings/photonregion` (`PhotonRegionDataStorer.SavePhotonRegionOnBackend`, RVA
  `0x51D9790`, callback `0x51D9C50`) receives `{"PhotonRegion": "<code>"}` and persists the
  player's Photon region (also echoed in `User.Region` and `User.Settings.PhotonServerRegion`).
- `POST /user/terms-of-service` (`0x4DB4790`, `0x4D91CF0`) and `POST /user/age` (`0x4D91AB0`)
  return `BackendUserResponse` when authenticated.
- Collection/wrapper routes whose client deserializers require non-empty-object JSON shapes:
  - `GET /user/news`, `GET /news/getall` (`NewsManager.<TryGetNews>b__19_1`, RVA `0x4DC5B70`) -> `[]` (`List<NewsItem>`).
  - `GET/POST /discoverability/interactions` (`0x4F92800`, `0x4F92A50`) -> `[]`.
  - `GET /social/interactions` (`FriendsListNetworkController.GetAllSocialInteractions`, RVA `0x53E2400`) -> `{"Friends":[], "FriendRequests":[], "PartyInvites":[], "RecommendedFriends":[]}`.
  - `GET /playcount?matchIds=...` (`0x4EFBB00`) -> `{"PlayCounts": {...}}`.
  - `GET /missions` (`0x51EF9C0`) -> `{"MissionsProgressionsUpdated":[], "MissionsAutoClaimedData":[], "SegmentedMissions":[], "MilestonesAutoClaimedData":[]}`.

## Rounds (Photon Quantum)

Quantum protocol messages travel as Photon RaiseEvent payloads: event 100 (reliable) and 101
(unreliable) from the client; the client accepts events 100–102. A payload is a little-endian,
LSB-first bit stream of `[message id: 8 bits][message fields]...`. Message ids:

| Id | Message | Fields |
| --- | --- | --- |
| 1 | Join | string Id, string ProtocolVersion, int PlayerSlots, int InitialTick, int PlayerCount, (newer protocol) bool Rejoin |
| 2 | Joined | bool Confirmed, int Status, int[] PlayerSlots |
| 3 | SessionConfig | bool Requested, DeterministicSessionConfig |
| 4 | RuntimeConfig | bool Requested, byte[] Config |
| 5 | SimulationStart | bool, double, byte[], DeterministicSessionConfig |
| 6 | SimulationStop | int |
| 7 | ClockCorrect | double ServerSeconds, double ServerTimeScale |
| 8 | TickChecksum | int Tick, ulong Checksum |
| 9 | TickChecksumError | (error record) |
| 10 | RttUpdate | int |
| 11 | SetPlayerData | int Index, byte[] Data |
| 12 | Disconnect | string Reason |
| 13 | FrameSnapshot | int Tick, int TotalSize, bool Last, byte[] Data |
| 14 | Command | int Index, byte[] Data |
| 15 | TickChecksumErrorFrameDump | int Frame, int Block, int BlockCount, int ActorId, byte[] Data |
| 16 | InputMissing | int PlayerCount, TickMissing[] {int Tick, ulong Mask} |
| 17 | FrameSnapshotRequest | int ReferenceTick |
| 21 | StartRequest | — |

Primitives: bool = 1 bit; int/uint = 32 bits; long/ulong = 64 bits (low word first); double = 8
raw bytes; string = 1 bit "is null", then u16 byte length and UTF-8 bytes; byte[] and int[] = 1
bit "present", u16 count, elements.

## From the previous README

Stumble Guys on Nintendo Switch (`0100A9E01AE9A000`) plays online through these services:

| What | Where | Served by |
| --- | --- | --- |
| Sign-in, profile, inventory, game config, rewards, friends, party | `api.stumbleguys.com` (REST, JSON) | this repo (`stumbled`) |
| Matchmaking (room assignment) | `matchmaking.stumbleguys.com` | this repo (`stumbled`) |
| Localization | `localization.stumbleguys.com` | this repo (`stumbled`) |
| Rounds | Photon Quantum 2 on Photon Realtime | [`photon`](https://github.com/openpak/photon) |

## Design and sources

Rounds are deterministic lockstep: every console simulates the round and the Photon server only
relays inputs and keeps the clock. Sign-in, the game config and matchmaking are stubbed from the
contract above; inventory comes from linked Rewards ownership and there are no real-money paths.

Only the owner's own game client was examined (clean room); no server code of the developer,
Scopely or Exit Games was seen. The hosts and client version come from the live environment
settings asset in the Switch RomFS; header names, login fields, routes, matchmaking types and
status values from the Switch executable and its IL2CPP metadata; Quantum event codes, message
ids, field order and bit stream layout from the client's send/receive and Serialize code.

## Rewards balance at login

The server asks nx-baas to verify the complete NSA ID token and checks its
owner against the login subject. With a matching owner and linked Rewards
account it revalidates the inventory even inside the usual 60-second cache
window. User.Balances includes one entry named `dust` (Stumble Tokens) with the current
point amount, limited to a nonnegative signed 32-bit integer. A stale
inventory can still supply skins but cannot supply a balance.

Website checkout remains available alongside the optional in-game catalogue. The Switch receipt and pending
purchase routes do not spend points or grant rewards.

## Optional cosmetic catalogue

The Switch client refreshes its economy at `/user/refresheconomy` when
entering the Shop. This returns the linked inventory and token balance after
checking the game session and NSA token. Gems remain separate. The optional
catalogue adds cosmetic offers to `/user/config` with private cache headers.
Switch reads ShopDef.Offers_v2 with the text category OFFERS. Leave OneStopShop and category lists unchanged.
The confirmation dialog looks up the dust entry in Currencies.General for its Token icon. The entry carries no starting credit.
An offer ID covers its owner, slot, item and quoted price. The
`POST /economy/purchaseV2` handler checks the current catalogue and sends
the same ID and price to Rewards on retry. Owned cosmetics incur no debit.
Receipt validation, premium currency and randomized items are outside this
flow.

The Switch checkout pilot confirmed that the Firefighter offer and dialog
show the same Token price and that checkout updates the linked inventory.
The client also needs a typed entry in `User.Rewards` to present the item.
Only a successful purchase response includes that entry. A normal economy
refresh returns the inventory without starting another reward presentation.
Switch 0.82 needs a second unowned offer to return to when OK closes the
reward screen. The live catalogue is hidden with fewer than two distinct
eligible items. Checkout rechecks the remaining offers before redeeming.
If another purchase leaves only one, the server refuses a stale quote
with HTTP 409 and no debit. An owned retry still returns the receipt
presentation. Buy the last item on the website.
