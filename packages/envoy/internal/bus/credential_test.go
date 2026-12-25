package bus_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func seedFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats.seed")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	return path
}

func unsetNkeyEnvironment(t *testing.T) {
	t.Helper()
	fixtureenv.Unset(t, "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED")
}

func publishOnce(t *testing.T, client *bus.Client, name string) {
	t.Helper()
	err := client.Publish(contracts.Envelope{
		EventID:        "evt-" + name,
		Source:         "github",
		SourceEventID:  "source-" + name,
		Topic:          "notifications.github.acme.widgets.push.branch.main",
		DedupeKey:      name,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: name,
		TraceID:        "trace-" + name,
	})
	if err != nil {
		t.Fatalf("publish %s: %v", name, err)
	}
}

func TestAClientWithNoSeedConnectsToAServerWithoutAuthorization(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithEnvironment(lookupOf(nil)))...)
	if err != nil {
		t.Fatalf("connect without a seed: %v", err)
	}
	t.Cleanup(client.Close)
	publishOnce(t, client, "no-seed-open-server")
}

func TestAClientWithItsSeedConnectsToAServerThatRequiresIt(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, public)

	t.Run("NATS_NKEY_SEED_FILE, which wins over NATS_NKEY_SEED", func(t *testing.T) {
		environment := lookupOf(map[string]string{
			"NATS_NKEY_SEED_FILE": seedFile(t, "  "+seed+"\n"),
			"NATS_NKEY_SEED":      "not a seed",
		})
		client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithEnvironment(environment))...)
		if err != nil {
			t.Fatalf("connect with the seed file: %v", err)
		}
		t.Cleanup(client.Close)
		publishOnce(t, client, "seed-file")

		client.Conn.Close()
		publishOnce(t, client, "seed-file-after-redial")
	})

	t.Run("NATS_NKEY_SEED", func(t *testing.T) {
		client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
		if err != nil {
			t.Fatalf("connect with the seed variable: %v", err)
		}
		t.Cleanup(client.Close)
		publishOnce(t, client, "seed-variable")
	})
}

func TestAClientWithNoSeedIsRefusedByAServerThatRequiresOne(t *testing.T) {
	t.Parallel()
	_, public := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, public)
	clock := clocktest.New(time.Now())
	err := connectOnClock(t, clock, "the connect with no seed", func() error {
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(lookupOf(nil)), bus.WithDialClock(clock))
		if err == nil {
			client.Close()
		}
		return err
	})
	if err == nil {
		t.Fatal("a client with no seed connected to a server that requires an nkey user")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "authorization violation") {
		t.Fatalf("refusal = %v, want the server's authorization violation", err)
	}
}

type fixedToken string

func (f fixedToken) Read() (string, error) { return string(f), nil }

// A client made WithServiceToken presents the CONNECT user it names and, as the password, the
// token its reader answers, to a server that admits only that user with that password, and reads
// none of the four credential variables, though its environment names a seed that is no seed
// beside a service token file that is not there.
func TestAServiceTokenPresentsItsUserAndItsReadersToken(t *testing.T) {
	t.Parallel()
	const token = "the-platform-token"
	_, uri := testnats.StartConfig(t, "authorization {\n  users = [{user: \""+natscred.CatchupStoreUser+"\", password: \""+token+"\"}]\n}\n", nil, false)
	environment := &recordedEnvironment{values: map[string]string{bus.NkeySeedEnvVar: "not a seed", bus.ServiceTokenFileEnvVar: filepath.Join(t.TempDir(), "missing")}}
	conn, err := bus.Dial("service-token", []string{uri}, environment.lookup, bus.WithServiceToken(natscred.CatchupStoreUser, fixedToken(token)))
	if err != nil {
		t.Fatalf("Dial as %s with the reader's token: %v", natscred.CatchupStoreUser, err)
	}
	t.Cleanup(conn.Close)
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the connection the server admitted: %v", err)
	}
	asked := environment.names()
	for _, name := range []string{"NATS_NKEY_SEED_FILE", bus.NkeySeedEnvVar, bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar} {
		if slices.Contains(asked, name) {
			t.Errorf("Dial with a service token read %s (it read %v)", name, asked)
		}
	}
}

