package gcp

import (
	"errors"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

func dispatchListenerEnv(s dispatchSettings, natsCredential corev1.EnvVarArgs, listenerSecret, url string) (corev1.EnvVarArray, error) {
	if s.natsInCluster && bus.LocalNATSURL(url) {
		return nil, core.InputErrorf("natsUrl", "natsUrl names a local NATS server; with natsInCluster the pods dial it directly, so the URL must name the hub's in-cluster Service")
	}
	env, err := (core.ListenerConfig{
		MachineID:               s.hostname,
		Port:                    core.DefaultListenerPort,
		ListenHost:              "0.0.0.0",
		SOCKS5Proxy:             s.socks5Proxy(),
		NATSReplicas:            s.natsReplicas,
		StreamMaxBytes:          s.streamMaxBytes,
		SenderMessagesPerMinute: s.senderMessagesPerMinute,
		SenderMessageBurst:      s.senderMessageBurst,
		StreamsOperatorMade:     s.streamsOperatorMade,
		ConsumerNames:           s.consumerNames,
		SourceCheck:             s.sourceCheck,
	}).Env([]string{url})
	if err != nil {
		var input *core.InputError
		if errors.As(err, &input) && input.Input == "socks5Proxy" {
			return nil, core.InputErrorf("natsUrl", "natsUrl names a local NATS server; the pods reach NATS only through the front door's SOCKS5 proxy, so the URL must be remote (the hub's tailnet name)")
		}
		return nil, core.InputErrorf("natsUrl", "%s", strings.ReplaceAll(err.Error(), "natsUrls[0]", "natsUrl"))
	}
	values := envVars(env)
	values = append(values, natsCredential)
	if s.listenerSharedToken {
		values = append(values, secretEnv("ENVOY_API_TOKEN", listenerSecret, "ENVOY_API_TOKEN"))
	}
	return append(values, valueEnv(bus.NoSessionConsumerGrantEnvVar, "true"), valueEnv("ENVOY_DISPATCH_ENDPOINTS", "on")), nil
}

func dispatchServiceAccountSubject(s dispatchSettings) string {
	return "system:serviceaccount:" + s.namespace + ":" + s.hostname
}

func dispatchListenerURL(s dispatchSettings) string {
	return "http://" + clusterLocal(s.hostname+"-listener", s.namespace) + ":" + strconv.Itoa(core.DefaultListenerPort)
}

func dispatchListenerIdentityEnv(s dispatchSettings, issuer, audience string) corev1.EnvVarArray {
	subject := dispatchServiceAccountSubject(s)
	return corev1.EnvVarArray{
		valueEnv("ENVOY_OIDC_ISSUER", issuer), valueEnv("ENVOY_OIDC_AUDIENCE", audience),
		valueEnv("ENVOY_OIDC_ACCOUNTS", subject), valueEnv("ENVOY_DISPATCH_PRINCIPAL", subject),
	}
}
