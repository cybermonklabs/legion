package sandbox

import (
	"fmt"
	"net/http"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/flowcontrol"
)

const (
	clientQPS   = 50
	clientBurst = 100
)

type kubeClients struct {
	dyn  dynamic.Interface
	kube kubernetes.Interface
}

type runtimeClients struct {
	informers, requests kubeClients
	marks               rest.Interface
}

func clients(rc *rest.Config) (runtimeClients, error) {
	informerConfig, requestConfig := clientConfigs(rc)
	informers, err := clientsOf(informerConfig)
	if err != nil {
		return runtimeClients{}, err
	}
	requests, err := clientsOf(requestConfig)
	if err != nil {
		return runtimeClients{}, err
	}
	marks, err := markClient(requestConfig)
	if err != nil {
		return runtimeClients{}, err
	}
	return runtimeClients{informers: informers, requests: requests, marks: marks}, nil
}

func clientConfigs(rc *rest.Config) (informers, requests *rest.Config) {
	requests = requestConfig(rc)
	informers = rest.CopyConfig(requests)
	informers.Timeout = 0
	return informers, requests
}

func requestConfig(rc *rest.Config) *rest.Config {
	requests := rest.CopyConfig(rc)
	if requests.RateLimiter == nil {
		requests.RateLimiter = flowcontrol.NewTokenBucketRateLimiter(clientQPS, clientBurst)
	}
	requests.Timeout = apiTimeout
	return requests
}

func clientsOf(rc *rest.Config) (kubeClients, error) {
	dynamicConfig := rest.CopyConfig(rc)
	dynamicConfig.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return rulesRetirementTransport{next}
	})
	dyn, err := dynamic.NewForConfig(dynamicConfig)
	if err != nil {
		return kubeClients{}, fmt.Errorf("sandbox runtime: dynamic client: %w", err)
	}
	kube, err := coreClient(rc)
	if err != nil {
		return kubeClients{}, fmt.Errorf("sandbox runtime: kubernetes client: %w", err)
	}
	return kubeClients{dyn: dyn, kube: kube}, nil
}

func coreClient(rc *rest.Config) (*kubernetes.Clientset, error) {
	config := rest.CopyConfig(rc)
	config.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return evictionTransport{next}
	})
	return kubernetes.NewForConfig(config)
}

type rulesRetirementRequest struct{}

type rulesRetirementTransport struct{ http.RoundTripper }

func (t rulesRetirementTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(req)
	if res != nil && req.Context().Value(rulesRetirementRequest{}) != nil {
		res.Header.Del("Warning")
	}
	return res, err
}

func markClient(rc *rest.Config) (rest.Interface, error) {
	config := rest.CopyConfig(rc)
	config.GroupVersion = &schema.GroupVersion{Group: sandboxGVR.Group, Version: sandboxGVR.Version}
	config.APIPath = "/apis"
	config.ContentType = k8sruntime.ContentTypeJSON
	config.AcceptContentTypes = k8sruntime.ContentTypeJSON
	config.NegotiatedSerializer = scheme.Codecs.WithoutConversion()
	if config.UserAgent == "" {
		config.UserAgent = rest.DefaultKubernetesUserAgent()
	}
	client, err := rest.RESTClientFor(config)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: the gateway-class mark's REST client: %w", err)
	}
	return client, nil
}
