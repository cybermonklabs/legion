package gcp

import (
	"errors"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/oidc"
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
	return values, nil
}

func dispatchServiceAccountSubject(s dispatchSettings) string {
	return "system:serviceaccount:" + s.namespace + ":" + s.hostname
}

func dispatchOwnListenerAccount(s dispatchSettings, clusterIssuer string) string {
	if s.oidcAudience == "" {
		return ""
	}
	subject := dispatchServiceAccountSubject(s) + "-listener"
	if s.oidcIssuer == "" {
		return subject
	}
	issuers, _ := oidc.ParseNamedIssuers("oidcIssuer", s.oidcIssuer)
	name, trusted := oidc.IssuerName(issuers, &clusterIssuer)
	switch {
	case !trusted:
		return ""
	case name == "":
		return subject
	}
	return subject + "=" + name
}

func dispatchListenerAccounts(s dispatchSettings, own string) (string, error) {
	if own == "" {
		return strings.Join(s.listenerAccounts, ","), nil
	}
	for i, entry := range s.listenerAccounts {
		if _, account, _ := strings.Cut(entry, "/"); account == own {
			return "", core.InputErrorf("listenerAccounts", "listenerAccounts[%d] repeats the account of the component's own listener, which the component lists under machine id %s: remove the entry", i, s.hostname)
		}
	}
	return strings.Join(append([]string{s.hostname + "/" + own}, s.listenerAccounts...), ","), nil
}

func dispatchListenerURL(s dispatchSettings) string {
	return "http://" + clusterLocal(s.hostname+"-listener", s.namespace) + ":" + strconv.Itoa(core.DefaultListenerPort)
}

const (
	accountTokenFile    = "token"
	accountTokenSeconds = 3600

	dispatchAccountTokenDir  = "/var/run/secrets/envoy-listener"
	dispatchAccountTokenFile = dispatchAccountTokenDir + "/" + accountTokenFile

	listenerReportTokenDir = "/var/run/secrets/dispatch"
)

func dispatchListenerIdentityEnv(s dispatchSettings, issuer, audience string) corev1.EnvVarArray {
	subject := dispatchServiceAccountSubject(s)
	return corev1.EnvVarArray{
		valueEnv("ENVOY_OIDC_ISSUER", issuer), valueEnv("ENVOY_OIDC_AUDIENCE", audience),
		valueEnv("ENVOY_OIDC_ACCOUNTS", subject), valueEnv("ENVOY_DISPATCH_PRINCIPAL", subject),
	}
}

func accountTokenVolume(name, dir, audience string) (corev1.VolumeMountArgs, corev1.VolumeArgs) {
	return corev1.VolumeMountArgs{Name: pulumi.String(name), MountPath: pulumi.String(dir), ReadOnly: pulumi.Bool(true)},
		corev1.VolumeArgs{Name: pulumi.String(name), Projected: &corev1.ProjectedVolumeSourceArgs{Sources: corev1.VolumeProjectionArray{
			corev1.VolumeProjectionArgs{ServiceAccountToken: &corev1.ServiceAccountTokenProjectionArgs{Audience: pulumi.String(audience), ExpirationSeconds: pulumi.Int(accountTokenSeconds), Path: pulumi.String(accountTokenFile)}},
		}}}
}

func listenerReportCredential(dispatchURL, audience string) (corev1.EnvVarArray, corev1.VolumeMountArgs, corev1.VolumeArgs) {
	env := corev1.EnvVarArray{
		valueEnv("ENVOY_DISPATCH_URL", dispatchURL),
		valueEnv("ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE", listenerReportTokenDir+"/"+accountTokenFile),
	}
	mount, volume := accountTokenVolume("dispatch-account-token", listenerReportTokenDir, audience)
	return env, mount, volume
}
