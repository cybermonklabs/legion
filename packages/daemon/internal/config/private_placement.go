package config

import (
	"cmp"
	"fmt"

	"gopkg.in/yaml.v3"
)

// readPrivatePlacement shares the public pod reader and its key-table group, but keeps the
// private key in every refusal. Accounts are checked against both kinds of public pod and the
// public repository cache account; no public block member is copied into the private pod.
func readPrivatePlacement(value *yaml.Node, public *Kubernetes) (*PrivatePlacement, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", privatePlacementKey)
	}
	fields, err := describedMembers(value, privatePlacementKey, privatePlacementKey)
	if err != nil {
		return nil, err
	}
	p := &PrivatePlacement{}
	if p.Namespace, err = requiredString(fields["namespace"], privatePlacementKey+".namespace", ""); err != nil {
		return nil, err
	}
	if p.Namespace == public.Namespace {
		return nil, fmt.Errorf("%s.namespace must differ from runtime.kubernetes.namespace: the private pods cannot share the public namespace", privatePlacementKey)
	}
	if p.Pod, err = readPod(fields["pod"], privatePlacementKey+".pod"); err != nil {
		return nil, err
	}
	if p.Pod.ServiceAccount == "" {
		return nil, fmt.Errorf("%s.pod.service_account is required: private pods must name their own account", privatePlacementKey)
	}
	publicAccount := cmp.Or(public.Pod.ServiceAccount, defaultServiceAccount)
	for _, account := range []struct{ key, value string }{
		{"service_account", p.Pod.ServiceAccount}, {"controller_service_account", p.Pod.ControllerServiceAccount},
	} {
		if account.value == "" {
			continue
		}
		for _, other := range []struct{ key, value string }{
			{podKey + ".service_account", publicAccount},
			{podKey + ".controller_service_account", public.Pod.ControllerServiceAccount},
			{kubernetesKey + ".repository_cache.service_account", public.RepositoryCache.ServiceAccount},
		} {
			if other.value != "" && account.value == other.value {
				return nil, fmt.Errorf("%s.pod.%s must differ from %s: private pods cannot use a public account", privatePlacementKey, account.key, other.key)
			}
		}
	}
	return p, nil
}
