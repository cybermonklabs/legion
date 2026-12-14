package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// The loader stores the setting false beside the global broker (config's
// TestControllerOnlyExchangeNeedsTheControllersAccountAndTheAudience), so configuration 5 reaches
// the runtime as configuration 4 does.
func TestTheExchangeConfigurationsReachTheRuntimeAsTheyShould(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		audience               string
		broker, controllerOnly bool
	}{
		{name: "1"},
		{name: "2", audience: "fixture-exchange"},
		{name: "3", audience: "fixture-exchange", controllerOnly: true},
		{name: "4", audience: "fixture-exchange", broker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.ControllerLaunch, cfg.EnvoyTokenFile = config.ControllerLaunchDaemon, "/var/run/legion/ENVOY_TOKEN"
			cfg.DispatchURL, cfg.DispatchTokenBroker, cfg.ControllerOnlyExchange = "https://dispatch.internal.example", tc.broker, tc.controllerOnly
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
			if opts.ControllerOnlyExchange != tc.controllerOnly || opts.ListenerBroker || opts.Dispatch != credential {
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
			if reserved := tc.broker || tc.controllerOnly; (err != nil) != reserved {
				t.Errorf("operator DISPATCH_TOKEN_BROKER refusal = %v, runtime owns it = %t", err, reserved)
			}
		})
	}
}
