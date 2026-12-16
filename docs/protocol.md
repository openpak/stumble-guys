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

1. `api`: `/matchmaking/create/signature/latest` with `{Region, GameMode, Variant,
   IncludedLocally, InclusionList, ExclusionList, StumblePartyParameters}` returns
   `{Parameters, Signature}`; `Parameters` is the matchmaking request (RequestId, UserId,
   Region, GameMode, Variant, MaxPlayers, ...).
2. `matchmaking`: `POST /request` with that object. `GET /request/{RequestId}` is polled and
   `POST /request/{RequestId}/cancel` cancels. A result is `{Status, Room, Users, Ticket,
   ClientAppVersion, Region}`; Status is 0 Error, 1 InProgress, 2 Matched, 3 NotFound,
   4 Expired. On Matched the client joins the named Photon room.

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
