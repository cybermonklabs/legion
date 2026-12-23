package daemon

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// A tmux daemon on dispatch_token_broker trades its own machine identity for a token of its own
// session, and no pane gets that token: an Oh My Pi pane trades a session of its own that the
// daemon registers at the secrets broker, and every other pane, a Claude Code pane, presents the
// bearer dispatch_token_file holds. Boot writes the panes' token file from dispatch_token_file
// and plans no bearer for the daemon's own calls (plan.dispatchToken); every request the daemon's
// own client sends Dispatch, the boot's whoami and a read, carries the traded token under DPoP and
// never dispatch_token_file's bearer; the panes' file never holds the traded token; and the
// environment every pane inherits (tmux.PaneEnvironment of the daemon's own) holds none of the
// machine identity the daemon trades: its kind, audience and account names, and its token file.
// AGENT_SECRETS_URL names the broker and no identity, and a pane keeps it, as it keeps it from an
// operator's shell.
func TestATmuxPanesDispatchBearerIsNeverTheDaemonsTradedToken(t *testing.T) {
	t.Parallel()
	const paneToken = "pane-dispatch-bearer-6d0e"
	broker := newCredentialBroker(t, mintsTheDaemonsToken)
	cfg := testConfig(t)
	dispatchServer := newCredentialDispatch(t, daemonWhoami(cfg.Project))
	cfg.DispatchURL, cfg.DispatchTokenBroker = dispatchServer.URL, true
	cfg.DispatchTokenFile = writeSecret(t, "dispatch-token", paneToken)
	identity := podIdentity(t, broker.url)
	identity["AGENT_SECRETS_MACHINE_AUDIENCE"] = "legion-broker-exchange"
	identity["AGENT_SECRETS_POOL_ACCOUNT"] = "legion-daemon@example.iam.gserviceaccount.com"
	identity["AGENT_SECRETS_POOL_AUDIENCE"] = "//iam.googleapis.com/pool"
	var extra []string
	for name, value := range identity {
		extra = append(extra, name+"="+value)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.environ = tmuxBootEnviron(cfg.StateDir, extra...)

	if _, err := prepare(cfg, quietLogger(), o); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	paneFile, err := os.ReadFile(runtime.SecretFilePath(cfg.StateDir, runtime.DispatchTokenFileName))
	if err != nil {
		t.Fatalf("read the panes' Dispatch token file: %v", err)
	}
	if got := strings.TrimSpace(string(paneFile)); got != paneToken {
		t.Errorf("the panes' Dispatch token file holds %q (the daemon's traded token: %t), want dispatch_token_file's bearer",
			got, got == daemonBrokerToken)
	}

	transport, err := settledDispatch(t.Context(), cfg, getenvOf(identity), quietLogger())
	if err != nil {
		t.Fatalf("settle the daemon's Dispatch credential: %v", err)
	}
	if _, err := dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), transport).ListIssues(context.Background(), cfg.Project, nil); err != nil {
		t.Fatalf("list the project's issues: %v", err)
	}
	requests := dispatchServer.received()
	if len(requests) != 2 {
		t.Errorf("Dispatch received %d requests, want the boot's whoami and the read", len(requests))
	}
	for _, request := range requests {
		if request.header.Get("Authorization") != "DPoP "+daemonBrokerToken || request.header.Get("DPoP") == "" {
			t.Errorf("%s %s carried Authorization %q and DPoP %q, want the traded token under DPoP beside a proof",
				request.method, request.target, request.header.Get("Authorization"), request.header.Get("DPoP"))
		}
	}
	if strings.TrimSpace(string(paneFile)) == daemonBrokerToken {
		t.Errorf("the panes' Dispatch token file holds the token the daemon traded for its own session")
	}

	pane := tmux.PaneEnvironment(o.environ, cfg.StateDir)
	for name := range identity {
		if value, ok := pane[name]; ok && name != "AGENT_SECRETS_URL" {
			t.Errorf("a pane inherits %s=%q, the daemon's own broker identity", name, value)
		}
	}
	if _, ok := pane["AGENT_SECRETS_URL"]; !ok {
		t.Errorf("a pane inherits no AGENT_SECRETS_URL from %q: the environment read is not the daemon's", o.environ)
	}
}

