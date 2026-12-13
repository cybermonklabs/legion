package daemon

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheFiveExchangeConfigurationsReachTheRuntimeAsTheyShould(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		audience        string
		broker, setting bool
		applies         bool
	}{
		{name: "1"},
		{name: "2", audience: "fixture-exchange"},
		{name: "3", audience: "fixture-exchange", setting: true, applies: true},
		{name: "4", audience: "fixture-exchange", broker: true},
		{name: "5", audience: "fixture-exchange", broker: true, setting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.ControllerLaunch, cfg.EnvoyTokenFile = config.ControllerLaunchDaemon, "/var/run/legion/ENVOY_TOKEN"
			cfg.DispatchURL, cfg.DispatchTokenBroker, cfg.ControllerOnlyExchange = "https://dispatch.internal.example", tc.broker, tc.setting
			cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpirySeconds: 3600, ExchangeAudience: tc.audience}
			cfg.Runtime.Kubernetes.Pod = config.PodConfig{ServiceAccount: "legion-worker", ControllerServiceAccount: "legion-controller"}
			credential := sandbox.DispatchCredential{Broker: tc.broker}
			if !tc.broker {
				cfg.DispatchTokenFile, credential.Bearer = "/var/run/legion/DISPATCH_TOKEN", "dispatch-bearer"
			}
			opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", credential, lookup(nil), quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			if opts.ControllerOnlyExchange != tc.applies || opts.ListenerBroker || opts.Dispatch != credential {
				t.Fatal("runtime credentials differ from the five-configuration contract")
			}
			if got := brokerReason(cfg); (got != "") != tc.broker {
				t.Errorf("daemon broker reason = %q, global broker = %t", got, tc.broker)
			}
			if !tc.broker {
				var logged strings.Builder
				if _, err := dispatchCredential(context.Background(), cfg, "dispatch-bearer", "", nil, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
					t.Fatalf("dispatchCredential: %v", err)
				}
				if !strings.Contains(logged.String(), `"credential":"file"`) || strings.Contains(logged.String(), "dispatch-bearer") {
					t.Fatal("daemon credential log must identify the file without its value")
				}
			}
			cfg.Runtime.Kubernetes.Pod.Env = map[string]string{"DISPATCH_TOKEN_BROKER": "1"}
			_, err = checkOperatorConfig(cfg, lookup(nil))
			if reserved := tc.broker || tc.applies; (err != nil) != reserved {
				t.Errorf("operator DISPATCH_TOKEN_BROKER refusal = %v, runtime owns it = %t", err, reserved)
			}
		})
	}
}

func TestTheControllerOnlyExchangeRegistersTheControllersSessionsAlone(t *testing.T) {
	t.Parallel()
	const thumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	clock := newWaveClock()
	broker := &expiringBroker{t: t, clock: clock}
	server := httptest.NewServer(broker)
	defer server.Close()
	tokenFile := writeSecret(t, "token", "the-daemon's-token")
	secrets := config.AgentSecretsConfig{URL: server.URL, TokenFile: tokenFile, Audience: "agent-secrets", ExchangeAudience: "fixture-exchange"}
	register := func(controllerOnly bool, role claim.Role, pod string) {
		t.Helper()
		registrar := newRegistrar(secrets, controllerOnly, &cipher.Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile, Log: quietLogger()})
		stop, err := registrar.KeepPodSession(context.Background(), supervise.PodSession{
			PodUID: pod, Session: "ses_" + string(role), Thumbprint: thumbprint, Role: role, Generation: 1,
			Binding: true, Now: clock.Now,
			Token: func(context.Context) (string, error) { return "token-of-" + pod, nil },
			After: func(d time.Duration, f func()) func() bool { return clock.AfterFunc(d, f).Stop },
			Bound: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("register %s: %v", role, err)
		}
		stop()
	}
	register(true, claim.RoleTester, "pod-uid-issue")
	register(true, claim.RoleController, "pod-uid-controller")
	register(false, claim.RoleTester, "pod-uid-issue-without-the-setting")
	var pods []string
	for _, write := range broker.taken() {
		pods = append(pods, write.pod)
	}
	if want := []string{"pod-uid-controller", "pod-uid-issue-without-the-setting"}; !slices.Equal(pods, want) {
		t.Fatalf("broker registrations = %q, want %q", pods, want)
	}
}
