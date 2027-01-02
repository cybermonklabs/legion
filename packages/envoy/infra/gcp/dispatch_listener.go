package gcp

import (
	"errors"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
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
	values = append(values, valueEnv(bus.NoSessionConsumerGrantEnvVar, "true"))
	if s.dispatchEndpoints {
		values = append(values, valueEnv("ENVOY_DISPATCH_ENDPOINTS", "on"))
	}
	return values, nil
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

type dispatchListenerIDToken struct{ account, audience string }

func (t dispatchListenerIDToken) given() bool { return t.account != "" }

func dispatchListenerIDTokenOf(args *DispatchArgs, enforced bool) (dispatchListenerIDToken, error) {
	token := dispatchListenerIDToken{account: args.ListenerIdTokenAccount, audience: args.ListenerIdTokenAudience}
	const both = "listenerIdTokenAccount and listenerIdTokenAudience name the Google identity token Dispatch presents to its listener in place of its projected Kubernetes token, and are given together"
	switch {
	case token.account == "" && token.audience != "":
		return dispatchListenerIDToken{}, core.InputErrorf("listenerIdTokenAccount", "listenerIdTokenAccount is required when listenerIdTokenAudience is set: %s", both)
	case token.account != "" && token.audience == "":
		return dispatchListenerIDToken{}, core.InputErrorf("listenerIdTokenAudience", "listenerIdTokenAudience is required when listenerIdTokenAccount is set: %s", both)
	case token.given() && !googleServiceAccountRule.MatchString(token.account):
		return dispatchListenerIDToken{}, core.InputErrorf("listenerIdTokenAccount", "listenerIdTokenAccount must be <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids")
	case enforced && !token.given():
		return dispatchListenerIDToken{}, core.InputErrorf("listenerRoleFront", "listenerRoleFront enforce needs listenerIdTokenAccount and listenerIdTokenAudience: the role front admits a caller on a Google identity token alone, and without them Dispatch presents its projected Kubernetes token")
	}
	return token, nil
}

func dispatchListenerIdentityEnv(s dispatchSettings, issuer, audience string) corev1.EnvVarArray {
	env := corev1.EnvVarArray{}
	if token := s.listenerIDToken; token.given() {
		env = append(env, valueEnv("ENVOY_OIDC_GOOGLE_AUDIENCE", token.audience),
			valueEnv("ENVOY_OIDC_GOOGLE_ACCOUNTS", token.account), valueEnv("ENVOY_DISPATCH_PRINCIPAL", token.account))
	} else {
		subject := dispatchServiceAccountSubject(s)
		env = append(env, valueEnv("ENVOY_OIDC_ISSUER", issuer), valueEnv("ENVOY_OIDC_AUDIENCE", audience),
			valueEnv("ENVOY_OIDC_ACCOUNTS", subject), valueEnv("ENVOY_DISPATCH_PRINCIPAL", subject))
	}
	return append(env, envVars(s.listenerRoleFront)...)
}

func dispatchAppListenerIdentity(s dispatchSettings, listenerURL string) (corev1.EnvVarArray, corev1.VolumeMountArray, corev1.VolumeArray) {
	if token := s.listenerIDToken; token.given() {
		return corev1.EnvVarArray{valueEnv(config.DispatchIDTokenAccountEnvVar, token.account), valueEnv(config.DispatchIDTokenAudienceEnvVar, token.audience)}, nil, nil
	}
	mount, volume := dispatchAccountTokenVolume(listenerURL)
	return corev1.EnvVarArray{valueEnv(config.DispatchAccountTokenFileEnvVar, dispatchAccountTokenFile)}, corev1.VolumeMountArray{mount}, corev1.VolumeArray{volume}
}

func dispatchAccountTokenVolume(audience string) (corev1.VolumeMountArgs, corev1.VolumeArgs) {
	const name = "envoy-listener-account-token"
	return corev1.VolumeMountArgs{Name: pulumi.String(name), MountPath: pulumi.String(dispatchAccountTokenDir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeArgs{Name: pulumi.String(name), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{Audience: pulumi.String(audience), ExpirationSeconds: pulumi.Int(dispatchAccountTokenSeconds), Path: pulumi.String("token")}},
		}}}
}