// A daemon that configures dispatch_url on the shared dispatch_token_file bearer is refused at boot,
// where a loaded configuration and a test's struct both meet it (readBoot): Dispatch takes a step's
// handoff record only from the issue project's proven daemon, so such a daemon could finish no
// step. The refusal names the setting that fixes it, under tmux and under kubernetes alike, and
// boot reads nothing past it: no panes' token file is written. The control is the same tmux
// daemon with dispatch_token_broker beside the file, which boots.
func TestABootRefusesADaemonOnTheSharedBearer(t *testing.T) {
	t.Parallel()
	tmuxDaemon := func(t *testing.T) config.Config {
		cfg := testConfig(t)
		cfg.DispatchURL, cfg.DispatchTokenFile = "https://127.0.0.1:1", writeSecret(t, "dispatch-token", "shared-agent-token")
		return cfg
	}
	kubernetesDaemon := kubernetesConfig(t, "https://127.0.0.1:1")
	kubernetesDaemon.DispatchURL, kubernetesDaemon.DispatchTokenFile = "https://127.0.0.1:1", writeSecret(t, "dispatch-token", "shared-agent-token")
	// What a kubernetes boot reads before the Dispatch credential (TestTheDaemonNeverSendsTheTransitionToken).
	kubernetesDaemon.EnvoyTokenFile = writeSecret(t, "envoy-token", "envoy-bearer")
	kubernetesDaemon.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
	for name, cfg := range map[string]config.Config{"runtime tmux": tmuxDaemon(t), "runtime kubernetes": kubernetesDaemon} {
		t.Run(name, func(t *testing.T) {
			_, err := prepare(cfg, quietLogger(), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
			if err == nil || err.Error() != sharedBearerRefusal {
				t.Fatalf("prepare = %v, want the refusal %q", err, sharedBearerRefusal)
			}
			if !strings.Contains(err.Error(), "set dispatch_token_broker: true") {
				t.Fatalf("the refusal %q names no fix", err)
			}
			if _, statErr := os.Stat(runtime.SecretFilePath(cfg.StateDir, runtime.DispatchTokenFileName)); !os.IsNotExist(statErr) {
				t.Fatalf("the refused boot wrote the panes' token file (%v)", statErr)
			}
		})
	}
	t.Run("control: the broker beside the panes' bearer", func(t *testing.T) {
		cfg := tmuxDaemon(t)
		cfg.DispatchTokenBroker = true
		if _, err := prepare(cfg, quietLogger(), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))); err != nil {
			t.Fatalf("prepare on dispatch_token_broker = %v, want the boot on", err)
		}
	})
}

// Under dispatch_token_broker the boot's own trade needs the box's machine identity and the broker
// (daemonBrokerClient), and the boot makes that trade before it builds the tmux runtime, so the
// runtime does not check them again. A tmux boot without either is refused naming it, builds no
// runtime and calls no Dispatch. TestATmuxPanesDispatchBearerIsNeverTheDaemonsTradedToken is the
// pass: the same boot with both settles its credential.
func TestATmuxBrokerBootWithoutTheMachineIdentityRefusesBeforeItBuildsTheRuntime(t *testing.T) {
	t.Parallel()
	for missing, want := range map[string]string{
		"AGENT_SECRETS_URL":              "AGENT_SECRETS_URL names no secrets broker",
		"AGENT_SECRETS_MACHINE_IDENTITY": "AGENT_SECRETS_MACHINE_IDENTITY names none",
	} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			broker := newCredentialBroker(t, mintsTheDaemonsToken)
			cfg := testConfig(t)
			dispatchServer := newCredentialDispatch(t, daemonWhoami(cfg.Project))
			cfg.DispatchURL, cfg.DispatchTokenBroker = dispatchServer.URL, true
			cfg.DispatchTokenFile = writeSecret(t, "dispatch-token", "pane-dispatch-bearer")
			identity := podIdentity(t, broker.url)
			delete(identity, missing)
			var extra []string
			for name, value := range identity {
				extra = append(extra, name+"="+value)
			}
			record := &built{}
			o := fakeRuntime(fake.NewRuntime(), record)
			o.environ = tmuxBootEnviron(cfg.StateDir, extra...)

			err := run(t.Context(), cfg, quietLogger(), o)

			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("the boot without %s = %v, want it refused naming it (%q)", missing, err, want)
			}
			record.mu.Lock()
			defer record.mu.Unlock()
			if record.conns != nil {
				t.Errorf("the boot without %s built its runtime before it refused", missing)
			}
			if trades := broker.trades.Load(); trades != 0 {
				t.Errorf("the broker was asked %d trades, want none", trades)
			}
			if requests := dispatchServer.received(); len(requests) != 0 {
				t.Errorf("Dispatch received %d requests, want none", len(requests))
			}
		})
	}
}
