package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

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
	if len(requests) != 3 {
		t.Errorf("Dispatch received %d requests, want the boot's whoami and project read, and the list", len(requests))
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

func TestPrepareTmuxOnlyCopiesTheSharedDispatchBearerForLegacyOrClaude(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		backends       map[claim.Role]runtime.Backend
		acpRoles       []claim.Role
		existing, want string
	}{
		{"Codex and Oh My Pi", map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}, nil, "", ""},
		{"Codex and Oh My Pi with an existing file", map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}, nil, "existing-fixture", "existing-fixture"},
		{"Codex and Oh My Pi over ACP", map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}, []claim.Role{claim.RoleTester}, "", "fixture-bearer"},
		{"Codex and Claude", map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex, claim.RoleReviewer: runtime.BackendClaude}, nil, "", "fixture-bearer"},
		{"legacy Oh My Pi", nil, nil, "", "fixture-bearer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.DispatchURL, cfg.DispatchTokenBroker, cfg.WorkerBackends, cfg.ACPRoles = "https://dispatch.example", true, tc.backends, tc.acpRoles
			path := runtime.SecretFilePath(cfg.StateDir, runtime.DispatchTokenFileName)
			if tc.existing != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.existing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			reads := tmuxReads{launches: map[runtime.Backend]launchReads{}}
			for _, backend := range cfg.Backends() {
				reads.launches[backend] = launchReads{launcher: tmux.NewOmpLauncher(nil, "omp", "omp")}
			}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			if err := prepareTmux(cfg, quietLogger(), o, "fixture-bearer", reads, &plan{}); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(path)
			if tc.want == "" && !errors.Is(err, os.ErrNotExist) || tc.want != "" && (err != nil || string(body) != tc.want) {
				t.Fatalf("shared Dispatch bearer fixture did not have the expected state: %v", err)
			}
		})
	}
}

func TestBrokerOnlyTmuxBootDoesNotReadTheConfiguredSharedDispatchBearer(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.DispatchURL, cfg.DispatchTokenBroker = "https://dispatch.example", true
	cfg.DispatchTokenFile = filepath.Join(t.TempDir(), "absent-shared-bearer")
	cfg.Runtime.Tmux = &config.Tmux{PaneEnv: map[string]string{
		"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example",
		"LEGION_CODEX_TOKEN_FILE": filepath.Join(t.TempDir(), "gateway-token"),
	}}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}
	environ := tmuxBootEnviron(cfg.StateDir, "LEGION_CODEX_PATH="+filepath.Join(t.TempDir(), "absent-codex"))
	_, err := readBoot(cfg, environ, func(string) string { return "" }, false, thisHost(), "", quietLogger())
	if err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_PATH") {
		t.Fatalf("broker-only boot should reach launcher resolution with its legacy file missing: %v", err)
	}
	cfg.WorkerBackends[claim.RoleReviewer] = runtime.BackendClaude
	_, err = readBoot(cfg, environ, func(string) string { return "" }, false, thisHost(), "", quietLogger())
	if err == nil || !strings.Contains(err.Error(), "dispatch_token_file") {
		t.Fatalf("mixed boot should require the Claude bearer before launcher resolution: %v", err)
	}
}

func TestABootRefusesADaemonOnTheSharedBearer(t *testing.T) {
	t.Parallel()
	tmuxDaemon := func(t *testing.T) config.Config {
		cfg := testConfig(t)
		cfg.DispatchURL, cfg.DispatchTokenFile = "https://127.0.0.1:1", writeSecret(t, "dispatch-token", "shared-agent-token")
		return cfg
	}
	kubernetesDaemon := kubernetesConfig(t, "https://127.0.0.1:1")
	kubernetesDaemon.DispatchURL, kubernetesDaemon.DispatchTokenFile = "https://127.0.0.1:1", writeSecret(t, "dispatch-token", "shared-agent-token")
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
