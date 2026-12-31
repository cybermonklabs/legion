package podperson

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// ErrManagedPodUnverified means Cipher could not establish the protected recipient's authority.
var ErrManagedPodUnverified = errors.New("the broker could not verify this managed pod, its launch identity, and current worker protection")

// ErrManagedPodProofRequired asks the authenticated recipient to present its current projected token.
var ErrManagedPodProofRequired = errors.New("the managed pod must present its current projected token")

// ErrManagedPodAdopted means the protected Pod or its Sandbox carries a warm-pool adoption mark, the
// Pod has an owner other than its one controller Sandbox, or the Sandbox has any owner. Such a
// launch chain is not the launcher's own, so it proves no owner.
var ErrManagedPodAdopted = fmt.Errorf("%w: the Pod or its Sandbox carries a warm-pool adoption mark or an extra owner reference", ErrManagedPodUnverified)

// ErrManagedPodUnprotected means the worker lacks a verification setting or a pinned admission
// protection, or the live protection does not match its pins.
var ErrManagedPodUnprotected = fmt.Errorf("%w: the worker's verification settings or pinned admission protection are absent or do not match", ErrManagedPodUnverified)

// ErrManagedPodImageChanged means a Pod another person launched no longer runs the container
// image digests its owner approved a human-tier grant for (Persons.LaunchImages), or no longer is
// the Pod or Sandbox the approval named.
var ErrManagedPodImageChanged = fmt.Errorf("%w: the Pod no longer runs the container images its owner approved", ErrManagedPodUnverified)

// ErrManagedPodNotRunning means Cipher cannot read an image digest for each container of a Pod
// another person launched: the Pod is not Running, or a container has no digest yet. Its owner
// approves a human-tier grant only for the digests of a running Pod.
var ErrManagedPodNotRunning = fmt.Errorf("%w: the Pod is not Running with an image digest for each container, so its owner cannot approve a human-tier secret for it yet", ErrManagedPodUnverified)

// adoptionMarks are the upstream agent-sandbox marks of a warm-pool or adopted Pod. The broker refuses
// them on a protected Pod, its Sandbox and the Sandbox's Pod template, as a label or an annotation.
// The controller's agents.x-k8s.io/sandbox-name-hash label is on every Pod and is not one of them.
var adoptionMarks = []string{"agents.x-k8s.io/pod-name", "agents.x-k8s.io/adoptable", "agents.x-k8s.io/warm-pool-sandbox"}

// adopted reports whether labels or annotations carry an adoption mark or the warm launch type.
func adopted(labels, annotations map[string]string) bool {
	for _, key := range adoptionMarks {
		if _, present := labels[key]; present {
			return true
		}
		if _, present := annotations[key]; present {
			return true
		}
	}
	return labels["agents.x-k8s.io/launch-type"] == "warm" || annotations["agents.x-k8s.io/launch-type"] == "warm"
}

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
	Namespaces                  []string             `json:"namespaces"`
	API                         string               `json:"api"`
	Audience                    string               `json:"audience"`
	NamePrefix                  string               `json:"name_prefix"`
	ClassAnnotation             string               `json:"class_annotation"`
	ClassValue                  string               `json:"class_value"`
	OwnerAnnotation             string               `json:"owner_annotation"`
	OwnerIssuer                 string               `json:"owner_issuer"`
	LauncherAnnotation          string               `json:"launcher_annotation"`
	SessionLabel                string               `json:"session_label"`
	Protection                  []ProtectionPin      `json:"protection"`
	PlacementAnnotation         string               `json:"placement_annotation"`
	ManagerAPI                  string               `json:"manager_api"`
	ManagerNamespaces           []string             `json:"manager_namespaces"`
	WorkloadVersion             string               `json:"workload_api_version"`
	PlacementQueue              string               `json:"placement_queue"`
	PlacementOriginLabel        string               `json:"placement_origin_label"`
	PlacementOrigin             string               `json:"placement_origin"`
	PlacementWorkloadAnnotation string               `json:"placement_workload_annotation"`
	ManagerManagedBy            string               `json:"manager_managed_by"`
	PlacementWorker             string               `json:"placement_worker"`
	Engineering                 *EngineeringSettings `json:"engineering_role,omitempty"`
	LegacyOwnerLabelCutover     *time.Time           `json:"legacy_owner_label_cutover,omitempty"`
	// LegacyOwnerLabelMode is LegacyOwnerLabelDeny (also when empty) or LegacyOwnerLabelWarn. In
	// the legacy window, deny admits an unmarked Pod by its owner label only when it was created
	// before the cutover; warn admits each unmarked Pod and records each admission as unproven
	// (Persons.UnprovenOwner). Both refuse every owner-label admission once the window closes.
	LegacyOwnerLabelMode string `json:"legacy_owner_label_mode,omitempty"`
}

