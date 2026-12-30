package podperson

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// ErrManagedPodUnverified means Cipher could not establish the protected recipient's authority.
var ErrManagedPodUnverified = errors.New("the broker could not verify this managed pod, its launch identity, and current worker protection")

// ErrManagedPodProofRequired asks the authenticated recipient to present its current projected token.
var ErrManagedPodProofRequired = errors.New("the managed pod must present its current projected token")

// ResourcePin identifies the independently checked generation of an admission object.
type ResourcePin struct {
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Generation int64  `json:"generation"`
}

// ProtectionPin identifies a policy and its enforcing binding.
type ProtectionPin struct {
	Policy  ResourcePin `json:"policy"`
	Binding ResourcePin `json:"binding"`
}

// ManagedSettings scopes personal credential delivery to namespaces of one worker issuer.
type ManagedSettings struct {
	Namespaces                  []string        `json:"namespaces"`
	API                         string          `json:"api"`
	Audience                    string          `json:"audience"`
	NamePrefix                  string          `json:"name_prefix"`
	ClassAnnotation             string          `json:"class_annotation"`
	ClassValue                  string          `json:"class_value"`
	OwnerAnnotation             string          `json:"owner_annotation"`
	OwnerIssuer                 string          `json:"owner_issuer"`
	LauncherAnnotation          string          `json:"launcher_annotation"`
	SessionLabel                string          `json:"session_label"`
	Protection                  []ProtectionPin `json:"protection"`
	PlacementAnnotation         string          `json:"placement_annotation"`
	ManagerAPI                  string          `json:"manager_api"`
	ManagerNamespaces           []string        `json:"manager_namespaces"`
	WorkloadVersion             string          `json:"workload_api_version"`
	PlacementQueue              string          `json:"placement_queue"`
	PlacementOriginLabel        string          `json:"placement_origin_label"`
	PlacementOrigin             string          `json:"placement_origin"`
	PlacementWorkloadAnnotation string          `json:"placement_workload_annotation"`
	ManagerManagedBy            string          `json:"manager_managed_by"`
	PlacementWorker             string          `json:"placement_worker"`
}

// Placement binds the manager and workload incarnations that currently place a worker launch.
type Placement struct {
	API         string `json:"api"`
	SandboxUID  string `json:"sandbox_uid"`
	WorkloadUID string `json:"workload_uid"`
	Worker      string `json:"worker"`
}

// Recipient fixes one verified Pod, selected Workspace member, and parent incarnation.
type Recipient struct {
	Owner        string         `json:"owner"`
	WorkspaceID  string         `json:"workspace_id"`
	OwnerIssuer  string         `json:"owner_issuer"`
	OwnerSubject string         `json:"owner_subject"`
	Launcher     string         `json:"launcher"`
	Session      string         `json:"session"`
	Issuer       string         `json:"issuer"`
	Namespace    string         `json:"namespace"`
	Pod          string         `json:"pod"`
	PodUID       string         `json:"pod_uid"`
	Parent       OwnerReference `json:"parent"`
	WorkerAPI    string         `json:"worker_api"`
	Placement    Placement      `json:"placement"`
}

// ManagedWorker reads the live resources using the broker's existing read identity.
type ManagedWorker struct {
	Settings ManagedSettings
	Worker   *APIServer
	Manager  *APIServer
}

// Managed reports whether a verified identity falls in the managed personal delivery scope.
func (p *Persons) Managed(issuer, subject string) bool {
	return p != nil && slices.Contains(p.Workers[issuer].Settings.Namespaces, Namespace(subject))
}

// PersonOfPodForLogin keeps a managed launch binding with a personal launcher credential.
func (p *Persons) PersonOfPodForLogin(ctx context.Context, token string, claims identity.PodClaims) (string, *Recipient, error) {
	var recipient *Recipient
	person, err := p.personOfPod(ctx, token, claims, nil, nil, false, &recipient)
	return person, recipient, err
}

// ManagedRecipient verifies the projected token again and returns the current launch binding.
func (p *Persons) ManagedRecipient(ctx context.Context, token string, claims identity.PodClaims) (*Recipient, error) {
	if !p.Managed(claims.Issuer, claims.Subject) || token == "" {
		return nil, ErrManagedPodUnverified
	}
	_, recipient, err := p.PersonOfPodForLogin(ctx, token, claims)
	return recipient, err
}

func (m ManagedWorker) complete() bool {
	s := m.Settings
	return m.Worker != nil && s.Audience != "" && s.NamePrefix != "" && s.ClassAnnotation != "" && s.ClassValue != "" &&
		s.OwnerAnnotation != "" && s.LauncherAnnotation != "" && s.OwnerIssuer != "" &&
		s.SessionLabel != "" && len(s.Protection) == 3
}

func (p *Persons) managedOwner(s ManagedSettings, pod Pod, name string) (string, error) {
	session := pod.Labels[s.SessionLabel]
	if !sessionID(session) || len(name) > 62 || !namespacePattern.MatchString(name) {
		return "", ErrManagedPodUnverified
	}
	reservation, prefixed := strings.CutPrefix(name, s.NamePrefix)
	local, suffixed := strings.CutSuffix(reservation, "-"+strings.ReplaceAll(session, "-", ""))
	owner := local + "@" + p.Domain
	if !prefixed || !suffixed || len(local) > 24 || !namespacePattern.MatchString(local) || !policy.ValidPersonOwner(owner) {
		return "", ErrManagedPodUnverified
	}
	return owner, nil
}

