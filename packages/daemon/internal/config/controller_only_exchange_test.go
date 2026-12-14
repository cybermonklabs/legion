package config

import (
	"strings"
	"testing"
)

const (
	controllerAccounts         = "    pod: {service_account: legion-worker, controller_service_account: legion-controller}\n"
	agentSecretsWithNoAudience = "    agent_secrets:\n      url: https://secrets.internal.example\n" + agentSecretsTokenFile
	controllerOnlyOn           = "controller_only_exchange: true\n"
	envoyTokenLine             = "envoy_token_file: /var/run/legion/ENVOY_TOKEN\n"
)

func TestControllerOnlyExchangeNeedsTheControllersAccountAndTheAudience(t *testing.T) {
	t.Parallel()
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
	for name, tc := range map[string]struct {
		body string
		keys []string
	}{
		"under tmux": {minimalFile + controllerOnlyOn, []string{"controller_only_exchange", "tmux"}},
		"without controller_service_account": {daemonLaunched + exchangeAudienceBlock + controllerOnlyOn,
			[]string{"controller_only_exchange", "runtime.kubernetes.pod.controller_service_account"}},
		"the issue pods' account": {daemonLaunched + "    pod: {service_account: legion-worker, controller_service_account: legion-worker}\n" + exchangeAudienceBlock + controllerOnlyOn,
			[]string{"controller_only_exchange", "runtime.kubernetes.pod.controller_service_account", "runtime.kubernetes.pod.service_account"}},
		"the namespace's default account": {daemonLaunched + "    pod: {controller_service_account: default}\n" + exchangeAudienceBlock + controllerOnlyOn,
			[]string{"controller_only_exchange", "runtime.kubernetes.pod.controller_service_account", "runtime.kubernetes.pod.service_account"}},
		"without exchange_audience": {daemonLaunched + controllerAccounts + agentSecretsWithNoAudience + controllerOnlyOn,
			[]string{"controller_only_exchange", "runtime.kubernetes.agent_secrets.exchange_audience"}},
		"without agent_secrets": {daemonLaunched + controllerAccounts + controllerOnlyOn,
			[]string{"controller_only_exchange", "runtime.kubernetes.agent_secrets.exchange_audience"}},
		"without envoy_token_file": {without(base, envoyTokenLine), []string{"controller_only_exchange", "envoy_token_file"}},
		"not a boolean": {strings.Replace(base, controllerOnlyOn, "controller_only_exchange: yes please\n", 1),
			[]string{"controller_only_exchange", "true or false"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil {
				t.Fatal("LoadForValidation accepted an invalid controller-only exchange configuration")
			}
			for _, key := range tc.keys {
				if !strings.Contains(err.Error(), key) {
					t.Errorf("LoadForValidation error = %v; must name %s", err, key)
				}
			}
		})
	}

	for name, tc := range map[string]struct {
		body            string
		applies, broker bool
	}{
		"beside the controller's account and the audience":      {body: base, applies: true},
		"beside dispatch_token_broker":                          {body: broker, broker: true},
		"beside dispatch_token_broker with no envoy_token_file": {body: without(broker, envoyTokenLine), broker: true},
		"false":            {body: strings.Replace(base, controllerOnlyOn, "controller_only_exchange: false\n", 1)},
		"left out":         {body: without(base, controllerOnlyOn)},
		"false under tmux": {body: minimalFile + "controller_only_exchange: false\n"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if cfg.ControllerOnlyExchange != tc.applies || cfg.DispatchTokenBroker != tc.broker {
				t.Fatalf("ControllerOnlyExchange = %t, DispatchTokenBroker = %t; want %t and %t",
					cfg.ControllerOnlyExchange, cfg.DispatchTokenBroker, tc.applies, tc.broker)
			}
			if tc.applies && cfg.ListenerPresentsBrokerToken() {
				t.Fatal("controller-only exchange changed the daemon's listener credential")
			}
		})
	}
}
