package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestActorBootUsesOnlyItsProjectTLSStream(t *testing.T) {
	cfg := config.Config{TLSCertFile: "cert", TLSKeyFile: "key", Runtime: config.Runtime{Name: "actors", Actors: &config.Actors{
		APIAddress: "https://substrate.example.test", Atespace: "legion-example", IssueTemplate: "issue", ControllerTemplate: "controller",
		StartTokenNamespace: "actor-start-token", QuietMinutes: 10, Egress: config.ActorEgress{
			DaemonStream: "daemon.example.test:13370", EnvoyWSS: "bus.example.test", EnvoyListener: "listener.example.test",
			Dispatch: "dispatch.example.test", SessionFrontDoor: "sessions.example.test", ModelGateway: "model.example.test",
			SpendRelay: "spend.example.test", CipherAPI: "cipher.example.test", CipherAirlock: "airlock.example.test",
			GitHub: "github.com", CipherBootstrap: "bootstrap.example.test", CipherAudience: "actor-bootstrap",
		},
	}}}
	got, err := actorStreamAddress(cfg, "example")
	if want := "wss://daemon.example.test:13370/stream"; err != nil || got != want {
		t.Fatalf("actor worker stream = %q, %v; want %q", got, err, want)
	}
	if _, err := actorStreamAddress(cfg, "other"); err == nil {
		t.Fatal("actor boot accepted another project's atespace")
	}
	cfg.TLSKeyFile = ""
	if _, err := actorStreamAddress(cfg, "example"); err == nil {
		t.Fatal("actor boot accepted an incomplete TLS identity")
	}
}
