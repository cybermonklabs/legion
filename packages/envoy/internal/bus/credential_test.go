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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seedFile writes contents to a 0600 file and returns its path.
func seedFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats.seed")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	return path
}

// unsetNkeyEnvironment clears both seed variables for the test, whatever the shell running it set.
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

// With no seed configured, a client connects to a server that asks for no credential, as every
// client did before servers required one. The shared server asks for a password, so the test
// starts one of its own. The connect's environment names nothing (WithEnvironment), whatever the
// shell running the test set.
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

// A server that admits only its nkey users accepts the client that names the user's seed, from
// the file or the variable, and every connection the client dials later to recover is that user's
// too. Each connect reads the seed from an environment of its own (WithEnvironment). The subtests
// run one after the other: the second's Connect owns no stream and publishes into the stream the
// first's client ensured.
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

		// A closed connection is replaced on the next publish, as the same user.
		client.Conn.Close()
		publishOnce(t, client, "seed-file-after-redial")
	})

	t.Run("NATS_NKEY_SEED", func(t *testing.T) {
		// Connect, which owns no stream, publishes into the stream the first client ensured.
		client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
		if err != nil {
			t.Fatalf("connect with the seed variable: %v", err)
		}
		t.Cleanup(client.Close)
		publishOnce(t, client, "seed-variable")
	})
}

// With no seed configured, the server that requires one refuses the client, and the error says so.
// The connect makes the bus's ten tries, its wait after each refused one on the client's dial
// clock (WithDialClock), which the row moves past each wait once the connect has armed it
// (connectOnClock).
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

// A seed configured but unusable is an error before any dial, naming the variable, and the path of
// a file that was read (a file that could not be read is named by the variable and the system's
// reason alone), never a fallback to NATS_NKEY_SEED or to connecting without a credential. The URL
// is one nothing listens on, so an attempted dial would fail differently. Each row's connects read
// an environment holding the row's variables and nothing else (WithEnvironment, Dial's environment).
func TestAnUnusableSeedIsAnErrorNamingItsVariable(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing.seed")
	blank := seedFile(t, " \n")
	notASeed := seedFile(t, "SUNOTASEED")
	accountSeed := func() string {
		account, err := nkeys.CreateAccount()
		if err != nil {
			t.Fatalf("create nkey account: %v", err)
		}
		raw, err := account.Seed()
		if err != nil {
			t.Fatalf("account seed: %v", err)
		}
		return seedFile(t, string(raw))
	}()
	userSeed, _ := testnats.User(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"a missing file", map[string]string{"NATS_NKEY_SEED_FILE": missing, "NATS_NKEY_SEED": userSeed}, "NATS_NKEY_SEED_FILE names a file that could not be read: open: no such file or directory"},
		{"a blank file", map[string]string{"NATS_NKEY_SEED_FILE": blank}, "NATS_NKEY_SEED_FILE names " + blank + ", which is empty"},
		{"an empty pointer", map[string]string{"NATS_NKEY_SEED_FILE": ""}, "NATS_NKEY_SEED_FILE is set but empty"},
		{"a file holding no seed", map[string]string{"NATS_NKEY_SEED_FILE": notASeed}, "NATS_NKEY_SEED_FILE (" + notASeed + ") does not hold a valid nkey seed"},
		{"a file holding an account seed", map[string]string{"NATS_NKEY_SEED_FILE": accountSeed}, "NATS_NKEY_SEED_FILE (" + accountSeed + ") holds an nkey seed that is not a user's"},
		{"a blank variable", map[string]string{"NATS_NKEY_SEED": "  "}, "NATS_NKEY_SEED is set but empty"},
		{"a variable holding no seed", map[string]string{"NATS_NKEY_SEED": "hunter2"}, "NATS_NKEY_SEED does not hold a valid nkey seed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			environment := lookupOf(tc.env)
			client, err := bus.Connect([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(environment))
			if err == nil {
				client.Close()
				t.Fatal("connected with an unusable seed")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
			if strings.Contains(err.Error(), userSeed) || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error %q carries the seed", err)
			}
			if _, err := bus.Dial("nkey-test", []string{"nats://127.0.0.1:1"}, environment); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Dial error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A seed against a server with no users is refused, never silently dropped: the server sends no
// nonce, and nats.go refuses the nkey. This pins the deploy order (a process gets a seed only after
// its server has nkey users) and catches a change that falls back to connecting without it. The
// shared server has users, so the test starts one of its own. The connect reads the seed from an
// environment of its own (WithEnvironment) and makes the bus's ten tries, its wait after each
// refused one on the client's dial clock (WithDialClock), which the row moves past each wait once
// the connect has armed it (connectOnClock).
func TestASeedAgainstAServerWithoutUsersIsRefused(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	seed, _ := testnats.User(t)
	clock := clocktest.New(time.Now())
	err := connectOnClock(t, clock, "the connect with a seed", func() error {
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithDialClock(clock))
		if err == nil {
			client.Close()
		}
		return err
	})
	if err == nil {
		t.Fatal("a seed connected to a server with no users")
	}
	if !strings.Contains(err.Error(), "nkeys not supported by the server") {
		t.Fatalf("refusal = %v, want nats.go's nkeys-not-supported error", err)
	}
}

// recordedEnvironment is a connect's environment of values that records every name it is asked
// for, in the order it was asked.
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

// names is every name the environment was asked for, as a copy.
func (e *recordedEnvironment) names() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.asked)
}

// keptConnections is a natscred.Keeper that hands on each connection it is run beside.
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
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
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

// A process connects as a static user only with a seed and no service token: a service token, alone
// or beside a seed (which the connect refuses), and no credential at all are not static users.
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