// The values of ManagedSettings.LegacyOwnerLabelMode.
const (
	LegacyOwnerLabelDeny = "deny"
	LegacyOwnerLabelWarn = "warn"
)

// Placement binds the manager and workload incarnations that currently place a worker launch.
type Placement struct {
	API         string `json:"api"`
	SandboxUID  string `json:"sandbox_uid"`
	WorkloadUID string `json:"workload_uid"`
	Worker      string `json:"worker"`
}

// Recipient fixes one verified Pod, selected Workspace member, and parent incarnation.
type Recipient struct {
	Owner        string               `json:"owner"`
	WorkspaceID  string               `json:"workspace_id"`
	OwnerIssuer  string               `json:"owner_issuer"`
	OwnerSubject string               `json:"owner_subject"`
	Launcher     string               `json:"launcher"`
	Session      string               `json:"session"`
	Issuer       string               `json:"issuer"`
	Namespace    string               `json:"namespace"`
	Pod          string               `json:"pod"`
	PodUID       string               `json:"pod_uid"`
	Parent       OwnerReference       `json:"parent"`
	WorkerAPI    string               `json:"worker_api"`
	Placement    Placement            `json:"placement"`
	Engineering  EngineeringRecipient `json:"engineering,omitempty,omitzero"`
}

// IsEngineering reports whether the recipient binds an ordinary Engineering launch request.
func (r *Recipient) IsEngineering() bool {
	return r != nil && r.Engineering.Subject != ""
}

// Delegated reports whether another person launched the recipient's personal Pod for its owner.
// Only the owner then approves a human-tier grant for it, and the approval binds the Pod's
// container image digests (LaunchImages).
func (r *Recipient) Delegated() bool {
	return r != nil && !r.IsEngineering() && !strings.EqualFold(r.Launcher, r.Owner)
}

// LaunchImages reads the recipient's Pod with the worker's read identity and answers the image
// digest of each of its containers, as ContainerImage.String spells them, in order. It refuses a Pod
// that is not the recipient's own (ErrManagedPodUnverified), and one that is not Running or has a
// container with no digest (ErrManagedPodNotRunning).
func (p *Persons) LaunchImages(ctx context.Context, recipient *Recipient) ([]string, error) {
	if p == nil || recipient == nil {
		return nil, ErrManagedPodUnverified
	}
	worker := p.Workers[recipient.Issuer]
	if worker.Worker == nil || worker.Worker.URL != recipient.WorkerAPI {
		return nil, ErrManagedPodUnverified
	}
	pod, err := worker.Worker.Pod(ctx, recipient.Namespace, recipient.Pod)
	if err != nil {
		return nil, managedReadError(err)
	}
	if pod.UID != recipient.PodUID || pod.Deleting {
		return nil, ErrManagedPodUnverified
	}
	if pod.Phase != "Running" || len(pod.Images) == 0 {
		return nil, ErrManagedPodNotRunning
	}
	images := make([]string, len(pod.Images))
	for i, image := range pod.Images {
		if image.ImageID == "" {
			return nil, ErrManagedPodNotRunning
		}
		images[i] = image.String()
	}
	return images, nil
}

// ManagedWorker reads the live resources using the broker's existing read identity.
type ManagedWorker struct {
	Settings ManagedSettings
	Worker   *APIServer
	Manager  *APIServer
}

func (p *Persons) workerFor(issuer, subject string) (ManagedWorker, bool) {
	if p == nil {
		return ManagedWorker{}, false
	}
	worker := p.Workers[issuer]
	return worker, slices.Contains(worker.Settings.Namespaces, Namespace(subject))
}

// LegacyOwnerLabelWindow returns the live grace window for Central Engineering.
// Managing the original issuer closes legacy fallback even outside its managed namespaces.
func (p *Persons) LegacyOwnerLabelWindow(issuer, subject string) (cutover, until time.Time, scoped bool) {
	if p == nil {
		return time.Time{}, time.Time{}, false
	}
	worker, managedIssuer := p.Workers[issuer]
	namespace := Namespace(subject)
	managedNamespace := slices.Contains(worker.Settings.Namespaces, namespace)
	scoped = managedNamespace || (managedIssuer && issuer == p.Issuer)
	if !managedNamespace || issuer != p.Issuer || namespace != engineeringNamespace || worker.Settings.LegacyOwnerLabelCutover == nil {
		return time.Time{}, time.Time{}, scoped
	}
	cutover = *worker.Settings.LegacyOwnerLabelCutover
	until = cutover.Add(7 * 24 * time.Hour)
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	if !now().Before(until) {
		return time.Time{}, time.Time{}, true
	}
	return cutover, until, true
}