type recordedEnvironment struct {
	values map[string]string
	mu     sync.Mutex
	asked  []string
}

func (e *recordedEnvironment) lookup(name string) (string, bool) {
	e.mu.Lock()
	e.asked = append(e.asked, name)
	e.mu.Unlock()
	value, set := e.values[name]
	return value, set
}

func (e *recordedEnvironment) names() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.asked)
}

type keptConnections chan *nats.Conn

func (k keptConnections) Keep(_ context.Context, nc *nats.Conn) { k <- nc }

// A connection Dial is given its credential for (WithCredential) presents that credential to a
// server that admits only its nkey user, and reads none of the four credential variables: its
// environment names a seed that is no seed beside a service token file that is not there, which
// the control, the same Dial without the option, refuses before any dial, naming both. The keeper
// runs beside the connection Dial returns. The environment's other settings still apply: the
// proxy setting is read, and a server that is not this machine's is still refused.
func TestAGivenCredentialIsPresentedAndNoCredentialVariableIsRead(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, uri := testnats.StartNkeyAuthorizedServer(t, public)
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("read the user's seed: %v", err)
	}
	given := nats.Nkey(public, user.Sign)
	unusable := map[string]string{bus.NkeySeedEnvVar: "not a seed", bus.ServiceTokenFileEnvVar: filepath.Join(t.TempDir(), "missing")}

	_, err = bus.Dial("given-credential-control", []string{uri}, lookupOf(unusable))
	if err == nil || !strings.Contains(err.Error(), bus.ServiceTokenFileEnvVar) || !strings.Contains(err.Error(), bus.NkeySeedEnvVar) {
		t.Fatalf("Dial with the environment's credential = %v, want the refusal naming %s and %s", err, bus.ServiceTokenFileEnvVar, bus.NkeySeedEnvVar)
	}

	environment := &recordedEnvironment{values: unusable}
	kept := make(keptConnections, 1)
	conn, err := bus.Dial("given-credential", []string{uri}, environment.lookup, bus.WithCredential(given, kept))
	if err != nil {
		t.Fatalf("Dial with a given credential: %v", err)
	}
	t.Cleanup(conn.Close)
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the connection the server admitted: %v", err)
	}
	if beside := testwait.Receive(t, "the keeper's run beside the connection", kept); beside != conn {
		t.Fatal("the keeper ran beside another connection than the one Dial returned")
	}
	asked := environment.names()
	for _, name := range []string{"NATS_NKEY_SEED_FILE", bus.NkeySeedEnvVar, bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar} {
		if slices.Contains(asked, name) {
			t.Errorf("Dial with a given credential read %s (it read %v)", name, asked)
		}
	}
	if !slices.Contains(asked, bus.SOCKS5ProxyEnvVar) {
		t.Errorf("Dial with a given credential never read %s (it read %v)", bus.SOCKS5ProxyEnvVar, asked)
	}

	remote := &recordedEnvironment{values: unusable}
	if _, err := bus.Dial("given-credential-remote", []string{"nats://192.0.2.1:4222"}, remote.lookup, bus.WithCredential(given, nil)); !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("Dial of another machine's server with a given credential = %v, want %v", err, bus.ErrRemoteNATS)
	}
}

func TestConnectsAsStaticUserReadsTheSeedAndTheServiceVariables(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		set  []string
		want bool
	}{
		"a seed":                 {[]string{bus.NkeySeedEnvVar}, true},
		"a seed file":            {[]string{"NATS_NKEY_SEED_FILE"}, true},
		"a service token file":   {[]string{bus.ServiceTokenFileEnvVar}, false},
		"a Google audience":      {[]string{bus.ServiceGoogleAudienceEnvVar}, false},
		"a seed beside a token":  {[]string{bus.NkeySeedEnvVar, bus.ServiceTokenFileEnvVar}, false},
		"no credential variable": {nil, false},
	} {
		lookup := func(key string) (string, bool) { return "set", slices.Contains(row.set, key) }
		if got := bus.ConnectsAsStaticUser(lookup); got != row.want {
			t.Errorf("%s: ConnectsAsStaticUser = %v, want %v", name, got, row.want)
		}
	}
}
