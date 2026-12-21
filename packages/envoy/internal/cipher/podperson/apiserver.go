package podperson

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/redirects"
)

// Scopes are the OAuth scopes of the token the broker reads the cluster with: cloud-platform,
// which GKE's IAM check of container.clusters.connect takes, and userinfo.email, without which GKE
// names a Google service account by its numeric id rather than its email, so RBAC bound to the
// account's email (the deployment's grants) would admit nothing.
var Scopes = []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"}

// answerLimit is the most of an answer a call reads: a TokenReview or a pod is a few kilobytes.
const answerLimit = 1 << 20

// The extra keys of a TokenReview's user that name the pod a bound ServiceAccount token is bound
// to, as the API server's ServiceAccount authenticator writes them.
const (
	extraPodName = "authentication.kubernetes.io/pod-name"
	extraPodUID  = "authentication.kubernetes.io/pod-uid"
)

// APIServer is the person pods' cluster's API server (BROKER_PERSON_POD_API), which the broker
// reads with Source's token: a create of authentication.k8s.io/v1 TokenReview, and a get of a pod.
// URL is the server's base URL, with no path. HTTP is the client, which follows no redirect,
// since each request carries the broker's token.
type APIServer struct {
	URL    string
	HTTP   *http.Client
	Source oauth2.TokenSource
}

// ReviewToken creates a TokenReview of token for audiences and answers what it says. The review is
// authenticated only where its status.audiences holds one of audiences, the check the TokenReview
// API asks of a client that sets spec.audiences: an authenticated review with no status.audiences
// says only that the token is valid for the API server's own audience, as a server without
// audience support answers. Such a review, and one naming only other audiences, is read as not
// authenticated, so PersonOfPod refuses the pod as gone. Failing closed costs a supported cluster
// nothing: kube-apiserver 1.36, asked with spec.audiences, answers an authenticated review with
// the token's audiences among those asked in status.audiences, and refuses a token of none of them.
func (a *APIServer) ReviewToken(ctx context.Context, token string, audiences []string) (Review, error) {
	body, err := json.Marshal(map[string]any{
		"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview",
		"spec": map[string]any{"token": token, "audiences": audiences},
	})
	if err != nil {
		return Review{}, err
	}
	var answer struct {
		Kind   string `json:"kind"`
		Status struct {
			Authenticated bool     `json:"authenticated"`
			Audiences     []string `json:"audiences"`
			User          struct {
				Username string              `json:"username"`
				Extra    map[string][]string `json:"extra"`
			} `json:"user"`
		} `json:"status"`
	}
	if err := a.call(ctx, http.MethodPost, "/apis/authentication.k8s.io/v1/tokenreviews", body, "the TokenReview", &answer); err != nil {
		return Review{}, err
	}
	if answer.Kind != "TokenReview" {
		return Review{}, fmt.Errorf("%w: the TokenReview answered no TokenReview", ErrClusterUnavailable)
	}
	first := func(key string) string {
		if values := answer.Status.User.Extra[key]; len(values) == 1 {
			return values[0]
		}
		return ""
	}
	forAudiences := slices.ContainsFunc(answer.Status.Audiences, func(audience string) bool { return slices.Contains(audiences, audience) })
	return Review{
		Authenticated: answer.Status.Authenticated && forAudiences, Username: answer.Status.User.Username,
		PodName: first(extraPodName), PodUID: first(extraPodUID),
	}, nil
}

// Pod reads the named Pod's metadata. ErrPodNotFound means the API server holds no such Pod.
func (a *APIServer) Pod(ctx context.Context, namespace, name string) (Pod, error) {
	var answer struct {
		Kind     string `json:"kind"`
		Metadata struct {
			UID               string            `json:"uid"`
			Labels            map[string]string `json:"labels"`
			CreationTimestamp string            `json:"creationTimestamp"`
			OwnerReferences   []podOwner        `json:"ownerReferences"`
		} `json:"metadata"`
	}
	who := "the read of the pod " + namespace + "/" + name
	if err := a.call(ctx, http.MethodGet, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/pods/"+url.PathEscape(name), nil, who, &answer); err != nil {
		return Pod{}, err
	}
	if answer.Kind != "Pod" {
		return Pod{}, fmt.Errorf("%w: %s answered no Pod", ErrClusterUnavailable, who)
	}
	return Pod{
		UID: answer.Metadata.UID, Labels: answer.Metadata.Labels,
		CreationTimestamp: answer.Metadata.CreationTimestamp, OwnerReferences: answer.Metadata.OwnerReferences,
	}, nil
}

// Sandbox reads the named Sandbox's identity and annotations. ErrPodNotFound means the API server
// holds no such Sandbox. The broker's account needs get on sandboxes of SandboxAPIVersion in each
// namespace whose cutoff is set.
func (a *APIServer) Sandbox(ctx context.Context, namespace, name string) (Sandbox, error) {
	var answer struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name              string            `json:"name"`
			Namespace         string            `json:"namespace"`
			UID               string            `json:"uid"`
			DeletionTimestamp *string           `json:"deletionTimestamp"`
			Annotations       map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	who := "the read of the Sandbox " + namespace + "/" + name
	if err := a.call(ctx, http.MethodGet, "/apis/"+SandboxAPIVersion+"/namespaces/"+url.PathEscape(namespace)+"/sandboxes/"+url.PathEscape(name), nil, who, &answer); err != nil {
		return Sandbox{}, err
	}
	return Sandbox{
		APIVersion: answer.APIVersion, Kind: answer.Kind,
		Name: answer.Metadata.Name, Namespace: answer.Metadata.Namespace, UID: answer.Metadata.UID,
		Deleting: answer.Metadata.DeletionTimestamp != nil, Annotations: answer.Metadata.Annotations,
	}, nil
}

// call sends a request of the broker's account and reads a 2xx answer into out. A 404 is
// ErrPodNotFound; every other failure is ErrClusterUnavailable naming who and the status, and
// never a token: a failed call is named by its class alone (secrets.TransportFailure), and no body
// is quoted.
func (a *APIServer) call(ctx context.Context, method, path string, body []byte, who string, out any) error {
	bearer, err := a.Source.Token()
	if err != nil || bearer.AccessToken == "" {
		return fmt.Errorf("%w: the broker's account gave no token for %s", ErrClusterUnavailable, who)
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(a.URL, "/")+path, reader)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrClusterUnavailable, who, err)
	}
	bearer.SetAuthHeader(request)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := redirects.Refused(a.HTTP).Do(request)
	if err != nil {
		return fmt.Errorf("%w: %s %s", ErrClusterUnavailable, who, secrets.TransportFailure(ctx, err))
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, answerLimit+1))
	switch {
	case err != nil:
		return fmt.Errorf("%w: %s %s", ErrClusterUnavailable, who, secrets.TransportFailure(ctx, err))
	case response.StatusCode == http.StatusNotFound && method == http.MethodGet:
		return ErrPodNotFound
	case response.StatusCode < 200 || response.StatusCode > 299:
		return fmt.Errorf("%w: %s answered %d", ErrClusterUnavailable, who, response.StatusCode)
	case len(payload) > answerLimit:
		return fmt.Errorf("%w: %s answered more than %d bytes", ErrClusterUnavailable, who, answerLimit)
	}
	if json.Unmarshal(payload, out) != nil {
		return fmt.Errorf("%w: %s answered no JSON object", ErrClusterUnavailable, who)
	}
	return nil
}
