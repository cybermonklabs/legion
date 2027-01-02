package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

func lookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestTheWorkflowConnectsByTheSeedOfItsNATSConnection(t *testing.T) {
	t.Parallel()
	daemonSeed, daemonUser := testnkeys.User(t)
	paneSeed, paneUser := testnkeys.User(t)
	for _, tc := range []struct {
		name, admits, daemon, pane string
		refused                    bool
	}{
		{name: "the pane seed", admits: paneUser, pane: paneSeed},
		{name: "the daemon seed over the pane seed", admits: daemonUser, daemon: daemonSeed, pane: paneSeed},
		{name: "control: the pane seed on a server that admits the daemon's user alone", admits: daemonUser, pane: paneSeed, refused: true},
		{name: "control: no seed", admits: paneUser, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.StartNkeyAuthorizedInProcess(t, tc.admits)
			admin, err := natsauth.Connect([]string{url}, map[string]string{daemonUser: daemonSeed, paneUser: paneSeed}[tc.admits], t.Name(), nats.Timeout(5*time.Second))
			if err != nil {
				t.Fatalf("connect as the user that the server admits: %v", err)
			}
			t.Cleanup(admin.Close)
			js, err := jetstream.New(admin)
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			createDaemonNotificationStream(t, js)
			daemonEnvironment := map[string]string{}
			if tc.daemon != "" {
				daemonEnvironment[natsauth.DaemonSeedVariable] = tc.daemon
			}
			cfg := daemonGrantConfig(url)
			credential, err := natsauth.DaemonCredential("", "", cfg.NatsURLs, tc.pane, lookup(daemonEnvironment))
			if err != nil {
				t.Fatalf("DaemonCredential of the row's seeds: %v", err)
			}
			nc, err := chooseNATSConnection(credential, "")
			if err != nil {
				t.Fatalf("chooseNATSConnection of the row's seeds: %v", err)
			}
			attempt, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			err = grantWorkflow(t, &syncBuffer{}).connect(attempt, cfg, nc)
			if !tc.refused && err != nil {
				t.Fatalf("the workflow's connect = %v, want it admitted", err)
			}
			if tc.refused && !errors.Is(err, nats.ErrAuthorization) {
				t.Fatalf("the workflow's connect = %v, want the server's authorization violation", err)
			}
		})
	}
}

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
			name := map[string]string{daemonSeed: "the daemon seed", paneSeed: "the pane seed", "": "none"}
			if err != nil || nc.seed != tc.seed {
				t.Fatalf("chooseNATSConnection = %s, %v; want %s", name[nc.seed], err, name[tc.seed])
			}
			var out bytes.Buffer
			nc.log(slog.New(slog.NewTextHandler(&out, nil)), false)
			want := `level=INFO msg="legion daemon connects to NATS" ` + tc.line + " scopedIntake=false\n"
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
			name := map[string]string{daemonSeed: "the daemon seed", paneSeed: "the pane seed", "": "none"}
			if err != nil || nc.seed != "" {
				t.Fatalf("chooseNATSConnection = %s, %v; want no seed beside the service token", name[nc.seed], err)
			}
			if presented, _, account := nc.credential.ServiceToken(); nc.credential.Source() != natsauth.SourceServiceToken || presented != file || account != tokenAccount {
				t.Fatalf("chooseNATSConnection's credential = %q from %q naming %q; want the service token from %q naming %q",
					nc.credential.Source(), presented, account, file, tokenAccount)
			}
			var out bytes.Buffer
			nc.log(slog.New(slog.NewTextHandler(&out, nil)), true)
			want := `level=INFO msg="legion daemon connects to NATS" user=` + tokenAccount + " paneUser=false seed=service-token scopedIntake=true\n"
			if !strings.HasSuffix(out.String(), want) || strings.Count(out.String(), "\n") != 1 {
				t.Errorf("log = %q, want one line ending %q", out.String(), want)
			}
		})
	}
}

func TestNoLaunchCarriesTheDaemonsServiceToken(t *testing.T) {
	t.Parallel()
	paneSeed := testnkeys.UserSeed(t)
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
			worker := lastLaunch(t, rt, d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer, OldPrompt: "Wait."}))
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
