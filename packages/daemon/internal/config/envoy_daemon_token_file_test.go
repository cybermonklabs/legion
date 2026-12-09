package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// `envoy_daemon_token_file` names the file of a token of the daemon's own platform identity, which
// the daemon's clean stop of a role's session alone presents to the Envoy listener. It is read as
// `envoy_token_file` is: a relative path against the configuration file's directory, an absolute
// one as written, and a value written blank refused at load naming the key.
//
// No pod receives it. The loader refuses it naming a file whose contents a launch carries, spelt
// alike or not: `envoy_token_file` (every launch's ENVOY_TOKEN), `nats_nkey_seed_file` (every
// launch's NATS_NKEY_SEED, the providers Secret's key of that name under kubernetes), the
// private-name rule file, `dispatch_token_file` and `dispatch_token_transition_file`, and, under
// tmux, a provider key's file, which every pane's Oh My Pi receives in its environment; each
// refusal names the keys and never the path. Under kubernetes a provider key is a key of the
// providers Secret and names no file at all, the daemon's included. The controller's own file,
// which `legion controller start` hands its Oh My Pi, refuses the key as one it never reads.
//
// Under runtime kubernetes with agent_secrets' exchange_audience and no `envoy_token_file`, the
// daemon presents its own broker token on every call to the Envoy listener, its clean stop
// included (ListenerPresentsBrokerToken), so it would never read the file, and the loader refuses
// the key there; beside `envoy_token_file` and the same exchange_audience it is taken.
func TestTheDaemonsEnvoyTokenFileReachesNoPod(t *testing.T) {
	const sharedFile = "/var/run/legion/ENVOY_TOKEN"
	const ownFile = "/var/run/secrets/legion/envoy-daemon/token"
	refusal := func(key, holder string) string {
		return "envoy_daemon_token_file names the file " + key + " names, whose contents " + holder +
			"; the daemon's own token reaches no pod, so give it a file of its own"
	}
	for _, tc := range []struct {
		name, body string
		// want is the path, where the configuration file's directory stands for {dir}; refused,
		// where set, is the refusal instead.
		want, refused string
	}{
		{name: "none", body: minimalFile},
		{name: "a relative path, under the file's directory", body: minimalFile + "envoy_daemon_token_file: secrets/envoy-daemon-token\n", want: "{dir}/secrets/envoy-daemon-token"},
		{name: "an absolute path beside envoy_token_file, under kubernetes", body: kubernetesFile + "envoy_daemon_token_file: " + ownFile + "\n", want: ownFile},
		{name: "an absolute path beside envoy_token_file and exchange_audience", body: kubernetesFile + exchangeAudienceBlock + "envoy_daemon_token_file: " + ownFile + "\n", want: ownFile},
		{name: "beside exchange_audience with no envoy_token_file", body: kubernetesWith("envoy_token_file: "+sharedFile+"\n", "") + exchangeAudienceBlock + "envoy_daemon_token_file: " + ownFile + "\n",
			refused: "envoy_daemon_token_file is set beside runtime.kubernetes.agent_secrets.exchange_audience with no envoy_token_file, under which the daemon presents its own broker token on every call to the Envoy listener, its clean stop of a role's session included, and never reads that file: leave envoy_daemon_token_file out, or set envoy_token_file"},
		{name: "blank", body: minimalFile + "envoy_daemon_token_file: \" \"\n", refused: "envoy_daemon_token_file must not be empty"},
		{name: "envoy_token_file's file", body: kubernetesFile + "envoy_daemon_token_file: " + sharedFile + "\n",
			refused: refusal("envoy_token_file", "every launch carries as ENVOY_TOKEN")},
		{name: "envoy_token_file's file, spelt otherwise", body: kubernetesFile + "envoy_daemon_token_file: /var/run/legion//secrets/../ENVOY_TOKEN\n",
			refused: refusal("envoy_token_file", "every launch carries as ENVOY_TOKEN")},
		{name: "nats_nkey_seed_file's file", body: kubernetesFile + "nats_nkey_seed_file: /var/run/legion/NATS_NKEY_SEED\nenvoy_daemon_token_file: /var/run/legion/NATS_NKEY_SEED\n",
			refused: refusal("nats_nkey_seed_file", "every launch carries as NATS_NKEY_SEED, a key of the providers Secret under runtime kubernetes")},
		{name: "the private-name rule file", body: minimalFile + "private_name_rules_file: /etc/legion/private-names.toml\nenvoy_daemon_token_file: /etc/legion/private-names.toml\n",
			refused: refusal("private_name_rules_file", "every launch carries as its leak guard's rules")},
		{name: "dispatch_token_file's file", body: minimalFile + "envoy_daemon_token_file: /var/run/legion/DISPATCH_TOKEN\n",
			refused: refusal("dispatch_token_file", "every launch carries a copy of")},
		{name: "dispatch_token_transition_file's file", body: kubernetesWith(dispatchTokenLine, brokerOn+"dispatch_token_transition_file: tokens/DISPATCH_TOKEN\n") + exchangeAudienceBlock + "envoy_daemon_token_file: tokens/DISPATCH_TOKEN\n",
			refused: refusal("dispatch_token_transition_file", "a launch into a pod built before dispatch_token_broker carries")},
		{name: "a provider key's file, under tmux", body: minimalFile + "provider_keys:\n  ANTHROPIC_API_KEY: file:/etc/legion/providers/ANTHROPIC_API_KEY\nenvoy_daemon_token_file: /etc/legion/providers/ANTHROPIC_API_KEY\n",
			refused: refusal("provider_keys.ANTHROPIC_API_KEY", "every pane's Oh My Pi receives in its environment")},
		{name: "a provider key naming the file, under kubernetes", body: kubernetesFile + "envoy_daemon_token_file: " + ownFile + "\nprovider_keys:\n  ANTHROPIC_API_KEY: file:" + ownFile + "\n",
			refused: "provider_keys.ANTHROPIC_API_KEY names a file, which only runtime tmux reads: under runtime kubernetes a provider key is a key of the providers Secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, tc.body)
			cfg, err := LoadForValidation(path, noEnv)
			if tc.refused != "" {
				if err == nil || err.Error() != tc.refused {
					t.Fatalf("LoadForValidation = %v, want %q", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if want := strings.ReplaceAll(tc.want, "{dir}", filepath.Dir(path)); cfg.EnvoyDaemonTokenFile != want {
				t.Errorf("EnvoyDaemonTokenFile = %q, want %q", cfg.EnvoyDaemonTokenFile, want)
			}
		})
	}

	t.Run("the controller's file", func(t *testing.T) {
		_, err := LoadController(controllerFile(t, requiredControllerKeys+"envoy_daemon_token_file: ./envoy-daemon-token\n"), "")
		if err == nil || !strings.HasPrefix(err.Error(), `unknown key "envoy_daemon_token_file" in the controller configuration`) {
			t.Fatalf("LoadController = %v, want the key refused as one the controller never reads", err)
		}
	})
}
