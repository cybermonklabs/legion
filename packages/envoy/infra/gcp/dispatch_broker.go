package gcp

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// dispatchBrokerCADir is where the app container reads the airlock authority's certificate, the
// key ca.crt of the ConfigMap brokerCaConfigMap names.
const dispatchBrokerCADir = "/etc/dispatch/broker-ca"

// configMapNameRule is a Kubernetes object's name, a DNS-1123 subdomain.
var configMapNameRule = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)

// dispatchBroker is the merge bot's broker as the component renders it: both URLs as given, and
// the ConfigMap that holds the airlock authority's certificate; all empty for none.
type dispatchBroker struct {
	url, proxyURL, caConfigMap string
}

// resolveDispatchBroker is brokerUrl, brokerProxyUrl and brokerCaConfigMap, set together or not
// at all, each held to what the app reads at boot: an absolute http(s) URL with no user,
// password, query or fragment, since each renders as a plain environment variable, and a
// ConfigMap name. No refusal quotes a value.
func resolveDispatchBroker(args *DispatchArgs) (dispatchBroker, error) {
	inputs := []struct{ name, value string }{
		{"brokerUrl", args.BrokerUrl}, {"brokerProxyUrl", args.BrokerProxyUrl}, {"brokerCaConfigMap", args.BrokerCaConfigMap},
	}
	var unset []string
	for _, in := range inputs {
		if in.value == "" {
			unset = append(unset, in.name)
		}
	}
	switch len(unset) {
	case len(inputs):
		return dispatchBroker{}, nil
	case 0:
	default:
		listed := strings.Join(unset[:len(unset)-1], ", ")
		if listed != "" {
			listed += " and "
		}
		return dispatchBroker{}, core.InputErrorf(unset[0], "brokerUrl, brokerProxyUrl and brokerCaConfigMap are set together or not at all: %s%s unset", listed, unset[len(unset)-1])
	}
	for _, in := range inputs[:2] {
		parsed, err := url.Parse(in.value)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || urlCarriesExtras(in.value, parsed) {
			return dispatchBroker{}, core.InputErrorf(in.name, "%s must be an absolute http(s) URL with no user, password, query or fragment, as Dispatch requires of it (not echoed)", in.name)
		}
	}
	if !trustedBrokerURL(args.BrokerUrl) {
		return dispatchBroker{}, core.InputErrorf("brokerUrl", "brokerUrl must be an https URL, or http on a loopback host, since Dispatch sends its identity token there (not echoed)")
	}
	if parsed, err := url.Parse(args.BrokerUrl); err != nil || strings.Trim(parsed.Path, "/") != "" {
		return dispatchBroker{}, core.InputErrorf("brokerUrl", "brokerUrl must have no path: Dispatch builds every broker request on it (not echoed)")
	}
	if !configMapNameRule.MatchString(args.BrokerCaConfigMap) {
		return dispatchBroker{}, core.InputErrorf("brokerCaConfigMap", "brokerCaConfigMap must be a ConfigMap's name: lowercase letters, digits, '-' and '.', at most 253 characters")
	}
	return dispatchBroker{url: args.BrokerUrl, proxyURL: args.BrokerProxyUrl, caConfigMap: args.BrokerCaConfigMap}, nil
}

// trustedBrokerURL is whether raw, an absolute http(s) URL, is https or plain http on a loopback
// host, as Dispatch requires of the broker it sends its identity token to.
func trustedBrokerURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "https" {
		return err == nil
	}
	host := parsed.Hostname()
	addr, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || err == nil && addr.IsLoopback()
}

// pod is what b adds to the app's pod: its three settings on envoy-dispatch, the mount of the
// certificate's directory there, read-only, and the volume of the ConfigMap's key ca.crt alone.
func (b dispatchBroker) pod() (corev1.EnvVarArray, corev1.VolumeMountArray, corev1.VolumeArray) {
	if b.url == "" {
		return nil, nil, nil
	}
	env := corev1.EnvVarArray{
		valueEnv("DISPATCH_BROKER_URL", b.url),
		valueEnv("DISPATCH_BROKER_PROXY_URL", b.proxyURL),
		valueEnv("DISPATCH_BROKER_CA_FILE", dispatchBrokerCADir+"/ca.crt"),
	}
	mounts := corev1.VolumeMountArray{corev1.VolumeMountArgs{Name: pulumi.String("broker-ca"), MountPath: pulumi.String(dispatchBrokerCADir), ReadOnly: pulumi.Bool(true)}}
	volumes := corev1.VolumeArray{corev1.VolumeArgs{Name: pulumi.String("broker-ca"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{
		Name:  pulumi.String(b.caConfigMap),
		Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String("ca.crt"), Path: pulumi.String("ca.crt")}},
	}}}
	return env, mounts, volumes
}
