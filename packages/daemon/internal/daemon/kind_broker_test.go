// The kind proofs' secrets broker, which the untagged gateway class configuration check and the
// e2e role-profile drivers both configure.

package daemon

import (
	"maps"
	"slices"
)

// kindBroker is the secrets broker of a kind proof: scripts/e2e/lib/kind-broker.sh's
// packages/dispatch/e2e/fake-broker.ts, served over https in the run's cluster under a CA of the
// run's own. The daemon trades its own Dispatch token at the package's broker, as every proof's
// daemon on dispatch_token_broker does (bootEnviron); this one is runtime.kubernetes.agent_secrets,
// where the daemon registers each role's session for its pod and every role trades its pod's
// exchange identity. URL is the broker's address, which the daemon and the pods both reach; TokenFile
// holds the daemon's own ServiceAccount token, which the cluster issued for the broker's audience.
type kindBroker struct {
	URL, TokenFile string
}

// The broker's pod exchange as kind-broker.sh configures it: the audience of the token each pod
// trades, which the daemon projects into every pod it builds, the ConfigMap the script makes in the
// legion namespace holding the run's CA as ca.pem, which every pod mounts at kindBrokerCADir, and
// the ServiceAccount every pod runs as. A namespace's default account will not do: the broker
// refuses it in every setting, since every pod of the namespace that names no account runs as it.
const (
	kindBrokerExchangeAudience = "legion-broker-exchange"
	kindBrokerCAConfigMap      = "legion-broker-ca"
	kindBrokerCADir            = "/etc/legion-broker-ca"
	kindBrokerPodAccount       = "legion-worker"
)

// agentSecrets is the runtime.kubernetes.agent_secrets block naming b, its audience the default.
func (b kindBroker) agentSecrets() map[string]any {
	return map[string]any{"url": b.URL, "token_file": b.TokenFile, "exchange_audience": kindBrokerExchangeAudience}
}

// trustedBy adds the run's CA to pod, a pod block of the file, and runs it as
// kindBrokerPodAccount: the ConfigMap mounted at kindBrokerCADir, SSL_CERT_DIR naming that
// directory, which Go's TLS reads beside the system bundle (the shim, the launcher and
// agent-secrets), and NODE_EXTRA_CA_CERTS naming the file, which Bun and Node read beside their
// own roots (each role's Dispatch client and Claude Code).
func (b kindBroker) trustedBy(pod map[string]any) map[string]any {
	env, _ := pod["env"].(map[string]string)
	env = maps.Clone(env)
	if env == nil {
		env = map[string]string{}
	}
	env["SSL_CERT_DIR"], env["NODE_EXTRA_CA_CERTS"] = kindBrokerCADir, kindBrokerCADir+"/ca.pem"
	volumes, _ := pod["volumes"].([]any)
	mounts, _ := pod["volume_mounts"].([]any)
	trusted := maps.Clone(pod)
	trusted["env"] = env
	trusted["service_account"] = kindBrokerPodAccount
	trusted["volumes"] = append(slices.Clone(volumes), map[string]any{
		"name": kindBrokerCAConfigMap, "config_map": map[string]any{"name": kindBrokerCAConfigMap, "items": []any{map[string]string{"key": "ca.pem", "path": "ca.pem"}}},
	})
	trusted["volume_mounts"] = append(slices.Clone(mounts), map[string]string{"volume": kindBrokerCAConfigMap, "mount_path": kindBrokerCADir})
	return trusted
}
