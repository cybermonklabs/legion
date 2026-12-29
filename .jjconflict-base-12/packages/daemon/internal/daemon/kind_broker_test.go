package daemon

import (
	"maps"
	"slices"
)

type kindBroker struct {
	URL, TokenFile string
}

const (
	kindBrokerExchangeAudience = "legion-broker-exchange"
	kindBrokerCAConfigMap      = "legion-broker-ca"
	kindBrokerCADir            = "/etc/legion-broker-ca"
	kindBrokerPodAccount       = "legion-worker"
)

func (b kindBroker) agentSecrets() map[string]any {
	return map[string]any{"url": b.URL, "token_file": b.TokenFile, "exchange_audience": kindBrokerExchangeAudience}
}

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
