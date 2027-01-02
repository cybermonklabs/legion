package gcp

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/rolefront"
)

var kubernetesLabelRule = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)

type roleFrontInput struct{ name, value string }

func listenerRoleFront(front, group, principalPrefix roleFrontInput) (rolefront.Front, []string, error) {
	inputs := []struct {
		roleFrontInput
		setting string
	}{{front, config.RoleFrontEnvVar}, {group, config.RoleGroupEnvVar}, {principalPrefix, config.RolePrincipalPrefixEnvVar}}
	values := make(map[string]string, len(inputs))
	for _, in := range inputs {
		values[in.name] = in.value
	}
	loaded, err := rolefront.Load(func(name string) string { return values[name] }, front.name, group.name, principalPrefix.name)
	if err != nil {
		var setting *rolefront.SettingError
		if errors.As(err, &setting) {
			return rolefront.Front{}, nil, core.InputErrorf(setting.Setting, "%v", err)
		}
		return rolefront.Front{}, nil, err
	}
	var env []string
	for _, in := range inputs {
		if in.value != "" {
			env = append(env, in.setting+"="+in.value)
		}
	}
	return loaded, env, nil
}

type roleFrontPeer struct {
	namespace string
	pods      map[string]string
}

func listenerRoleFrontPeer(prefix, modeInput string, enforced bool, namespace string, pods map[string]string, ownNamespace string) (*roleFrontPeer, error) {
	namespaceInput, podsInput := prefix+"roleFrontNamespace", prefix+"roleFrontPods"
	if namespace != "" {
		if !dnsLabel(namespace) {
			return nil, core.InputErrorf(namespaceInput, "%s %q must be a DNS label, the namespace of the front's pods", namespaceInput, namespace)
		}
		if len(pods) == 0 {
			return nil, core.InputErrorf(namespaceInput, "%s needs %s: it names the namespace of the pods that %s selects", namespaceInput, podsInput, podsInput)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(pods)) {
		if !kubernetesLabel(key, pods[key]) {
			return nil, core.InputErrorf(podsInput, "%s %q=%q must be a Kubernetes label: an optional DNS subdomain and / before a name, and a value, "+
				"each of letters, digits, '-', '_' and '.', at most 63, starting and ending with a letter or digit", podsInput, key, pods[key])
		}
	}
	if len(pods) == 0 {
		if enforced {
			return nil, core.InputErrorf(podsInput, "%s is required when %s is enforce: the listener then takes each caller's roles from the %s header, "+
				"which any peer that its NetworkPolicy admits could send itself, so the NetworkPolicy admits the front's pods alone", podsInput, modeInput, rolefront.Header)
		}
		return nil, nil
	}
	if namespace == "" {
		namespace = ownNamespace
	}
	return &roleFrontPeer{namespace: namespace, pods: pods}, nil
}

func (p *roleFrontPeer) ingress(port int) networkingv1.NetworkPolicyIngressRuleArray {
	peer := namespacePeers([]string{p.namespace})[0].(networkingv1.NetworkPolicyPeerArgs)
	peer.PodSelector = labelPeer(p.pods).PodSelector
	return networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(port, networkingv1.NetworkPolicyPeerArray{peer})}
}

func kubernetesLabel(key, value string) bool {
	name := key
	if prefix, rest, found := strings.Cut(key, "/"); found {
		if !dnsSubdomain(prefix) {
			return false
		}
		name = rest
	}
	return kubernetesLabelRule.MatchString(name) && kubernetesLabelRule.MatchString(value)
}
