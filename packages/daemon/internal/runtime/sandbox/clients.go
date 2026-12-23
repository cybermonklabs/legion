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

// clientQPS and clientBurst are the rate the runtime's Kubernetes requests are paced at, sized for
// a few hundred roles: a restart has every live role's launcher say hello again, each costing a read
// of its launcher Secret (launcherCredential), beside the requests of the launches in flight.
// docs/kubernetes/the-daemons-kubernetes-request-rate.md, "The daemon's Kubernetes request rate", gives the arithmetic. A watch is never
// paced (client-go's Request.Watch).
const (
	clientQPS   = 50
	clientBurst = 100
)

// kubeClients are a dynamic and a typed client of one client configuration.
type kubeClients struct {
	dyn  dynamic.Interface
	kube kubernetes.Interface
}

// runtimeClients are the runtime's client sets: informers for its informers' lists and watches,
// requests for every other request it makes (clientConfigs), and marks, the REST client of the
// gateway-class mark's requests over the requests' configuration (markClient), which New hands
// the runtime where Options names none.
type runtimeClients struct {
	informers, requests kubeClients
	marks               rest.Interface
}

// clients are the runtime's client sets of rc (clientConfigs).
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

// clientConfigs are the runtime's two configurations of rc: the requests' (requestConfig), and the
// informers', which share the requests' limiter and have no timeout, since a timeout would end a
// watch.
func clientConfigs(rc *rest.Config) (informers, requests *rest.Config) {
	requests = requestConfig(rc)
	informers = rest.CopyConfig(requests)
	informers.Timeout = 0
	return informers, requests
}

// requestConfig is rc paced by a rate limiter of its own at clientQPS and clientBurst, each request
// bounded by apiTimeout. client-go waits on a client's limiter before it starts that client's
// timeout (rest/request.go, Request.request), so a request's wait to be let go is bounded by its
// caller's context alone, a launch's own deadline, and a launch the limiter holds back waits its
// turn rather than failing; the 30 s bound is the request's own once it is sent. Without a limiter
// in rc, each call makes one of its own: the runtime's two client sets share one (clientConfigs),
// and each boot check paces itself at the same rate (CheckInstalled, CensusLegacyIssueSandboxes).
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
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return kubeClients{}, fmt.Errorf("sandbox runtime: kubernetes client: %w", err)
	}
	return kubeClients{dyn: dyn, kube: kube}, nil
}

type rulesRetirementRequest struct{}

type rulesRetirementTransport struct{ http.RoundTripper }

func (t rulesRetirementTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(req)
	if res != nil && req.Context().Value(rulesRetirementRequest{}) != nil {
		// Admission warnings can quote template values. Drop them before client-go calls
		// its warning handler, only for this maintenance's GET and PATCH.
		res.Header.Del("Warning")
	}
	return res, err
}

// markClient is the REST client of the gateway-class mark's requests over rc: Sandboxes of
// sandboxGVR under /apis, sent as JSON and answered as a typed client reads an answer, a
// Kubernetes Status decoded into its error and any other body into a generic one at its code.
// Given the runtime's requests' configuration (requestConfig), it shares their limiter and their
// bound, so the boot's mark writes wait their turn among the boot's other requests. Every request
// of it is built with MaxRetries(0) (gateway_class.go): client-go would otherwise send a request
// answered 429, or 5xx with Retry-After, again up to ten times before its caller saw the answer
// (rest/request.go), and the write it sends again would carry a mark read before a change
// committed meanwhile.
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
