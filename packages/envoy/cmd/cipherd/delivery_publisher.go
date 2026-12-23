package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const deliveryPublisherWorkloads = "BROKER_DELIVERY_PUBLISHER_WORKLOADS"

type publisherWorkload struct {
	Namespace      string `json:"namespace"`
	ServiceAccount string `json:"service_account"`
	Deployment     string `json:"deployment"`
	Container      string `json:"container"`
}

type publisherAdmission struct {
	http, nats identity.CallerVerifier
	observe    func(context.Context, identity.PodIdentity) (string, error)
}

// Configure only the broker's own cluster here. The configured issuer is the one that
// identifies Pods at KUBERNETES_SERVICE_HOST, not a credential or an address from a request.
func newPublisherAdmission(getenv func(string) string, registry *identity.Registry) (publisherAdmission, error) {
	var admission publisherAdmission
	raw := strings.TrimSpace(getenv(deliveryPublisherWorkloads))
	issuer := strings.TrimSpace(getenv("BROKER_DELIVERY_PUBLISHER_ISSUER"))
	if raw == "" && issuer == "" {
		return admission, nil
	}
	var workloads []publisherWorkload
	if err := json.Unmarshal([]byte(raw), &workloads); err != nil || len(workloads) == 0 || issuer == "" {
		return admission, fmt.Errorf("%s requires a nonempty JSON workload list and BROKER_DELIVERY_PUBLISHER_ISSUER", deliveryPublisherWorkloads)
	}
	provider, ok := registry.Pods().(interface {
		CallerVerifier([]string) identity.CallerVerifier
	})
	if !ok {
		return admission, fmt.Errorf("%s requires a Kubernetes identity provider", deliveryPublisherWorkloads)
	}
	admission.http = provider.CallerVerifier([]string{"agent-secrets"})
	admission.nats = provider.CallerVerifier([]string{"envoy-nats"})
	if admission.http == nil || !admission.http.TakesIssuer(issuer) || admission.nats == nil || !admission.nats.TakesIssuer(issuer) ||
		getenv("BROKER_NATS_K8S_AUDIENCE") != "envoy-nats" {
		return publisherAdmission{}, fmt.Errorf("%s requires a trusted local issuer and BROKER_NATS_K8S_AUDIENCE=envoy-nats", deliveryPublisherWorkloads)
	}
	byAccount := make(map[string]publisherWorkload, len(workloads))
	for _, workload := range workloads {
		account := "system:serviceaccount:" + workload.Namespace + ":" + workload.ServiceAccount
		if _, err := identityboot.ParsePodAccount(deliveryPublisherWorkloads, account, account); err != nil {
			return publisherAdmission{}, err
		}
		if _, duplicates := byAccount[account]; duplicates || workload.Deployment == "" || workload.Container == "" {
			return publisherAdmission{}, fmt.Errorf("%s requires one exact Deployment and container per account", deliveryPublisherWorkloads)
		}
		byAccount[account] = workload
	}
	cluster := &secrets.KubernetesAPI{Getenv: getenv,
		CAFile: getenv("BROKER_DELIVERY_PUBLISHER_KUBE_CA_FILE"), TokenFile: getenv("BROKER_DELIVERY_PUBLISHER_KUBE_TOKEN_FILE"),
	}
	admission.observe = func(ctx context.Context, pod identity.PodIdentity) (string, error) {
		workload, named := byAccount[pod.Account]
		if !pod.Bound() || !named || pod.IssuerURL != issuer || pod.Namespace != workload.Namespace {
			return "", nil
		}
		ok, err := cluster.IsPublisherPod(ctx, pod.Namespace, pod.Name, pod.UID, workload.ServiceAccount, workload.Deployment, workload.Container)
		if err != nil || !ok {
			return "", err
		}
		return workload.Container, nil
	}
	return admission, nil
}