func (p *Persons) verifyManaged(ctx context.Context, m ManagedWorker, claims identity.PodClaims, name string, pod Pod, person string) (*Recipient, error) {
	s := m.Settings
	launcher, session := pod.Annotations[s.LauncherAnnotation], pod.Labels[s.SessionLabel]
	if pod.Name != name || pod.Namespace != Namespace(claims.Subject) || pod.Deleting ||
		pod.Phase == "Failed" || pod.Phase == "Succeeded" ||
		!policy.ValidPersonOwner(launcher) || !strings.HasSuffix(launcher, "@"+p.Domain) ||
		!s.launchMatches(pod.Labels, pod.Annotations, person, launcher, session) {
		return nil, ErrManagedPodUnverified
	}
	parent := pod.controllerSandbox()
	if parent == nil || parent.Name != name {
		return nil, ErrManagedPodUnverified
	}
	box, err := m.Worker.Sandbox(ctx, pod.Namespace, parent.Name)
	if err != nil {
		return nil, managedReadError(err)
	}
	stamp := box.Annotations[s.PlacementAnnotation]
	if !sandboxMatches(box, pod.Namespace, *parent) || !s.sandboxLaunchMatches(box, person, launcher, session) {
		return nil, ErrManagedPodUnverified
	}
	directory, ok := p.Groups.(interface {
		MemberIdentity(group, login string) (id string, fresh bool)
		VerifyMemberIdentity(ctx context.Context, group, login, subject, workspaceID string) (ok bool, err error)
	})
	if !ok || p.LiveVerifiedSubject == nil || p.SubjectReplaced == nil {
		return nil, ErrManagedPodUnverified
	}
	id, fresh := directory.MemberIdentity(p.Rosters[pod.Namespace], person)
	if !fresh {
		return nil, ErrRosterUnavailable
	}
	ownerSubject, err := p.LiveVerifiedSubject(ctx, person, s.OwnerIssuer)
	if err != nil {
		return nil, err
	}
	if ownerSubject == "" || ownerSubject != id || strings.Trim(ownerSubject, "0123456789") != "" {
		return nil, ErrManagedPodUnverified
	}
	currentMember, err := directory.VerifyMemberIdentity(ctx, p.Rosters[pod.Namespace], person, ownerSubject, id)
	if err != nil {
		return nil, ErrRosterUnavailable
	}
	replaced, err := p.SubjectReplaced(ctx, person, s.OwnerIssuer, ownerSubject)
	if err != nil {
		return nil, err
	}
	if !currentMember || replaced {
		return nil, ErrManagedPodUnverified
	}
	recipient := &Recipient{Owner: person, WorkspaceID: id, OwnerIssuer: s.OwnerIssuer, OwnerSubject: ownerSubject, Launcher: launcher, Session: session,
		Issuer: claims.Issuer, Namespace: pod.Namespace, Pod: pod.Name, PodUID: pod.UID, Parent: *parent, WorkerAPI: m.Worker.URL}
	if stamp != "" || slices.Contains(s.ManagerNamespaces, pod.Namespace) {
		if s.PlacementOriginLabel == "" || s.PlacementOrigin == "" || s.PlacementWorkloadAnnotation == "" ||
			box.Labels[s.PlacementOriginLabel] != s.PlacementOrigin || box.Annotations[s.PlacementWorkloadAnnotation] != parent.Name {
			return nil, ErrManagedPodUnverified
		}
		recipient.Placement, err = m.verifyPlacement(ctx, *recipient, stamp)
		if err != nil {
			return nil, err
		}
	}
	if err := m.Worker.verifyProtection(ctx, s.Protection); err != nil {
		return nil, err
	}
	return recipient, nil
}

func (s ManagedSettings) launchMatches(labels, annotations map[string]string, owner, launcher, session string) bool {
	local, _, _ := strings.Cut(owner, "@")
	return annotations[s.OwnerAnnotation] == owner && labels[OwnerLabel] == local &&
		annotations[s.ClassAnnotation] == s.ClassValue && annotations[s.LauncherAnnotation] == launcher &&
		labels[s.SessionLabel] == session
}

func (s ManagedSettings) sandboxLaunchMatches(box Sandbox, owner, launcher, session string) bool {
	return s.launchMatches(box.Labels, box.Annotations, owner, launcher, session) &&
		s.launchMatches(box.TemplateLabels, box.TemplateAnnotations, owner, launcher, session)
}

func managedReadError(err error) error {
	if errors.Is(err, ErrPodNotFound) {
		return ErrManagedPodUnverified
	}
	return err
}

