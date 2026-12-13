package daemon

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// lookup is os.LookupEnv over exactly values, whatever the shell running the test set.
func lookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

// The workflow's own NATS connection authenticates as the seed the daemon resolved from
// nats_nkey_seed_file — the seed every pane receives — so a daemon boots against a server whose one
// user is that seed's nkey, and without it the same server refuses the daemon's boot.
func TestTheWorkflowConnectsAsTheNatsSeedTheDaemonResolved(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	seed, public := testnkeys.User(t)
	url := testnats.StartNkeyAuthorized(t, public)
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := nats.Connect(url, nats.Name(t.Name()), nats.Nkey(public, user.Sign), nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect as the seed's user: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("create notification stream: %v", err)
	}

	t.Run("with the seed", func(t *testing.T) {
		cfg := workflowConfig(t, url)
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, seed+"\n")
		tokens, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })
		if err := bootsOn(t, cfg, tokens, calls, 60*time.Second, quietLogger()); err != nil {
			t.Fatalf("boot with the seed = %v, want the daemon serving", err)
		}
	})
	t.Run("without one", func(t *testing.T) {
		cfg := workflowConfig(t, url)
		tokens, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })
		err := bootsOn(t, cfg, tokens, calls, 60*time.Second, quietLogger())
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "authorization violation") {
			t.Fatalf("boot without a seed = %v, want the server's authorization violation", err)
		}
	})
}

// The workflow's connection authenticates as the daemon's own seed when it has one, over the pane
// seed every pane receives, and logs that user once, by public key and whether it is the pane user:
// a server whose one user is the daemon seed's admits a daemon configured with both seeds, and
// refuses one configured with the pane seed alone, which it then connects as.
func TestTheWorkflowConnectsAsTheDaemonSeedOverThePaneSeed(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	daemonSeed, daemonUser := testnkeys.User(t)
	paneSeed, paneUser := testnkeys.User(t)
	url := testnats.StartNkeyAuthorized(t, daemonUser)
	user, err := nkeys.FromSeed([]byte(daemonSeed))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := nats.Connect(url, nats.Name(t.Name()), nats.Nkey(daemonUser, user.Sign), nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect as the daemon seed's user: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("create notification stream: %v", err)
	}

	t.Run("with both seeds", func(t *testing.T) {
		cfg := workflowConfig(t, url)
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, paneSeed+"\n")
		cfg.NatsDaemonNkeySeedFile = testnkeys.SeedFile(t, daemonSeed+"\n")
		var out syncBuffer
		tokens, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })
		if err := bootsOn(t, cfg, tokens, calls, 60*time.Second, slog.New(slog.NewTextHandler(&out, nil))); err != nil {
			t.Fatalf("boot with both seeds = %v, want the daemon serving", err)
		}
		logged := out.String()
		want := `level=INFO msg="legion daemon connects to NATS" user=` + daemonUser + ` paneUser=false seed=daemon`
		if strings.Count(logged, "legion daemon connects to NATS") != 1 || !strings.Contains(logged, want) {
			t.Errorf("log =\n%s\nwant exactly one line containing %s", logged, want)
		}
		for _, seed := range []string{daemonSeed, paneSeed} {
			if strings.Contains(logged, seed) {
				t.Errorf("log carries a seed:\n%s", logged)
			}
		}
	})
	t.Run("with the pane seed alone", func(t *testing.T) {
		cfg := workflowConfig(t, url)
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, paneSeed+"\n")
		var out syncBuffer
		tokens, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })
		err := bootsOn(t, cfg, tokens, calls, 60*time.Second, slog.New(slog.NewTextHandler(&out, nil)))
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "authorization violation") {
			t.Fatalf("boot with the pane seed alone = %v, want the server's authorization violation", err)
		}
		want := `level=INFO msg="legion daemon connects to NATS" user=` + paneUser + ` paneUser=true seed=pane`
		if !strings.Contains(out.String(), want) {
			t.Errorf("log =\n%s\nwant a line containing %s", out.String(), want)
		}
	})
}

