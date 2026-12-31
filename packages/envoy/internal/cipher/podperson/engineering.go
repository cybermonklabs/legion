package podperson

import (
	"context"
	"net/http"
	"net/url"
	"regexp"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	// EngineeringLoginService is the broker's recorded service for a verified Engineering Pod.
	EngineeringLoginService = "engineering-role"
	// EngineeringCheckout is the GitHub profile made available to that service.
	EngineeringCheckout = "GITHUB_READ"

	engineeringNamespace   = "engineering"
	engineeringRequestKind = "EngineeringLaunch"
	engineeringMode        = "agent-session/launch-mode"
	engineeringRequest     = "agent-session/launch-request"
	engineeringRequestUID  = "agent-session/launch-request-uid"
	engineeringGeneration  = "agent-session/launch-generation"
	engineeringRecorded    = "agent-session/recorded-session"

	podRecordedSessionAnnotation = "agent-session/omp-session"
)

var engineeringGenerationPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

// EngineeringSettings names the release and API read by the configured Engineering worker.
type EngineeringSettings struct {
	LaunchAPI         string `json:"launch_api"`
	ReleaseConfig     string `json:"release_config_map"`
	ExchangeAudience  string `json:"exchange_audience"`
	ServiceAccountUID string `json:"service_account_uid"`
}

// EngineeringRecipient records the accepted request and release behind an ordinary role Pod.
type EngineeringRecipient struct {
	Subject           string         `json:"subject"`
	ServiceAccountUID string         `json:"service_account_uid"`
	Request           OwnerReference `json:"request"`
	Generation        string         `json:"generation"`
	WorkloadID        string         `json:"workload_id"`
}

// ManagedForExchange verifies the class and assignment before a listed account can trade. A Pod
// whose recipient differs from the one a live enrollment of it holds (Persons.HeldRecipients) is
// refused ErrManagedPodUnverified, as Renew refuses it, so an exchange never acts for a recipient
// the enrollment did not bind.
func (p *Persons) ManagedForExchange(ctx context.Context, token string, claims identity.PodClaims, audience string) (string, identity.SandboxAssignment, error) {
	worker, configured := p.workerFor(claims.Issuer, claims.Subject)
	if !configured {
		return "", identity.SandboxAssignment{}, nil
	}
	if worker.Worker == nil {
		return "", identity.SandboxAssignment{}, ErrManagedPodUnverified
	}
	pod, name, err := reviewPod(ctx, worker.Worker, []string{audience}, token, claims, true)
	if err != nil {
		return "", identity.SandboxAssignment{}, err
	}
	var recipient *Recipient
	var assignment identity.SandboxAssignment
	switch {
	case engineeringMarked(pod.Annotations):
		if settings := worker.Settings.Engineering; settings == nil || settings.ExchangeAudience != audience {
			return "", identity.SandboxAssignment{}, ErrManagedPodUnverified
		}
		recipient, err = worker.verifyEngineering(ctx, claims, pod)
	case worker.Settings.protected(pod, name):
		recipient, err = p.managedRecipient(ctx, worker, claims, name, pod, &assignment)
	default:
		return "", identity.SandboxAssignment{}, nil
	}
	if err != nil {
		return "", identity.SandboxAssignment{}, err
	}
	if p.HeldRecipients != nil {
		held, err := p.HeldRecipients(ctx, claims)
		if err != nil {
			return "", identity.SandboxAssignment{}, err
		}
		for _, h := range held {
			if h == nil || *h != *recipient {
				return "", identity.SandboxAssignment{}, ErrManagedPodUnverified
			}
		}
	}
	if recipient.IsEngineering() {
		assignment = identity.SandboxAssignment{UID: recipient.Parent.UID, Session: recipient.Session}
	}
	return recipient.Owner, assignment, nil
}

func engineeringMarked(annotations map[string]string) bool {
	for _, key := range []string{engineeringMode, engineeringRequest, engineeringRequestUID, engineeringGeneration} {
		if _, present := annotations[key]; present {
			return true
		}
	}
	return false
}

func matchesEngineering(annotations map[string]string, ref OwnerReference, generation string) bool {
	return annotations[engineeringMode] == EngineeringLoginService && annotations[engineeringRequest] == ref.Name &&
		annotations[engineeringRequestUID] == ref.UID && annotations[engineeringGeneration] == generation
}