func (m ManagedWorker) verifyPlacement(ctx context.Context, recipient Recipient, stamp string) (Placement, error) {
	s := m.Settings
	if stamp == "" || m.Manager == nil || !slices.Contains(s.ManagerNamespaces, recipient.Namespace) ||
		s.PlacementQueue == "" || s.PlacementWorker == "" || s.WorkloadVersion == "" || s.ManagerManagedBy == "" {
		return Placement{}, ErrManagedPodUnverified
	}
	parent := recipient.Parent
	parent.UID = stamp
	box, err := m.Manager.Sandbox(ctx, recipient.Namespace, parent.Name)
	if err != nil {
		return Placement{}, managedReadError(err)
	}
	if !sandboxMatches(box, recipient.Namespace, parent) || box.ManagedBy != s.ManagerManagedBy ||
		!s.sandboxLaunchMatches(box, recipient.Owner, recipient.Launcher, recipient.Session) {
		return Placement{}, ErrManagedPodUnverified
	}
	var workload struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name            string            `json:"name"`
			Namespace       string            `json:"namespace"`
			UID             string            `json:"uid"`
			Deleting        *string           `json:"deletionTimestamp"`
			OwnerReferences []OwnerReference  `json:"ownerReferences"`
		} `json:"metadata"`
		Spec struct {
			QueueName string `json:"queueName"`
		} `json:"spec"`
		Status struct {
			ClusterName string `json:"clusterName"`
		} `json:"status"`
	}
	path := "/apis/" + s.WorkloadVersion + "/namespaces/" + url.PathEscape(recipient.Namespace) + "/workloads/" + url.PathEscape(parent.Name)
	if err := m.Manager.call(ctx, http.MethodGet, path, nil, "the managed placement workload", &workload); err != nil {
		return Placement{}, managedReadError(err)
	}
	controller := Pod{OwnerReferences: workload.Metadata.OwnerReferences}.controllerSandbox()
	if workload.APIVersion != s.WorkloadVersion || workload.Kind != "Workload" || workload.Metadata.Name != parent.Name ||
		workload.Metadata.Namespace != recipient.Namespace || workload.Metadata.UID == "" || workload.Metadata.Deleting != nil ||
		workload.Spec.QueueName != s.PlacementQueue || workload.Status.ClusterName != s.PlacementWorker || controller == nil || *controller != parent {
		return Placement{}, ErrManagedPodUnverified
	}
	return Placement{API: m.Manager.URL, SandboxUID: parent.UID, WorkloadUID: workload.Metadata.UID, Worker: s.PlacementWorker}, nil
}

func resourceName(name string) bool {
	return len(name) <= 253 && !slices.ContainsFunc(strings.Split(name, "."), func(part string) bool { return !namespacePattern.MatchString(part) })
}

func sandboxMatches(box Sandbox, namespace string, ref OwnerReference) bool {
	return box.APIVersion == ref.APIVersion && box.Kind == ref.Kind && box.Name == ref.Name &&
		box.Namespace == namespace && box.UID == ref.UID && !box.Deleting
}

const admissionAPI = "admissionregistration.k8s.io/v1"

type admissionObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name       string  `json:"name"`
		UID        string  `json:"uid"`
		Generation int64   `json:"generation"`
		Deleting   *string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		FailurePolicy     string   `json:"failurePolicy"`
		PolicyName        string   `json:"policyName"`
		ValidationActions []string `json:"validationActions"`
	} `json:"spec"`
}

func (a *APIServer) admission(ctx context.Context, resource, kind string, pin ResourcePin) (admissionObject, error) {
	var answer admissionObject
	if !resourceName(pin.Name) || pin.UID == "" || pin.Generation < 1 {
		return answer, ErrManagedPodUnverified
	}
	if err := a.call(ctx, http.MethodGet, "/apis/"+admissionAPI+"/"+resource+"/"+url.PathEscape(pin.Name), nil, "the managed worker admission configuration", &answer); err != nil {
		return answer, managedReadError(err)
	}
	if answer.Kind != kind || answer.APIVersion != admissionAPI || answer.Metadata.Name != pin.Name || answer.Metadata.UID != pin.UID ||
		answer.Metadata.Generation != pin.Generation || answer.Metadata.Deleting != nil {
		return answer, ErrManagedPodUnverified
	}
	return answer, nil
}

func (a *APIServer) verifyProtection(ctx context.Context, pins []ProtectionPin) error {
	policies, bindings := map[string]bool{}, map[string]bool{}
	for _, pin := range pins {
		if policies[pin.Policy.Name] || bindings[pin.Binding.Name] {
			return ErrManagedPodUnverified
		}
		policies[pin.Policy.Name], bindings[pin.Binding.Name] = true, true
		policy, err := a.admission(ctx, "validatingadmissionpolicies", "ValidatingAdmissionPolicy", pin.Policy)
		if err != nil {
			return err
		}
		binding, err := a.admission(ctx, "validatingadmissionpolicybindings", "ValidatingAdmissionPolicyBinding", pin.Binding)
		if err != nil {
			return err
		}
		if policy.Spec.FailurePolicy != "Fail" || binding.Spec.PolicyName != pin.Policy.Name || !slices.Contains(binding.Spec.ValidationActions, "Deny") {
			return ErrManagedPodUnverified
		}
	}
	return nil
}
