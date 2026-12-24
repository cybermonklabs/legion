package gcp

import (
	"errors"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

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
		ConsumerNames:           s.consumerNames,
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
	values = append(values, secretEnv("ENVOY_API_TOKEN", listenerSecret, "ENVOY_API_TOKEN"))
	return append(values, dispatchListenerRedeliveryEnv(s)...), nil
}

// dispatchListenerRedeliveryEnv turns on the listener's webhook redelivery sweep when Dispatch's
// GitHub App is configured. A Dispatch of this release no longer sweeps itself: it fences the
// sweep of the release before it and opens the listener's gate, so without these variables no
// process redelivers a failed delivery. The listener signs with the same App and key Dispatch
// reads (the Secret's value, a PEM or its base64, is what ENVOY_WEBHOOK_REDELIVERY_APP_KEY takes),
// and neither process sets a hook (ENVOY_WEBHOOK_REDELIVERY_HOOK, DISPATCH_REDELIVERY_HOOK), so
// both use the bucket's unprefixed gate and state keys.
func dispatchListenerRedeliveryEnv(s dispatchSettings) corev1.EnvVarArray {
	if s.appClientID == "" {
		return nil
	}
	return corev1.EnvVarArray{
		valueEnv("ENVOY_WEBHOOK_REDELIVERY", "on"),
		valueEnv("ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID", s.appClientID),
		secretEnv("ENVOY_WEBHOOK_REDELIVERY_APP_KEY", s.appKeySecretName, s.appKeySecretKey),
	}
}

func dispatchServiceAccountSubject(s dispatchSettings) string {
	return "system:serviceaccount:" + s.namespace + ":" + s.hostname
}

func dispatchListenerURL(s dispatchSettings) string {
	return "http://" + clusterLocal(s.hostname+"-listener", s.namespace) + ":" + strconv.Itoa(core.DefaultListenerPort)
}

const (
	dispatchAccountTokenDir     = "/var/run/secrets/envoy-listener"
	dispatchAccountTokenFile    = dispatchAccountTokenDir + "/token"
	dispatchAccountTokenSeconds = 3600
)

func dispatchListenerIdentityEnv(s dispatchSettings, issuer, audience string) corev1.EnvVarArray {
	subject := dispatchServiceAccountSubject(s)
	return corev1.EnvVarArray{
		valueEnv("ENVOY_OIDC_ISSUER", issuer), valueEnv("ENVOY_OIDC_AUDIENCE", audience),
		valueEnv("ENVOY_OIDC_ACCOUNTS", subject), valueEnv("ENVOY_DISPATCH_PRINCIPAL", subject),
	}
}

func dispatchAccountTokenVolume(audience string) (corev1.VolumeMountArgs, corev1.VolumeArgs) {
	const name = "envoy-listener-account-token"
	return corev1.VolumeMountArgs{Name: pulumi.String(name), MountPath: pulumi.String(dispatchAccountTokenDir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeArgs{Name: pulumi.String(name), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{Audience: pulumi.String(audience), ExpirationSeconds: pulumi.Int(dispatchAccountTokenSeconds), Path: pulumi.String("token")}},
		}}}
}