// LegacyOwnerLabelRetired reports whether a configured worker's legacy window is closed.
func (p *Persons) LegacyOwnerLabelRetired(issuer, subject string) bool {
	_, until, scoped := p.LegacyOwnerLabelWindow(issuer, subject)
	return scoped && until.IsZero()
}

// LegacyOwnerLabelWarns reports whether the worker of issuer and subject's namespace admits, by its
// owner label alone, a Pod created at or after its legacy cutover: warn mode (LegacyOwnerLabelWarn),
// with each admission recorded (UnprovenOwner). The admission of a Pod (personOfPod) and of its
// enrollment (enroll's legacyOwnerDeadline) both ask this, so they never disagree.
func (p *Persons) LegacyOwnerLabelWarns(issuer, subject string) bool {
	worker, scoped := p.workerFor(issuer, subject)
	return scoped && worker.Settings.LegacyOwnerLabelMode == LegacyOwnerLabelWarn && p.UnprovenOwner != nil
}

func (s ManagedSettings) protected(pod Pod, name string) bool {
	if s.NamePrefix != "" && strings.HasPrefix(name, s.NamePrefix) {
		return true
	}
	if parent := pod.controllerSandbox(); s.NamePrefix != "" && parent != nil && strings.HasPrefix(parent.Name, s.NamePrefix) {
		return true
	}
	for _, key := range []string{s.ClassAnnotation, s.OwnerAnnotation, s.LauncherAnnotation} {
		if _, present := pod.Annotations[key]; key != "" && present {
			return true
		}
	}
	return false
}

func (m ManagedWorker) reviewedPod(ctx context.Context, audiences []string, token string, claims identity.PodClaims) (Pod, string, error) {
	if m.Worker == nil || m.Settings.Audience == "" {
		return Pod{}, "", ErrManagedPodUnverified
	}
	if !m.complete() && m.Settings.Engineering == nil {
		return Pod{}, "", ErrManagedPodUnprotected
	}
	return reviewPod(ctx, m.Worker, audiences, token, claims, true)
}

func (p *Persons) markedPod(ctx context.Context, token string, claims identity.PodClaims) (ManagedWorker, Pod, string, error) {
	worker, configured := p.workerFor(claims.Issuer, claims.Subject)
	if !configured || claims.PodUID == "" {
		return ManagedWorker{}, Pod{}, "", nil
	}
	pod, name, err := worker.reviewedPod(ctx, p.Audiences, token, claims)
	if err != nil || (!worker.Settings.protected(pod, name) && !engineeringMarked(pod.Annotations)) {
		return ManagedWorker{}, Pod{}, "", err
	}
	return worker, pod, name, nil
}

// RequireOrdinaryPod refuses a protected Pod under a credential with no verified recipient.
func (p *Persons) RequireOrdinaryPod(ctx context.Context, token string, claims identity.PodClaims) error {
	_, _, name, err := p.markedPod(ctx, token, claims)
	if name != "" {
		return ErrManagedPodUnverified
	}
	return err
}

// ManagedRecipientForLogin checks a token-bound named login for a protected Pod.
func (p *Persons) ManagedRecipientForLogin(ctx context.Context, token string, claims identity.PodClaims) (*Recipient, error) {
	return p.managedRecipientForLogin(ctx, token, claims, nil)
}

func (p *Persons) managedRecipientForLogin(ctx context.Context, token string, claims identity.PodClaims, assignment *identity.SandboxAssignment) (*Recipient, error) {
	worker, pod, name, err := p.markedPod(ctx, token, claims)
	if err != nil || name == "" {
		return nil, err
	}
	if !slices.Contains(pod.review.Audiences, worker.Settings.Audience) {
		return nil, ErrManagedPodUnverified
	}
	if engineeringMarked(pod.Annotations) {
		return worker.verifyEngineering(ctx, claims, pod)
	}
	return p.managedRecipient(ctx, worker, claims, name, pod, assignment)
}

func (p *Persons) managedRecipient(ctx context.Context, worker ManagedWorker, claims identity.PodClaims, name string, pod Pod, assignment *identity.SandboxAssignment) (*Recipient, error) {
	if !worker.complete() {
		return nil, ErrManagedPodUnprotected
	}
	if reason := p.notRostered(claims.Issuer, claims.Subject, true); reason != "" {
		return nil, ErrManagedPodUnverified
	}
	person, err := p.managedOwner(worker.Settings, pod, name)
	if err != nil {
		return nil, err
	}
	if err := p.SnapshotForRecipient(claims.Issuer, claims.Subject, person, true).Err(); err != nil {
		return nil, err
	}
	return p.verifyManaged(ctx, worker, claims, name, pod, person, assignment)
}

