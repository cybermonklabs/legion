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

var Scopes = []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"}

const answerLimit = 1 << 20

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
				UID      string              `json:"uid"`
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
	reviewed := slices.DeleteFunc(answer.Status.Audiences, func(audience string) bool {
		return !slices.Contains(audiences, audience)
	})
	return Review{
		Authenticated: answer.Status.Authenticated && len(reviewed) != 0, Username: answer.Status.User.Username,
		UserUID: answer.Status.User.UID, Audiences: reviewed, PodName: first(extraPodName), PodUID: first(extraPodUID),
	}, nil
}

func (a *APIServer) Pod(ctx context.Context, namespace, name string) (Pod, error) {
	var answer struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name              string            `json:"name"`
			Namespace         string            `json:"namespace"`
			DeletionTimestamp *string           `json:"deletionTimestamp"`
			UID               string            `json:"uid"`
			Labels            map[string]string `json:"labels"`
			Annotations       map[string]string `json:"annotations"`
			CreationTimestamp string            `json:"creationTimestamp"`
			OwnerReferences   []OwnerReference  `json:"ownerReferences"`
		} `json:"metadata"`
		Spec   podContainers `json:"spec"`
		Status struct {
			Phase string `json:"phase"`
			podStatuses
		} `json:"status"`
	}
	who := "the read of the pod " + namespace + "/" + name
	if err := a.call(ctx, http.MethodGet, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/pods/"+url.PathEscape(name), nil, who, &answer); err != nil {
		return Pod{}, err
	}
	if answer.Kind != "Pod" {
		return Pod{}, fmt.Errorf("%w: %s answered no Pod", ErrClusterUnavailable, who)
	}
	return Pod{
		Name: answer.Metadata.Name, Namespace: answer.Metadata.Namespace,
		Deleting: answer.Metadata.DeletionTimestamp != nil, Phase: answer.Status.Phase,
		UID: answer.Metadata.UID, Labels: answer.Metadata.Labels,
		Annotations:       answer.Metadata.Annotations,
		CreationTimestamp: answer.Metadata.CreationTimestamp, OwnerReferences: answer.Metadata.OwnerReferences,
		Images: containerImages(answer.Spec, answer.Status.podStatuses),
	}, nil
}

// podContainers is the containers of a Pod's spec, by name: each container, init container and
// ephemeral container the Pod runs or will run.
type podContainers struct {
	Containers          []namedContainer `json:"containers"`
	InitContainers      []namedContainer `json:"initContainers"`
	EphemeralContainers []namedContainer `json:"ephemeralContainers"`
}

type namedContainer struct {
	Name string `json:"name"`
}

// podStatuses is the container statuses of a Pod's status, each with the image digest the kubelet
// reports for the container it started (imageID).
type podStatuses struct {
	ContainerStatuses          []containerStatus `json:"containerStatuses"`
	InitContainerStatuses      []containerStatus `json:"initContainerStatuses"`
	EphemeralContainerStatuses []containerStatus `json:"ephemeralContainerStatuses"`
}

type containerStatus struct {
	Name    string `json:"name"`
	ImageID string `json:"imageID"`
}

// containerImages is each container the spec names, and each one only a status names, with the
// image digest its status reports ("" for one with no status or no digest yet), ordered by kind
// and name. It is nil for a Pod that names no container.
func containerImages(spec podContainers, status podStatuses) []ContainerImage {
	var images []ContainerImage
	for _, kind := range []struct {
		kind     string
		names    []namedContainer
		statuses []containerStatus
	}{
		{ContainerKindApp, spec.Containers, status.ContainerStatuses},
		{ContainerKindInit, spec.InitContainers, status.InitContainerStatuses},
		{ContainerKindEphemeral, spec.EphemeralContainers, status.EphemeralContainerStatuses},
	} {
		digests := map[string]string{}
		for _, s := range kind.statuses {
			digests[s.Name] = s.ImageID
		}
		for _, c := range kind.names {
			if _, seen := digests[c.Name]; !seen {
				digests[c.Name] = ""
			}
		}
		for name, digest := range digests {
			images = append(images, ContainerImage{Kind: kind.kind, Name: name, ImageID: digest})
		}
	}
	slices.SortFunc(images, func(a, b ContainerImage) int { return strings.Compare(a.String(), b.String()) })
	return images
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
			Labels            map[string]string `json:"labels"`
			OwnerReferences   []OwnerReference  `json:"ownerReferences"`
		} `json:"metadata"`
		Spec struct {
			ManagedBy   string `json:"managedBy"`
			PodTemplate struct {
				Metadata struct {
					Labels      map[string]string `json:"labels"`
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			} `json:"podTemplate"`
		} `json:"spec"`
	}
	who := "the read of the Sandbox " + namespace + "/" + name
	if err := a.call(ctx, http.MethodGet, "/apis/"+SandboxAPIVersion+"/namespaces/"+url.PathEscape(namespace)+"/sandboxes/"+url.PathEscape(name), nil, who, &answer); err != nil {
		return Sandbox{}, err
	}
	return Sandbox{
		APIVersion: answer.APIVersion, Kind: answer.Kind,
		Name: answer.Metadata.Name, Namespace: answer.Metadata.Namespace, UID: answer.Metadata.UID,
		Deleting: answer.Metadata.DeletionTimestamp != nil, Annotations: answer.Metadata.Annotations,
		Labels: answer.Metadata.Labels, ManagedBy: answer.Spec.ManagedBy,
		OwnerReferences: answer.Metadata.OwnerReferences,
		TemplateLabels:  answer.Spec.PodTemplate.Metadata.Labels, TemplateAnnotations: answer.Spec.PodTemplate.Metadata.Annotations,
	}, nil
}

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
