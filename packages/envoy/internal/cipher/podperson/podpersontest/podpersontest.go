// Package podpersontest is a stand-in of a person's pods' cluster, as podperson.Persons reads it:
// the tokens its API server accepts, each for one pod, and its pods with their labels. Cluster
// answers in process (podperson.Cluster); Serve answers over HTTP as the Kubernetes API server
// does, for a broker process a test starts.
package podpersontest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

// Cluster is the stand-in's state. Every method may be called from any goroutine.
type Cluster struct {
	mu sync.Mutex
	// tokens is each token the API server accepts, with the account and pod it names.
	tokens map[string]podperson.Review
	// pods is each pod by <namespace>/<name>.
	pods map[string]podperson.Pod
	down error
	// reviews and reads count the calls.
	reviews, reads int
}

// New answers a cluster that accepts no token and holds no pod.
func New() *Cluster {
	return &Cluster{tokens: map[string]podperson.Review{}, pods: map[string]podperson.Pod{}}
}

// AddPod makes the pod namespace/name of UID uid, running as the ServiceAccount subject, with
// labels, and makes the API server accept token as bound to it.
func (c *Cluster) AddPod(token, subject, namespace, name, uid string, labels map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens[token] = podperson.Review{Authenticated: true, Username: subject, PodName: name, PodUID: uid}
	held := make(map[string]string, len(labels))
	for key, value := range labels {
		held[key] = value
	}
	c.pods[namespace+"/"+name] = podperson.Pod{UID: uid, Labels: held}
}

// Owned is the labels of a pod whose owner label names local.
func Owned(local string) map[string]string {
	return map[string]string{podperson.OwnerLabel: local}
}

// DeletePod deletes the pod namespace/name, and the API server stops accepting every token bound
// to it, as it does for a deleted pod's bound tokens.
func (c *Cluster) DeletePod(namespace, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := c.pods[namespace+"/"+name].UID
	delete(c.pods, namespace+"/"+name)
	for token, review := range c.tokens {
		if review.PodUID == uid {
			delete(c.tokens, token)
		}
	}
}

// Label sets the label key of the pod namespace/name to value, or takes it off for "".
func (c *Cluster) Label(namespace, name, key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pod := c.pods[namespace+"/"+name]
	if value == "" {
		delete(pod.Labels, key)
		return
	}
	if pod.Labels == nil {
		pod.Labels = map[string]string{}
		c.pods[namespace+"/"+name] = pod
	}
	pod.Labels[key] = value
}

// Down makes every call fail with err, or answer again for nil.
func (c *Cluster) Down(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down = err
}

// Calls answers how many TokenReviews and pod reads the cluster answered or refused.
func (c *Cluster) Calls() (reviews, reads int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reviews, c.reads
}

// ReviewToken answers podperson.Cluster's TokenReview: an accepted token's account and pod, and
// no authentication for any other.
func (c *Cluster) ReviewToken(_ context.Context, token string, _ []string) (podperson.Review, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reviews++
	if c.down != nil {
		return podperson.Review{}, c.down
	}
	return c.tokens[token], nil
}

// Pod answers podperson.Cluster's pod read.
func (c *Cluster) Pod(_ context.Context, namespace, name string) (podperson.Pod, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.down != nil {
		return podperson.Pod{}, c.down
	}
	pod, ok := c.pods[namespace+"/"+name]
	if !ok {
		return podperson.Pod{}, podperson.ErrPodNotFound
	}
	labels := make(map[string]string, len(pod.Labels))
	for key, value := range pod.Labels {
		labels[key] = value
	}
	return podperson.Pod{UID: pod.UID, Labels: labels}, nil
}

// Serve answers the cluster over HTTP as the Kubernetes API server answers a create of
// authentication.k8s.io/v1 TokenReview and a get of a pod, each only with the bearer token bearer,
// and 401 otherwise; a cluster that is Down answers 503. It answers the server's URL.
func (c *Cluster) Serve(t *testing.T, bearer string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"kind":"Status","code":401,"reason":"Unauthorized"}`))
			return
		}
		c.mu.Lock()
		down := c.down
		c.mu.Unlock()
		if down != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews":
			var body struct {
				Spec struct {
					Token string `json:"token"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			review, _ := c.ReviewToken(r.Context(), body.Spec.Token, nil)
			status := map[string]any{"authenticated": review.Authenticated}
			if review.Authenticated {
				status["user"] = map[string]any{"username": review.Username, "extra": map[string][]string{
					"authentication.kubernetes.io/pod-name": {review.PodName},
					"authentication.kubernetes.io/pod-uid":  {review.PodUID},
				}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "status": status})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/"):
			namespace, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"), "/")
			name, ok := strings.CutPrefix(rest, "pods/")
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			pod, err := c.Pod(r.Context(), namespace, name)
			if errors.Is(err, podperson.ErrPodNotFound) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","code":404,"reason":"NotFound"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Pod", "metadata": map[string]any{"name": name, "namespace": namespace, "uid": pod.UID, "labels": pod.Labels}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}
