// Command stumbled answers Stumble Guys' backend (api.stumbleguys.com), matchmaker
// (matchmaking.stumbleguys.com) and localization host for the Switch build (0100A9E01AE9A000)
// when a console is redirected to OpenPak.
//
// Gameplay is Photon Quantum on the photon server; this service is the developer's REST side:
// sign-in, the game config, profile and inventory, matchmaking tickets and room assignment.
// It listens on plain HTTP behind the TLS terminator. Routes it does not know yet are logged with
// their body and answered with an empty JSON object, so a capture shows what the client asks next.
//
// The contract was read out of the Switch executable; see docs/protocol.md.
package main

import (
	"flag"
	"io"
	"log"
	"net/http"
	"os"
)

var (
	addr       = flag.String("addr", ":23550", "plain HTTP listen address (behind the TLS terminator)")
	healthAddr = flag.String("health-addr", ":23552", "health listen address")
	dataDir    = flag.String("data", "./data", "legacy directory with users.json and collector/ to import into Postgres once (files are kept)")
	sharedFile = flag.String("shared", "", "game config (SharedData JSON) to serve instead of the built-in one")
	dbURL      = flag.String("database-url", "", "Postgres URL (env STUMBLE_DATABASE_URL)")
	jwtKey     = flag.String("jwt-key", "", "HMAC key for the Photon and matchmaking tokens (env STUMBLE_JWT_KEY)")
)

func main() {
	listeners := newHTTPGroup()
	defer listeners.stop()
	flag.Parse()
	s, err := newServer(dbFromEnv(*dbURL), *dataDir, *sharedFile, keyFromEnv(*jwtKey))
	if err != nil {
		log.Fatal(err)
	}
	s.links = newLinksFromEnv()
	s.rewards = newRewardsInventory()
	s.shopMode = os.Getenv("STUMBLE_POINTS_SHOP")
	s.shopPlayer = os.Getenv("STUMBLE_SHOP_PLAYER")
	s.shopItem = os.Getenv("STUMBLE_SHOP_ITEM")
	s.nxURL, s.nxKey = os.Getenv("NX_INTERNAL_URL"), os.Getenv("NX_INTERNAL_KEY")
	if s.rewards != nil {
		log.Printf("[stumble] rewards cosmetics enabled (%s)", s.rewards.base)
	}
	var follower *grpcProfiles
	s.profiles, follower = newProfilesFromEnv()
	if follower != nil {
		go follower.follow(listeners.ctx, s.profiles, s.rewards)
	}
	{
		h := http.NewServeMux()
		h.HandleFunc("/internal/accounts/", eraseHandler("stumble-guys", s.erase))
		h.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
		log.Printf("[stumble] health on %s", *healthAddr)
		listeners.listen(&http.Server{Addr: *healthAddr, Handler: h})
	}
	log.Printf("[stumble] serving HTTP on %s", *addr)
	listeners.listen(&http.Server{Addr: *addr, Handler: s})
	listeners.wait()
}

func dbFromEnv(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return os.Getenv("STUMBLE_DATABASE_URL")
}