// chooseNATSConnection picks the daemon seed, else the pane seed, else none, and its one line says
// which user that is and whether it is the pane user, the daemon seed naming the pane user included.
// Each seed row's credential is the one boot resolves (natsauth.DaemonCredential): the row's daemon
// seed by NATS_DAEMON_NKEY_SEED, where the row has one, beside the pane seed readLaunchSecrets read.
// With the service token (nats_daemon_service_token_file), alone or beside the pane seed, the
// connection presents no seed, and its line names the account the token names, as no pane user,
// from the service token.
func TestChooseNATSConnectionNamesTheUserTheDaemonConnectsAs(t *testing.T) {
	t.Parallel()
	daemonSeed, daemonUser := testnkeys.User(t)
	paneSeed, paneUser := testnkeys.User(t)
	for _, tc := range []struct {
		name, daemon, pane, paneUser, seed, line string
	}{
		{"both", daemonSeed, paneSeed, paneUser, daemonSeed, "user=" + daemonUser + " paneUser=false seed=daemon"},
		{"the daemon seed alone", daemonSeed, "", "", daemonSeed, "user=" + daemonUser + " paneUser=false seed=daemon"},
		{"a daemon seed that is the pane seed", paneSeed, paneSeed, paneUser, paneSeed, "user=" + paneUser + " paneUser=true seed=daemon"},
		{"the pane seed alone", "", paneSeed, paneUser, paneSeed, "user=" + paneUser + " paneUser=true seed=pane"},
		{"neither", "", "", "", "", `user="" paneUser=false seed=none`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			daemonEnvironment := map[string]string{}
			if tc.daemon != "" {
				daemonEnvironment[natsauth.DaemonSeedVariable] = tc.daemon
			}
			credential, err := natsauth.DaemonCredential("", "", nil, tc.pane, lookup(daemonEnvironment))
			if err != nil {
				t.Fatalf("DaemonCredential of the row's seeds: %v", err)
			}
			nc, err := chooseNATSConnection(credential, tc.paneUser)
			// Named, never printed: a failure message is no place for a seed.
			name := map[string]string{daemonSeed: "the daemon seed", paneSeed: "the pane seed", "": "none"}
			if err != nil || nc.seed != tc.seed {
				t.Fatalf("chooseNATSConnection = %s, %v; want %s", name[nc.seed], err, name[tc.seed])
			}
			var out bytes.Buffer
			nc.log(slog.New(slog.NewTextHandler(&out, nil)))
			want := `level=INFO msg="legion daemon connects to NATS" ` + tc.line + "\n"
			if !strings.HasSuffix(out.String(), want) || strings.Count(out.String(), "\n") != 1 {
				t.Errorf("log = %q, want one line ending %q", out.String(), want)
			}
		})
	}
	file := tokenFile(t, testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour)))
	for _, tc := range []struct {
		name, pane, paneUser string
	}{
		{"the service token", "", ""},
		{"the service token beside the pane seed", paneSeed, paneUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credential, err := natsauth.DaemonCredential("", file, nil, tc.pane, lookup(nil))
			if err != nil {
				t.Fatalf("DaemonCredential of nats_daemon_service_token_file: %v", err)
			}
			nc, err := chooseNATSConnection(credential, tc.paneUser)
			// Named, never printed: a failure message is no place for a seed.
			name := map[string]string{daemonSeed: "the daemon seed", paneSeed: "the pane seed", "": "none"}
			if err != nil || nc.seed != "" {
				t.Fatalf("chooseNATSConnection = %s, %v; want no seed beside the service token", name[nc.seed], err)
			}
			if presented, _, account := nc.credential.ServiceToken(); nc.credential.Source() != natsauth.SourceServiceToken || presented != file || account != tokenAccount {
				t.Fatalf("chooseNATSConnection's credential = %q from %q naming %q; want the service token from %q naming %q",
					nc.credential.Source(), presented, account, file, tokenAccount)
			}
			var out bytes.Buffer
			nc.log(slog.New(slog.NewTextHandler(&out, nil)))
			want := `level=INFO msg="legion daemon connects to NATS" user=` + tokenAccount + " paneUser=false seed=service-token\n"
			if !strings.HasSuffix(out.String(), want) || strings.Count(out.String(), "\n") != 1 {
				t.Errorf("log = %q, want one line ending %q", out.String(), want)
			}
		})
	}
}