// PersonOfPodForLogin keeps a managed launch binding with a personal launcher credential.
func (p *Persons) PersonOfPodForLogin(ctx context.Context, token string, claims identity.PodClaims) (string, *Recipient, error) {
	if _, scoped := p.workerFor(claims.Issuer, claims.Subject); !scoped {
		person, err := p.personOfPod(ctx, token, claims, nil, nil, nil)
		return person, nil, err
	}
	if claims.PodUID == "" {
		return "", nil, ErrNotBoundToPod
	}
	recipient, err := p.ManagedRecipientForLogin(ctx, token, claims)
	if err != nil {
		return "", nil, err
	}
	if recipient == nil {
		person, err := p.personOfPod(ctx, token, claims, nil, nil, nil)
		return person, nil, err
	}
	return recipient.Owner, recipient, nil
}

// ManagedRecipient verifies the projected token again and returns the current launch binding.
func (p *Persons) ManagedRecipient(ctx context.Context, token string, claims identity.PodClaims) (*Recipient, error) {
	recipient, _, err := p.ManagedRecipientAssignment(ctx, token, claims)
	return recipient, err
}

// ManagedRecipientAssignment also returns the session the watch recorded for a personal recipient's
// Sandbox. The launcher writes the recipient's session label; only this assignment is trusted.
func (p *Persons) ManagedRecipientAssignment(ctx context.Context, token string, claims identity.PodClaims) (*Recipient, identity.SandboxAssignment, error) {
	var assignment identity.SandboxAssignment
	if token == "" {
		return nil, assignment, ErrManagedPodUnverified
	}
	recipient, err := p.managedRecipientForLogin(ctx, token, claims, &assignment)
	if err == nil && recipient == nil {
		return nil, identity.SandboxAssignment{}, ErrManagedPodUnverified
	}
	return recipient, assignment, err
}

func (m ManagedWorker) complete() bool {
	return m.Worker != nil && len(m.Settings.MissingVerificationSettings()) == 0
}

// MissingVerificationSettings names, by their JSON keys, the settings a worker lacks to verify
// a protected Pod that is no Engineering launch.
func (s ManagedSettings) MissingVerificationSettings() []string {
	var missing []string
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"audience", s.Audience != ""},
		{"name_prefix", s.NamePrefix != ""},
		{"class_annotation", s.ClassAnnotation != ""},
		{"class_value", s.ClassValue != ""},
		{"owner_annotation", s.OwnerAnnotation != ""},
		{"owner_issuer", s.OwnerIssuer != ""},
		{"launcher_annotation", s.LauncherAnnotation != ""},
		{"session_label", s.SessionLabel != ""},
		{"protection with four policy and binding pins of distinct resource names, each with a uid and a generation of 1 or more", pinnedProtection(s.Protection)},
	} {
		if !field.set {
			missing = append(missing, field.name)
		}
	}
	return missing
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

