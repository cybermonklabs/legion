package accountgatetest

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	// Own is an account of a KindsHub in which no kind of client stands at first, and Global the one that
	// each leaves.
	Own    = "EXAMPLE_OWN"
	Global = natslayout.SourceGlobal
	// Program is the first word of the name of a copy's connection.
	Program = "example-login"

	// clientName is what each client calls itself, whatever the login service admits it as.
	clientName = "topology/example.project-7.machine-9"
)

// KindsHub is a Hub whose clients sign in through a login service, of which the test starts each copy.
type KindsHub struct {
	*Hub
	// Tag is a server_tags entry of File, "" for none.
	Tag   string
	keys  testnats.CalloutKeys
	seeds string
	users map[string]user
}

type user struct{ seed, public string }

// StartKinds is a hub whose servers all run File(), and to which nobody is connected.
func StartKinds(t testing.TB) *KindsHub {
	t.Helper()
	h := &KindsHub{Hub: &Hub{t: t}, keys: testnats.NewCalloutKeys(t), seeds: t.TempDir(), users: map[string]user{}}
	require.NoError(t, h.keys.WriteSeeds(h.seeds))
	h.run(h.File())
	return h
}

// File is an auth.conf in the form of the hub component's, with a login service and with one user more for
// each of names.
func (h *KindsHub) File(names ...string) string {
	h.t.Helper()
	return h.file(fmt.Sprintf("accounts {\n  %s {}\n}\n", Own), names)
}

// Flat is File() without accounts.
func (h *KindsHub) Flat() string {
	h.t.Helper()
	return h.file("", nil)
}

func (h *KindsHub) file(accounts string, names []string) string {
	h.t.Helper()
	keys := []string{fmt.Sprintf("%q", h.keys.ServicePublic)}
	users := fmt.Sprintf("    # example-auth\n    {\"nkey\": %q, \"permissions\": {\"publish\": {\"allow\": [\"$SYS._INBOX.>\"]}, \"subscribe\": {\"allow\": [\"$SYS.REQ.USER.AUTH\"]}}}\n", h.keys.ServicePublic)
	for _, name := range names {
		if _, made := h.users[name]; !made {
			seed, public := testnats.User(h.t)
			h.users[name] = user{seed, public}
		}
		public := h.users[name].public
		keys = append(keys, fmt.Sprintf("%q", public))
		users += fmt.Sprintf("    # %s\n    {\"nkey\": %q}\n", name, public)
	}
	tags := ""
	if h.Tag != "" {
		tags = fmt.Sprintf("server_tags: [%q]\n", h.Tag)
	}
	return h.named(tags + fmt.Sprintf("authorization {\n  users: [\n%s  ]\n  auth_callout {\n    issuer: %q\n    account: %q\n    auth_users: [%s]\n    xkey: %q\n  }\n}\n%s",
		users, h.keys.IssuerPublic, Global, strings.Join(keys, ", "), h.keys.XKeyPublic, accounts))
}

// Login starts a copy of a login program at one server, which shows kinds as its setting and whether it
// offers native. What ends it returns once the server has seen its end.
func (h *KindsHub) Login(server int, program, kinds string, native bool) (end func()) {
	h.t.Helper()
	setting, err := natslayout.ParseKinds(kinds)
	require.NoError(h.t, err)
	return h.LoginNamed(server, strings.Join([]string{program, natslayout.KindsWord(setting), natslayout.NativeWord(native)}, " "))
}

// LoginNamed is Login of a copy whose connection's name begins with name.
//
// A copy places a client in the account that the client asks for: the tests are of what the hub's servers
// say, and which of two copies answers a sign-in is chance.
func (h *KindsHub) LoginNamed(server int, name string) (end func()) {
	h.t.Helper()
	protected, err := calloutinventory.Of(nil, nil)
	require.NoError(h.t, err)
	service, err := natscallout.StartDeciding(testwait.Context(h.t), natscallout.Settings{
		URLs: []string{h.members[server].server.ClientURL()}, Protected: protected, Name: name,
		SeedFile: filepath.Join(h.seeds, "service.seed"), IssuerSeedFile: filepath.Join(h.seeds, "issuer.seed"), XKeySeedFile: filepath.Join(h.seeds, "xkey.seed"),
	}, natscallout.Deps{Log: slog.New(slog.DiscardHandler), Metrics: natscallout.NewMetrics(metrics.New())},
		func(_ context.Context, _ natscallout.Deps, _ []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
			return natscallout.Decision{
				Name: request.User + "/project-7.machine-9", Account: request.Password, Expires: time.Now().Add(15 * time.Minute),
				Grant: natsgrant.Permissions{Publish: []string{"example.project-7"}, Subscribe: []string{"example.machine-9"}},
			}, nil
		})
	require.NoError(h.t, err)
	require.NoError(h.t, service.Ready(testwait.Context(h.t)))
	end = sync.OnceFunc(service.Close)
	h.t.Cleanup(end)
	return end
}

// Client signs a client of kind in at one server, through a copy that runs, into account. What ends it
// returns once the server has seen its end.
func (h *KindsHub) Client(server int, kind, account string) (end func()) {
	h.t.Helper()
	return h.connect(server, nats.UserInfo(kind, account))
}

// User signs one of the users of File in at one server.
func (h *KindsHub) User(server int, name string) (end func()) {
	h.t.Helper()
	return h.connect(server, testnats.SeedOption(h.t, h.users[name].seed))
}

func (h *KindsHub) connect(server int, as nats.Option) (end func()) {
	h.t.Helper()
	at := h.members[server].server
	client, err := nats.Connect(at.ClientURL(), as, nats.Name(clientName), nats.NoReconnect())
	require.NoError(h.t, err)
	h.t.Cleanup(client.Close)
	id, err := client.GetClientID()
	require.NoError(h.t, err)
	return func() {
		h.t.Helper()
		client.Close()
		testwait.Eventually(h.t, "the end of a client at "+Members[server], func() bool { return at.GetClient(id) == nil })
	}
}