// The daemon's own seed reaches no launch: with both seeds configured, a root's and a worker's
// launch carry the pane seed as NATS_NKEY_SEED and nothing of the daemon seed, in no secret, no
// variable, and no other field of the spec. The daemon's service token is its own too: with
// nats_daemon_service_token_file or NATS_DAEMON_SERVICE_TOKEN_FILE beside the pane seed, each
// launch still carries the pane seed, and none carries the token, the path of its file, or a
// NATS_DAEMON_SERVICE name.
func TestNoLaunchCarriesTheDaemonSeed(t *testing.T) {
	t.Parallel()
	daemonSeed, paneSeed := testnkeys.UserSeed(t), testnkeys.UserSeed(t)
	for _, tc := range []struct {
		name    string
		key     string
		environ []string
	}{
		{"nats_daemon_nkey_seed_file", testnkeys.SeedFile(t, daemonSeed), nil},
		{"NATS_DAEMON_NKEY_SEED_FILE", "", []string{"NATS_DAEMON_NKEY_SEED_FILE=" + testnkeys.SeedFile(t, daemonSeed)}},
		{"NATS_DAEMON_NKEY_SEED", "", []string{"NATS_DAEMON_NKEY_SEED=" + daemonSeed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, paneSeed)
			cfg.NatsDaemonNkeySeedFile = tc.key
			rt := fake.NewRuntime()
			o := fakeRuntime(rt, &built{})
			o.environ = tmuxBootEnviron(cfg.StateDir, tc.environ...)
			d := startDaemon(t, cfg, o)

			root := lastLaunch(t, rt, d.spawn(architect()))
			worker := lastLaunch(t, rt, d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer, Prompt: "Wait."}))
			for kind, spec := range map[string]runtime.SpawnSpec{"root": root, "worker": worker} {
				if got := spec.Secrets["NATS_NKEY_SEED"]; got != paneSeed {
					t.Errorf("the %s launch's NATS_NKEY_SEED secret is %q, want the pane seed", kind, got)
				}
				if dump := fmt.Sprintf("%#v", spec); strings.Contains(dump, daemonSeed) || strings.Contains(dump, "NATS_DAEMON") {
					t.Errorf("the %s launch carries the daemon seed or its name: %s", kind, dump)
				}
			}
		})
	}
	token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
	file := tokenFile(t, token)
	for _, tc := range []struct {
		name    string
		key     string
		environ []string
	}{
		{"nats_daemon_service_token_file", file, nil},
		{"NATS_DAEMON_SERVICE_TOKEN_FILE", "", []string{"NATS_DAEMON_SERVICE_TOKEN_FILE=" + file}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, paneSeed)
			cfg.NatsDaemonServiceTokenFile = tc.key
			rt := fake.NewRuntime()
			o := fakeRuntime(rt, &built{})
			o.environ = tmuxBootEnviron(cfg.StateDir, tc.environ...)
			d := startDaemon(t, cfg, o)

			root := lastLaunch(t, rt, d.spawn(architect()))
			worker := lastLaunch(t, rt, d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer, Prompt: "Wait."}))
			for kind, spec := range map[string]runtime.SpawnSpec{"root": root, "worker": worker} {
				if got := spec.Secrets["NATS_NKEY_SEED"]; got != paneSeed {
					t.Errorf("the %s launch's NATS_NKEY_SEED secret is %q, want the pane seed", kind, got)
				}
				if dump := fmt.Sprintf("%#v", spec); strings.Contains(dump, token) || strings.Contains(dump, file) || strings.Contains(dump, "NATS_DAEMON_SERVICE") {
					t.Errorf("the %s launch carries the daemon's service token, its file or its name: %s", kind, dump)
				}
			}
		})
	}
}

// The daemon's own Envoy token, envoy_daemon_token_file's, reaches no launch: with it beside
// envoy_token_file, a root's and a worker's launch carry envoy_token_file's bearer as ENVOY_TOKEN
// and nothing of the daemon's token, its file's path or its key's name, in no secret, no variable
// and no other field of the spec. Under kubernetes the launch secrets hold that bearer alone, and
// no key of the providers Secret a pod reads (providersSecrets) is the daemon's token.
func TestNoLaunchCarriesTheDaemonsEnvoyToken(t *testing.T) {
	t.Parallel()
	const envoyBearer, daemonToken = "envoy-bearer-5c1e", "daemon-identity-token-7d2a"
	daemonTokenFile := tokenFile(t, daemonToken)
	carries := func(dump string) bool {
		return strings.Contains(dump, daemonToken) || strings.Contains(dump, daemonTokenFile) ||
			strings.Contains(dump, "envoy_daemon_token") || strings.Contains(dump, "ENVOY_DAEMON")
	}

	t.Run("launches", func(t *testing.T) {
		cfg := testConfig(t)
		cfg.EnvoyTokenFile, cfg.EnvoyDaemonTokenFile = tokenFile(t, envoyBearer), daemonTokenFile
		rt := fake.NewRuntime()
		d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))

		root := lastLaunch(t, rt, d.spawn(architect()))
		worker := lastLaunch(t, rt, d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer, Prompt: "Wait."}))
		for kind, spec := range map[string]runtime.SpawnSpec{"root": root, "worker": worker} {
			if got := spec.Secrets["ENVOY_TOKEN"]; got != envoyBearer {
				t.Errorf("the %s launch's ENVOY_TOKEN secret is %q, want envoy_token_file's bearer", kind, got)
			}
			if dump := fmt.Sprintf("%#v", spec); carries(dump) {
				t.Errorf("the %s launch carries the daemon's Envoy token, its file or its name: %s", kind, dump)
			}
		}
	})

	t.Run("kubernetes", func(t *testing.T) {
		cfg := kubernetesConfig(t, "https://127.0.0.1:1")
		cfg.EnvoyTokenFile, cfg.EnvoyDaemonTokenFile = tokenFile(t, envoyBearer), daemonTokenFile
		secrets, err := readLaunchSecrets(cfg, lookup(nil))
		if err != nil {
			t.Fatalf("readLaunchSecrets: %v", err)
		}
		if len(secrets) != 1 || secrets["ENVOY_TOKEN"] != envoyBearer {
			t.Errorf("the launch secrets are %d, ENVOY_TOKEN %q; want envoy_token_file's bearer alone", len(secrets), secrets["ENVOY_TOKEN"])
		}
		if dump := fmt.Sprintf("%#v %#v", secrets, providersSecrets(cfg, lookup(nil))); carries(dump) {
			t.Errorf("a launch secret or a providers Secret key carries the daemon's Envoy token, its file or its name: %s", dump)
		}
	})
}
