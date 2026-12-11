package config

import (
	"strings"
	"testing"
)

// The lines of the files below: the controller's own account beside the issue pods', an
// agent_secrets block that names no exchange audience, the setting on, and kubernetesFile's Envoy
// bearer, which the setting keeps required beside no dispatch_token_broker.
const (
	controllerAccounts         = "    pod: {service_account: legion-worker, controller_service_account: legion-controller}\n"
	agentSecretsWithNoAudience = "    agent_secrets:\n      url: https://secrets.internal.example\n" + agentSecretsTokenFile
	controllerOnlyOn           = "controller_only_exchange: true\n"
	envoyTokenLine             = "envoy_token_file: /var/run/legion/ENVOY_TOKEN\n"
)

// `controller_only_exchange: true` gives the exchange identity of
// runtime.kubernetes.agent_secrets.exchange_audience to the daemon-launched controller's pod
// alone, and that pod's Dispatch credential is its own trade at the broker. The loader refuses it
// under tmux, as it refuses dispatch_token_broker there; without
// runtime.kubernetes.pod.controller_service_account, by which the broker tells the controller's
// trade from an issue pod's; and without exchange_audience, with an agent_secrets block that names
// none or with no block at all, since the setting names no audience of its own. Each refusal names
// the setting and the key it lacks. Beside no dispatch_token_broker it keeps envoy_token_file
// required, since no issue pod trades for a listener credential then. A value that is no boolean is
// refused naming the key. It loads beside both keys, and beside dispatch_token_broker too, where it
// applies to nothing (ExchangeControllerOnly) and envoy_token_file may be left out as without it;
// false and a file that leaves it out load with the setting off, under tmux as well.
func TestControllerOnlyExchangeNeedsTheControllersAccountAndTheAudience(t *testing.T) {
	without := func(body, line string) string {
		t.Helper()
		if !strings.Contains(body, line) {
			t.Fatalf("the file holds no line %q to take out", line)
		}
		return strings.Replace(body, line, "", 1)
	}
	daemonLaunched := "controller: daemon\n" + kubernetesFile
	base := daemonLaunched + controllerAccounts + exchangeAudienceBlock + controllerOnlyOn
	broker := "controller: daemon\n" + kubernetesWith(dispatchTokenLine, brokerOn) + controllerAccounts + exchangeAudienceBlock + controllerOnlyOn
	const noAudience = "controller_only_exchange needs runtime.kubernetes.agent_secrets.exchange_audience: the setting gives that audience's projected token to the controller's pod alone and names no audience of its own"
	for name, tc := range map[string]struct{ body, want string }{
		"under tmux": {minimalFile + controllerOnlyOn,
			"controller_only_exchange is not used when runtime is tmux: a tmux daemon launches no controller pod to carry the exchange identity; remove controller_only_exchange"},
		"without controller_service_account": {daemonLaunched + exchangeAudienceBlock + controllerOnlyOn,
			"controller_only_exchange needs runtime.kubernetes.pod.controller_service_account: the broker tells the controller's trade from an issue pod's by the ServiceAccount each pod runs as, and without that key the controller's pod runs as the issue pods' own"},
		"with an agent_secrets block that names no exchange_audience": {daemonLaunched + controllerAccounts + agentSecretsWithNoAudience + controllerOnlyOn, noAudience},
		"with no agent_secrets block":                                 {daemonLaunched + controllerAccounts + controllerOnlyOn, noAudience},
		"without envoy_token_file beside no dispatch_token_broker": {without(base, envoyTokenLine),
			"envoy_token_file is required when runtime is kubernetes: controller_only_exchange gives runtime.kubernetes.agent_secrets.exchange_audience's identity to the controller's pod alone, so every issue pod receives the Envoy bearer"},
		"a setting that is no boolean": {strings.Replace(base, controllerOnlyOn, "controller_only_exchange: yes please\n", 1),
			"controller_only_exchange must be true or false"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation error = %v, want %q", err, tc.want)
			}
		})
	}

	for name, tc := range map[string]struct {
		body                string
		on, applies, broker bool
	}{
		"beside the controller's account and the audience":      {body: base, on: true, applies: true},
		"beside dispatch_token_broker":                          {body: broker, on: true, broker: true},
		"beside dispatch_token_broker with no envoy_token_file": {body: without(broker, envoyTokenLine), on: true, broker: true},
		"false":            {body: strings.Replace(base, controllerOnlyOn, "controller_only_exchange: false\n", 1)},
		"left out":         {body: without(base, controllerOnlyOn)},
		"false under tmux": {body: minimalFile + "controller_only_exchange: false\n"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if cfg.ControllerOnlyExchange != tc.on || cfg.ExchangeControllerOnly() != tc.applies || cfg.DispatchTokenBroker != tc.broker {
				t.Fatalf("ControllerOnlyExchange = %t, ExchangeControllerOnly = %t, DispatchTokenBroker = %t; want %t, %t and %t",
					cfg.ControllerOnlyExchange, cfg.ExchangeControllerOnly(), cfg.DispatchTokenBroker, tc.on, tc.applies, tc.broker)
			}
			if tc.applies && cfg.ListenerPresentsBrokerToken() {
				t.Fatalf("the daemon presents its broker token to the listener under the setting beside no dispatch_token_broker, want the Envoy bearer every issue pod is handed")
			}
		})
	}
}
