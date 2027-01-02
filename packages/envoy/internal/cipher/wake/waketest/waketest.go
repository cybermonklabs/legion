// Package waketest starts a hub for tests of the broker's wakes (internal/cipher/wake).
package waketest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Token is the password of the hub's user service, which Hub.TokenFile holds.
const Token = "example-platform-token"

// Hub is a NATS server whose user service may do what the broker's wake login may
// (natsgrant.BrokerWake) and nothing else. Client is connected as an administrator.
type Hub struct {
	URL, TokenFile string
	Client         *bus.Client
}

// StartHub starts a hub whose notification stream stores no wake until StoreLane, so that each wake
// published before it fails.
func StartHub(t *testing.T) *Hub {
	t.Helper()
	grant := natsgrant.BrokerWake()
	permissions := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}.Config()
	server, _ := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: "admin", password: "admin" }
    { user: "service", password: %q, permissions: %s }
  ]
}
`, Token, permissions), []string{"-js"}, false)
	admin := strings.Replace(server.URL(), "://", "://admin:admin@", 1)
	bustest.ProvisionURL(t, admin, 1)
	bustest.ProvisionStream(t, []string{admin}, testnatsstream.Settings{Replicas: 1})
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Hub{URL: server.URL(), TokenFile: file, Client: bustest.Client(t, admin)}
}

// StoreLane makes the hub's notification stream store the broker's wake lane.
func (h *Hub) StoreLane(t *testing.T) {
	t.Helper()
	info, err := h.Client.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	bustest.SetStreamSubjects(t, h.Client.JS(), append(info.Config.Subjects, native.BrokerWakePrefix+">"))
}
