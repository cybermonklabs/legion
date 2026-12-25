package podpersontest

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

type Cluster struct {
	mu             sync.Mutex
	tokens         map[string]token
	pods           map[string]podperson.Pod
	sandboxes      map[string]podperson.Sandbox
	sandboxDelay   time.Duration
	down           error
	reviews, reads int
}

type token struct {
	review    podperson.Review
	audiences []string
}

func New() *Cluster {
	return &Cluster{tokens: map[string]token{}, pods: map[string]podperson.Pod{}, sandboxes: map[string]podperson.Sandbox{}}
}

func (c *Cluster) AddPod(raw, subject, namespace, name, uid string, labels map[string]string, audiences ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens[raw] = token{review: podperson.Review{Authenticated: true, Username: subject, PodName: name, PodUID: uid}, audiences: slices.Clone(audiences)}
	held := make(map[string]string, len(labels))
	for key, value := range labels {
		held[key] = value
	}
	c.pods[namespace+"/"+name] = podperson.Pod{UID: uid, Labels: held}
}

// AddSandboxPod is AddPod for a pod created at created whose controller is box, a Sandbox in the
// same namespace, which Sandbox then answers.
func (c *Cluster) AddSandboxPod(raw, subject, namespace, name, uid string, labels map[string]string, created time.Time, box podperson.Sandbox, audiences ...string) {
	c.AddPod(raw, subject, namespace, name, uid, labels, audiences...)
	c.mu.Lock()
	defer c.mu.Unlock()
	pod := c.pods[namespace+"/"+name]
	pod.CreationTimestamp = created.UTC().Format(time.RFC3339)
	pod.OwnerReferences = []podperson.PodOwner{{APIVersion: box.APIVersion, Kind: box.Kind, Name: box.Name, UID: box.UID, Controller: true}}
	c.pods[namespace+"/"+name] = pod
	box.Namespace = namespace
	c.sandboxes[namespace+"/"+box.Name] = box
}

// Annotate sets the annotation key of the Sandbox namespace/name to value, and removes it for "".
func (c *Cluster) Annotate(namespace, name, key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	box := c.sandboxes[namespace+"/"+name]
	box.Annotations = maps.Clone(box.Annotations)
	if box.Annotations == nil {
		box.Annotations = map[string]string{}
	}
	if value == "" {
		delete(box.Annotations, key)
	} else {
		box.Annotations[key] = value
	}
	c.sandboxes[namespace+"/"+name] = box
}

// SlowSandboxes makes each Sandbox read answer after delay, or with its context's error once that
// ends first.
func (c *Cluster) SlowSandboxes(delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sandboxDelay = delay
}

func Owned(local string) map[string]string {
	return map[string]string{podperson.OwnerLabel: local}
}

func (c *Cluster) DeletePod(namespace, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	uid := c.pods[namespace+"/"+name].UID
	delete(c.pods, namespace+"/"+name)
	for raw, held := range c.tokens {
		if held.review.PodUID == uid {
			delete(c.tokens, raw)
		}
	}
}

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

func (c *Cluster) Down(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down = err
}

func (c *Cluster) Calls() (reviews, reads int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reviews, c.reads
}

func (c *Cluster) ReviewToken(ctx context.Context, raw string, audiences []string) (podperson.Review, error) {
	review, _, err := c.review(ctx, raw, audiences)
	return review, err
}

func (c *Cluster) review(_ context.Context, raw string, audiences []string) (podperson.Review, []string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reviews++
	if c.down != nil {
		return podperson.Review{}, nil, c.down
	}
	held, ok := c.tokens[raw]
	if !ok {
		return podperson.Review{}, nil, nil
	}
	var matched []string
	for _, audience := range audiences {
		if slices.Contains(held.audiences, audience) {
			matched = append(matched, audience)
		}
	}
	if len(matched) == 0 {
		return podperson.Review{}, nil, nil
	}
	return held.review, matched, nil
}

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
	return podperson.Pod{UID: pod.UID, Labels: labels, CreationTimestamp: pod.CreationTimestamp, OwnerReferences: slices.Clone(pod.OwnerReferences)}, nil
}

func (c *Cluster) Sandbox(ctx context.Context, namespace, name string) (podperson.Sandbox, error) {
	c.mu.Lock()
	delay := c.sandboxDelay
	c.mu.Unlock()
	if delay > 0 {
		select {
		case <-ctx.Done():
			return podperson.Sandbox{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down != nil {
		return podperson.Sandbox{}, c.down
	}
	box, ok := c.sandboxes[namespace+"/"+name]
	if !ok {
		return podperson.Sandbox{}, podperson.ErrPodNotFound
	}
	box.Annotations = maps.Clone(box.Annotations)
	return box, nil
}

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
					Token     string   `json:"token"`
					Audiences []string `json:"audiences"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			review, audiences, _ := c.review(r.Context(), body.Spec.Token, body.Spec.Audiences)
			status := map[string]any{"authenticated": review.Authenticated}
			if review.Authenticated {
				status["audiences"] = audiences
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