func (p *Persons) verifyManaged(ctx context.Context, m ManagedWorker, claims identity.PodClaims, name string, pod Pod, person string, assignment *identity.SandboxAssignment) (*Recipient, error) {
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
	if len(pod.OwnerReferences) != 1 || adopted(pod.Labels, pod.Annotations) {
		return nil, ErrManagedPodAdopted
	}
	box, err := m.Worker.Sandbox(ctx, pod.Namespace, parent.Name)
	if err != nil {
		return nil, managedReadError(err)
	}
	if !sandboxMatches(box, pod.Namespace, *parent) || !s.sandboxLaunchMatches(box, person, launcher, session) {
		return nil, ErrManagedPodUnverified
	}
	if len(box.OwnerReferences) != 0 || adopted(box.Labels, box.Annotations) || adopted(box.TemplateLabels, box.TemplateAnnotations) {
		return nil, ErrManagedPodAdopted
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
	// The worker reserves placement marks for its copy of a manager Sandbox.
	// A placement-enabled namespace can also hold a direct launch. The reserved
	// marks identify a copy even when its placement settings are incomplete.
	stamp, hasStamp := box.Annotations[s.PlacementAnnotation]
	origin, hasOrigin := box.Labels[s.PlacementOriginLabel]
	workloadName, hasWorkload := box.Annotations[s.PlacementWorkloadAnnotation]
	_, hasReservedStamp := box.Annotations["agent-session/placement-manager-uid"]
	_, hasReservedOrigin := box.Labels["kueue.x-k8s.io/multikueue-origin"]
	_, hasReservedWorkload := box.Annotations["kueue.x-k8s.io/prebuilt-workload-name"]
	if hasStamp || hasOrigin || hasWorkload || hasReservedStamp || hasReservedOrigin || hasReservedWorkload {
		if s.PlacementAnnotation == "" || s.PlacementOriginLabel == "" || s.PlacementOrigin == "" || s.PlacementWorkloadAnnotation == "" ||
			stamp == "" || origin != s.PlacementOrigin || workloadName != parent.Name {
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
	if recorded := box.Annotations[RecordedSessionAnnotation]; assignment != nil && sessionID(recorded) &&
		pod.Annotations[podRecordedSessionAnnotation] == recorded {
		*assignment = identity.SandboxAssignment{UID: parent.UID, Session: recorded}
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
	if len(box.OwnerReferences) != 0 || adopted(box.Labels, box.Annotations) || adopted(box.TemplateLabels, box.TemplateAnnotations) {
		return Placement{}, ErrManagedPodAdopted
	}
	var workload struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name            string           `json:"name"`
			Namespace       string           `json:"namespace"`
			UID             string           `json:"uid"`
			Deleting        *string          `json:"deletionTimestamp"`
			OwnerReferences []OwnerReference `json:"ownerReferences"`
		} `json:"metadata"`
		Spec struct {
			QueueName string `json:"queueName"`
		} `json:"spec"`
		Status struct {
			ClusterName string `json:"clusterName"`
			Conditions  []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}
	path := "/apis/" + s.WorkloadVersion + "/namespaces/" + url.PathEscape(recipient.Namespace) + "/workloads/" + url.PathEscape(parent.Name)
	if err := m.Manager.call(ctx, http.MethodGet, path, nil, "the managed placement workload", &workload); err != nil {
		return Placement{}, managedReadError(err)
	}
	admitted := false
	for _, condition := range workload.Status.Conditions {
		if condition.Type == "Admitted" {
			admitted = condition.Status == "True"
			break
		}
	}
	controller := Pod{OwnerReferences: workload.Metadata.OwnerReferences}.controllerSandbox()
	if workload.APIVersion != s.WorkloadVersion || workload.Kind != "Workload" || workload.Metadata.Name != parent.Name ||
		workload.Metadata.Namespace != recipient.Namespace || workload.Metadata.UID == "" || workload.Metadata.Deleting != nil ||
		workload.Spec.QueueName != s.PlacementQueue || workload.Status.ClusterName != s.PlacementWorker || !admitted || controller == nil || *controller != parent {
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
	if err := a.call(ctx, http.MethodGet, "/apis/"+admissionAPI+"/"+resource+"/"+url.PathEscape(pin.Name), nil, "the managed worker admission configuration", &answer); err != nil {
		return answer, managedReadError(err)
	}
	if answer.Kind != kind || answer.APIVersion != admissionAPI || answer.Metadata.Name != pin.Name || answer.Metadata.UID != pin.UID ||
		answer.Metadata.Generation != pin.Generation || answer.Metadata.Deleting != nil {
		return answer, ErrManagedPodUnverified
	}
	return answer, nil
}

func pinnedProtection(pins []ProtectionPin) bool {
	if len(pins) != 4 {
		return false
	}
	policies, bindings := map[string]bool{}, map[string]bool{}
	for _, pin := range pins {
		if policies[pin.Policy.Name] || bindings[pin.Binding.Name] {
			return false
		}
		policies[pin.Policy.Name], bindings[pin.Binding.Name] = true, true
		for _, resource := range []ResourcePin{pin.Policy, pin.Binding} {
			if !resourceName(resource.Name) || resource.UID == "" || resource.Generation < 1 {
				return false
			}
		}
	}
	return true
}

func (a *APIServer) verifyProtection(ctx context.Context, pins []ProtectionPin) error {
	if !pinnedProtection(pins) {
		return ErrManagedPodUnprotected
	}
	for _, pin := range pins {
		policy, err := a.admission(ctx, "validatingadmissionpolicies", "ValidatingAdmissionPolicy", pin.Policy)
		if err != nil {
			return err
		}
		binding, err := a.admission(ctx, "validatingadmissionpolicybindings", "ValidatingAdmissionPolicyBinding", pin.Binding)
		if err != nil {
			return err
		}
		if policy.Spec.FailurePolicy != "Fail" || binding.Spec.PolicyName != pin.Policy.Name || !slices.Contains(binding.Spec.ValidationActions, "Deny") {
			return ErrManagedPodUnprotected
		}
	}
	return nil
}
