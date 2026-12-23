package bus_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testnats"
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

// CheckUserSeed takes a user nkey seed alone, as a connection presents one: text that holds no
// seed is ErrNoSeed, and another type's seed, an account's here, is ErrNotUserSeed.
func TestCheckUserSeedTakesAUserSeedAlone(t *testing.T) {
	t.Parallel()
	account, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatalf("create nkey account: %v", err)
	}
	accountSeed, err := account.Seed()
	if err != nil {
		t.Fatalf("account seed: %v", err)
	}
	userSeed, _ := testnats.User(t)
	for _, tc := range []struct {
		name string
		seed []byte
		want error
	}{
		{"a user seed", []byte(userSeed), nil},
		{"an account seed", accountSeed, bus.ErrNotUserSeed},
		{"no seed", []byte("SUNOTASEED"), bus.ErrNoSeed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := bus.CheckUserSeed(tc.seed); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Errorf("CheckUserSeed(%s) = %v, want %v", tc.name, err, tc.want)
			}
		})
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