func (m ManagedWorker) verifyEngineering(ctx context.Context, claims identity.PodClaims, pod Pod) (*Recipient, error) {
	settings := m.Settings.Engineering
	if settings == nil || claims.Subject != oauthwire.AccountSubjectPrefix+engineeringNamespace+":"+SessionAccount ||
		settings.ServiceAccountUID == "" || pod.review.UserUID != settings.ServiceAccountUID ||
		pod.Deleting || (pod.Phase != "Pending" && pod.Phase != "Running") || m.Settings.protected(pod, pod.Name) {
		return nil, ErrManagedPodUnverified
	}
	if _, owned := pod.Labels[OwnerLabel]; owned {
		return nil, ErrManagedPodUnverified
	}
	parent := pod.controllerSandbox()
	recorded, generation := pod.Annotations[podRecordedSessionAnnotation], pod.Annotations[engineeringGeneration]
	if parent == nil || parent.Name != pod.Name || !sessionID(recorded) || !engineeringGenerationPattern.MatchString(generation) {
		return nil, ErrManagedPodUnverified
	}
	box, err := m.Worker.Sandbox(ctx, pod.Namespace, parent.Name)
	if err != nil {
		return nil, managedReadError(err)
	}
	request := controllerOwner(box.OwnerReferences)
	if !sandboxMatches(box, pod.Namespace, *parent) || request == nil || request.APIVersion != settings.LaunchAPI ||
		request.Kind != engineeringRequestKind || !sessionID(request.Name) || !sessionID(request.UID) ||
		!matchesEngineering(pod.Annotations, *request, generation) || !matchesEngineering(box.Annotations, *request, generation) ||
		!matchesEngineering(box.TemplateAnnotations, *request, generation) || box.Annotations[engineeringRecorded] != recorded {
		return nil, ErrManagedPodUnverified
	}
	workload, err := m.Worker.engineeringRequest(ctx, settings.LaunchAPI, *request, pod, box, generation, recorded)
	if err != nil {
		return nil, err
	}
	if err := m.Worker.engineeringRelease(ctx, settings.ReleaseConfig, generation); err != nil {
		return nil, err
	}
	return &Recipient{
		Session: recorded, Issuer: claims.Issuer, Namespace: pod.Namespace, Pod: pod.Name, PodUID: pod.UID,
		Parent: *parent, WorkerAPI: m.Worker.URL,
		Engineering: EngineeringRecipient{
			Subject: claims.Subject, ServiceAccountUID: pod.review.UserUID, Request: *request,
			Generation: generation, WorkloadID: workload,
		},
	}, nil
}

func (a *APIServer) engineeringRequest(ctx context.Context, api string, ref OwnerReference, pod Pod, box Sandbox, generation, recorded string) (string, error) {
	var answer struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string  `json:"name"`
			Namespace string  `json:"namespace"`
			UID       string  `json:"uid"`
			Deleting  *string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Spec struct {
			Generation string `json:"generation"`
		} `json:"spec"`
		Status struct {
			State      string `json:"state"`
			WorkloadID string `json:"workloadId"`
			SandboxUID string `json:"sandboxUid"`
			PodUID     string `json:"podUid"`
			RecordedID string `json:"recordedId"`
		} `json:"status"`
	}
	path := "/apis/" + api + "/namespaces/" + engineeringNamespace + "/engineeringlaunches/" + url.PathEscape(ref.Name)
	if err := a.call(ctx, http.MethodGet, path, nil, "the Engineering launch request", &answer); err != nil {
		return "", managedReadError(err)
	}
	held := answer.Status
	if answer.APIVersion != api || answer.Kind != engineeringRequestKind || answer.Metadata.Name != ref.Name ||
		answer.Metadata.Namespace != engineeringNamespace || answer.Metadata.UID != ref.UID || answer.Metadata.Deleting != nil ||
		answer.Spec.Generation != generation || (held.State != "Pending" && held.State != "Ready") ||
		!sessionID(held.WorkloadID) || box.Name != "agent-session-"+held.WorkloadID || held.SandboxUID != box.UID || held.PodUID != pod.UID ||
		(held.RecordedID != "" && held.RecordedID != recorded) || (held.State == "Ready" && held.RecordedID == "") {
		return "", ErrManagedPodUnverified
	}
	return held.WorkloadID, nil
}

func (a *APIServer) engineeringRelease(ctx context.Context, name, generation string) error {
	var answer struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string  `json:"name"`
			Namespace string  `json:"namespace"`
			UID       string  `json:"uid"`
			Deleting  *string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Data map[string]string `json:"data"`
	}
	path := "/api/v1/namespaces/" + engineeringNamespace + "/configmaps/" + url.PathEscape(name)
	if err := a.call(ctx, http.MethodGet, path, nil, "the Engineering launch generation", &answer); err != nil {
		return managedReadError(err)
	}
	if answer.APIVersion != "v1" || answer.Kind != "ConfigMap" || answer.Metadata.Name != name ||
		answer.Metadata.Namespace != engineeringNamespace || answer.Metadata.UID == "" || answer.Metadata.Deleting != nil || answer.Data["generation"] != generation {
		return ErrManagedPodUnverified
	}
	return nil
}
