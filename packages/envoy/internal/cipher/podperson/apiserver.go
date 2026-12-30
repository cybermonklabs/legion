package podperson

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/redirects"
)

var Scopes = []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"}

const (
	answerLimit = 1 << 20
	sendLimit   = 5 * time.Second
)

const (
	extraPodName = "authentication.kubernetes.io/pod-name"
	extraPodUID  = "authentication.kubernetes.io/pod-uid"
)

type APIServer struct {
	URL    string
	HTTP   *http.Client
	Source oauth2.TokenSource
}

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

func (a *APIServer) Pod(ctx context.Context, namespace, name string) (Pod, error) {
	var answer struct {
		Kind     string `json:"kind"`
		Metadata struct {
			UID               string            `json:"uid"`
			Labels            map[string]string `json:"labels"`
			CreationTimestamp string            `json:"creationTimestamp"`
			OwnerReferences   []OwnerReference  `json:"ownerReferences"`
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

func (a *APIServer) call(ctx context.Context, method, path string, body []byte, who string, out any) error {
	bearer, err := a.Source.Token()
	if err != nil || bearer.AccessToken == "" {
		return fmt.Errorf("%w: the broker's account gave no token for %s", ErrClusterUnavailable, who)
	}
	if method != http.MethodGet {
		sending, stop := sendWithin(ctx, sendLimit)
		defer stop()
		if err := serviceends.Judge(sending); err != nil {
			return err
		}
		ctx = sending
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
		var status struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		}
		if len(payload) > answerLimit || json.Unmarshal(payload, &status) != nil || status.Kind != "Status" || status.Reason != "NotFound" {
			return fmt.Errorf("%w: %s answered 404 with no NotFound status, so the route itself may be missing", ErrClusterUnavailable, who)
		}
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

// sendWithin ends the context of one request where the request has not left whole within limit, and never while
// its answer is waited for. The HTTP client can send a request again by itself, so each connection it gets starts
// the wait anew, to the same end.
func sendWithin(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	late := func() { cancel(context.DeadlineExceeded) }
	end := time.Now().Add(limit)
	timer := time.AfterFunc(limit, late)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) {
				left := time.Until(end)
				if left <= 0 {
					late()
				}
				timer.Reset(left)
			},
			WroteRequest: func(sent httptrace.WroteRequestInfo) {
				if sent.Err == nil {
					timer.Stop()
				}
			},
		}), func() {
			timer.Stop()
			cancel(context.Canceled)
		}
}
