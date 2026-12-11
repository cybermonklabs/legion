package daemon

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The five configurations of controller_only_exchange's before-merge check, as the daemon reads
// each: the exchange audience, dispatch_token_broker and the setting. The Sandbox runtime is handed
// the setting only where it applies, (3), since beside the broker every pod carries the exchange
// identity and every role trades already (config.Config.ExchangeControllerOnly), and
// runtime/sandbox's TestTheFiveExchangeConfigurations reads the pods and launches each hand-over
// builds. The daemon's own Dispatch credential is the file's bearer wherever the broker is off,
// the setting's (3) among them, so moving the daemon onto a broker credential under the setting,
// the check's control (d), would read otherwise here: the daemon trades its own identity only for
// dispatch_token_broker (brokerReason). And the operator's pod may set DISPATCH_TOKEN_BROKER only
// where no role is told it: the controller is told it under (3), every role under (4) and (5).
func TestTheFiveExchangeConfigurationsReachTheRuntimeAsTheyShould(t *testing.T) {
	t.Parallel()
	const (
		audience   = "legion-broker-exchange"
		byBroker   = "Legion's runtime sets in every pod that carries an exchange identity under dispatch_token_broker"
		controller = "Legion's runtime sets in the daemon-launched controller's pod under controller_only_exchange"
	)
	for _, tc := range []struct {
		name              string
		audience          string
		broker, setting   bool
		applies           bool   // the runtime is handed the setting (sandbox.Options.ControllerOnlyExchange)
		daemonTrades      string // what makes the daemon trade its own identity (brokerReason), "" for nothing
		brokerWordSetters string // who the operator pod check names as DISPATCH_TOKEN_BROKER's setter, "" for nobody
	}{
		{name: "(1) no exchange audience, the broker off, the setting off"},
		{name: "(2) the exchange audience, the broker off, the setting off", audience: audience},
		{name: "(3) the exchange audience, the broker off, the setting on", audience: audience, setting: true, applies: true, brokerWordSetters: controller},
		{name: "(4) the exchange audience, the broker on, the setting off", audience: audience, broker: true, daemonTrades: "dispatch_token_broker is set", brokerWordSetters: byBroker},
		{name: "(5) the exchange audience, the broker on, the setting on", audience: audience, broker: true, setting: true, daemonTrades: "dispatch_token_broker is set", brokerWordSetters: byBroker},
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

			if got := cfg.ExchangeControllerOnly(); got != tc.applies {
				t.Errorf("ExchangeControllerOnly = %t, want %t", got, tc.applies)
			}
			opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", credential, lookup(nil), quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			if opts.ControllerOnlyExchange != tc.applies || opts.ListenerBroker || opts.Dispatch != credential {
				t.Errorf("the runtime is handed ControllerOnlyExchange %t, ListenerBroker %t and a Dispatch credential the boot planned: %t; want %t, false and true",
					opts.ControllerOnlyExchange, opts.ListenerBroker, opts.Dispatch == credential, tc.applies)
			}

			if got := brokerReason(cfg); got != tc.daemonTrades {
				t.Errorf("the daemon trades its own identity for %q, want %q", got, tc.daemonTrades)
			}
			if !tc.broker {
				var logged strings.Builder
				if _, err := dispatchCredential(context.Background(), cfg, "dispatch-bearer", "", nil, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
					t.Fatalf("dispatchCredential: %v", err)
				}
				if !strings.Contains(logged.String(), `"credential":"file"`) || strings.Contains(logged.String(), "dispatch-bearer") {
					t.Errorf("the daemon's Dispatch credential is logged as %s, want the file's bearer, by its file alone", logged.String())
				}
			}

			cfg.Runtime.Kubernetes.Pod.Env = map[string]string{"DISPATCH_TOKEN_BROKER": "1"}
			_, err = checkOperatorConfig(cfg, lookup(nil))
			want := ""
			if tc.brokerWordSetters != "" {
				want = "runtime.kubernetes.pod.env sets DISPATCH_TOKEN_BROKER, which " + tc.brokerWordSetters
			}
			switch {
			case want == "" && err != nil:
				t.Errorf("checkOperatorConfig = %v, want the operator's DISPATCH_TOKEN_BROKER taken where no role is told it", err)
			case want != "" && (err == nil || err.Error() != want):
				t.Errorf("checkOperatorConfig = %v, want %q", err, want)
			}
		})
	}
}

// Under the setting the controller's pod alone carries the exchange identity, so the daemon's
// registrar registers the controller's sessions alone for their pods to trade under: an issue
// role's registration writes nothing to the broker, and no issue pod's session can be traded
// under, whatever that pod still mounts. Without the setting every role's is written, as before.
func TestTheControllerOnlyExchangeRegistersTheControllersSessionsAlone(t *testing.T) {
	t.Parallel()
	const thumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	clock := newWaveClock()
	broker := &expiringBroker{t: t, clock: clock}
	server := httptest.NewServer(broker)
	defer server.Close()
	tokenFile := writeSecret(t, "token", "the-daemon's-token")
	secrets := config.AgentSecretsConfig{URL: server.URL, TokenFile: tokenFile, Audience: "agent-secrets", ExchangeAudience: "legion-broker-exchange"}
	register := func(controllerOnly bool, role claim.Role, pod string) {
		t.Helper()
		registrar := newRegistrar(secrets, controllerOnly, &cipher.Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile, Log: quietLogger()})
		stop, err := registrar.KeepPodSession(context.Background(), supervise.PodSession{
			PodUID: pod, Session: "ses_" + string(role), Thumbprint: thumbprint, Role: role, Generation: 1,
			Token: func(context.Context) (string, error) { return "token-of-" + pod, nil },
			After: func(d time.Duration, f func()) func() bool { return clock.AfterFunc(d, f).Stop },
			Bound: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("register the %s's session for pod %s: %v", role, pod, err)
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
	if want := []string{"pod-uid-controller", "pod-uid-issue-without-the-setting"}; strings.Join(pods, " ") != strings.Join(want, " ") {
		t.Fatalf("the broker took registrations of pods %q, want %q: the controller's under the setting, and an issue role's only without it", pods, want)
	}
}
