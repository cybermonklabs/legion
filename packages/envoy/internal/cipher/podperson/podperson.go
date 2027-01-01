package podperson

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const LoginService = "person"

const OwnerLabel = "agent-session/owner"

const SandboxAPIVersion = "agents.x-k8s.io/v1beta1"

const SandboxKind = "Sandbox"

// RecordedSessionAnnotation is the Sandbox annotation the session watch writes with the Oh My Pi
// session the Sandbox's pod runs, which a move keeps as the moving session's own id. The broker
// reads it rather than taking a session name from the pod; admission lets only the watch's own
// accounts write it, as it lets only the controller own the pod. The launcher's proposal of a
// move is a different annotation, which the broker never reads.
const RecordedSessionAnnotation = "agent-session/recorded-omp-session"

const movePriorRegistrationAnnotation = "agent-session/move-prior-registration"
const RosterSetting = "BROKER_PERSON_ROSTER_GROUPS"

const TrialNamespace = "trial"

var (
	ErrNotRostered        = errors.New("this account is no person's pod's account")
	ErrNotBoundToPod      = errors.New("a person's pod acts only with its pod's own token, and this token is bound to no pod")
	ErrPodGone            = errors.New("the cluster does not accept this token for a live pod")
	ErrPodUnowned         = errors.New("the pod's " + OwnerLabel + " label names no person")
	ErrSnapshotMismatch   = errors.New("the pod's account does not match its roster snapshot")
	ErrOwnerChanged       = errors.New("the pod's owner label names another person than its login")
	ErrNotEntitled        = errors.New("the pod's owner is not a member of its namespace's roster group now")
	ErrRosterUnavailable  = errors.New("the roster group of the pod's namespace has no fresh read")
	ErrClusterUnavailable = errors.New("the person pods' cluster could not be asked")
	ErrPodNotFound        = errors.New("no such pod")
	// ErrLegacyOwnerLabelRetired means the worker's legacy owner-label window is closed, so no
	// Pod of its namespaces acts for the person its owner label names.
	ErrLegacyOwnerLabelRetired = fmt.Errorf("%w: %s", ErrNotRostered, legacyOwnerLabelRetired)
	// ErrLegacyOwnerLabelAfterCutover means an unmarked Pod of a managed namespace was created at
	// or after the configured owner-label cutover, so its owner label proves no owner.
	ErrLegacyOwnerLabelAfterCutover = fmt.Errorf("%w: the Pod must predate the configured owner-label cutover", ErrNotRostered)
)

// legacyOwnerLabelRetired is notRostered's reason for a worker whose legacy window is closed.
const legacyOwnerLabelRetired = "legacy Pod owner labels are retired on this worker"

type Review struct {
	Authenticated                      bool
	Username, UserUID, PodName, PodUID string
	Audiences                          []string
}

type Pod struct {
	Name, Namespace   string
	Deleting          bool
	Phase             string
	UID               string
	Labels            map[string]string
	Annotations       map[string]string
	CreationTimestamp string
	OwnerReferences   []OwnerReference
	// Images is each container of the Pod with the image digest its status reports
	// (containerImages), nil for a Pod that names no container.
	Images []ContainerImage
	review Review
}

// The kinds of ContainerImage.
const (
	ContainerKindApp       = "container"
	ContainerKindInit      = "init"
	ContainerKindEphemeral = "ephemeral"
)

// ContainerImage is one container of a Pod, its kind, and the image digest (imageID) the kubelet
// reports for it, "" while the container has no digest.
type ContainerImage struct {
	Kind, Name, ImageID string
}

// String is the container as an owner's approval binds it: "<kind> <name>=<image digest>".
func (c ContainerImage) String() string {
	return c.Kind + " " + c.Name + "=" + c.ImageID
}

// OwnerReference is one owner reference of a pod's metadata, as the API server answers it.
type OwnerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Controller bool   `json:"controller"`
}

// Sandbox is what the broker reads of the Sandbox a pod's controller owner reference names: its
// identity, whether it is being deleted, and the session watch's own annotations.
type Sandbox struct {
	APIVersion      string
	Kind            string
	Name            string
	Namespace       string
	UID             string
	Deleting        bool
	Labels          map[string]string
	ManagedBy       string
	Annotations     map[string]string
	OwnerReferences []OwnerReference

	TemplateLabels      map[string]string
	TemplateAnnotations map[string]string
}

type Cluster interface {
	ReviewToken(ctx context.Context, token string, audiences []string) (Review, error)
	Pod(ctx context.Context, namespace, name string) (Pod, error)
	// Sandbox reads the Sandbox namespace/name, ErrPodNotFound where there is none.
	Sandbox(ctx context.Context, namespace, name string) (Sandbox, error)
}

type Persons struct {
	Issuer    string
	Rosters   map[string]string
	Domain    string
	Audiences []string
	Cluster   Cluster
	Groups    record.Groups
	Named     map[string]string
	// SandboxAttestedAfter names only namespaces of Issuer where admission protects Pod
	// controller references. Pods created at or before the cutover cannot attest a Sandbox.
	SandboxAttestedAfter map[string]time.Time
	Workers              map[string]ManagedWorker
	LiveVerifiedSubject  func(ctx context.Context, person, issuer string) (string, error)
	SubjectReplaced      func(ctx context.Context, person, issuer, subject string) (bool, error)
	Now                  func() time.Time
	// UnprovenOwner records one admission of a Pod by its owner label alone, during a managed
	// worker's legacy window. Its error refuses the admission. A worker in warn mode
	// (LegacyOwnerLabelWarn) admits a Pod created at or after the cutover only when it is set.
	UnprovenOwner func(ctx context.Context, use UnprovenOwnerUse) error
	// HeldRecipients answers the managed recipient of each live pod enrollment of the Pod the claims
	// name (its runtime id and account subject), so ManagedForExchange refuses a Pod whose recipient
	// now differs from one an enrollment of it holds (ErrManagedPodUnverified). Nil reads no
	// enrollment.
	HeldRecipients func(ctx context.Context, claims identity.PodClaims) ([]*Recipient, error)
}

// UnprovenOwnerUse is one admission of a Pod of a managed worker's namespace by its owner label
// alone, in the legacy window. Nothing but the label names the person, so the admission is
// recorded with what the broker read of the Pod.
type UnprovenOwnerUse struct {
	Issuer, Namespace, Pod, PodUID string
	// SandboxUID is the UID of the Pod's controller Sandbox reference, empty when it names none.
	SandboxUID string
	// LabelOwner is the person the Pod's owner label names.
	LabelOwner string
	// Created is the Pod's creation time, zero when it could not be read.
	Created time.Time
	// AfterCutover is true for a Pod created at or after the cutover, or of no readable creation
	// time, which only warn mode admits.
	AfterCutover bool
	// Mode is the worker's LegacyOwnerLabelMode, LegacyOwnerLabelDeny when the setting is empty.
	Mode string
	// WindowEnds is when the legacy window closes and every owner-label admission is refused.
	WindowEnds time.Time
}

func Namespace(subject string) string {
	rest, ok := strings.CutPrefix(subject, oauthwire.AccountSubjectPrefix)
	if !ok {
		return ""
	}
	namespace, name, ok := strings.Cut(rest, ":")
	if !ok || name == "" {
		return ""
	}
	return namespace
}

const SessionAccount = "agent-session"

func (p *Persons) Rostered(issuer, subject string) bool {
	return p.NotRostered(issuer, subject) == ""
}

func (p *Persons) NotRostered(issuer, subject string) string {
	return p.notRostered(issuer, subject, false)
}

func (p *Persons) notRostered(issuer, subject string, managed bool) string {
	_, worker := p.workerFor(issuer, subject)
	namespace := Namespace(subject)
	switch {
	case p == nil || len(p.Rosters) == 0:
		return RosterSetting + " names no namespace, so no pod acts for a person"
	case !managed && p.LegacyOwnerLabelRetired(issuer, subject):
		return legacyOwnerLabelRetired
	case !managed && p.Named[subject] != "":
		return p.Named[subject]
	case issuer == "" || (managed && !worker) || (!managed && issuer != p.Issuer):
		return fmt.Sprintf("its token is of the issuer %q, and a person's pods run on the cluster %q (BROKER_PERSON_POD_ISSUER)", issuer, p.Issuer)
	case namespace == "":
		return fmt.Sprintf("%s is no Kubernetes ServiceAccount", subject)
	}
	if _, rostered := p.Rosters[namespace]; !rostered {
		return fmt.Sprintf("its namespace %q is no role namespace of %s", namespace, RosterSetting)
	}
	if want := oauthwire.AccountSubjectPrefix + namespace + ":" + SessionAccount; subject != want {
		return fmt.Sprintf("a person's pod of the namespace %q runs as %s, and this token is of %s", namespace, SessionAccount, subject)
	}
	return ""
}

type RosterSnapshot struct {
	Listed, Fresh                 bool
	issuer, subject, person       string
	group, namespace, notRostered string
}

func (p *Persons) Snapshot(issuer, subject, person string) RosterSnapshot {
	return p.SnapshotForRecipient(issuer, subject, person, false)
}

// SnapshotForRecipient uses the managed roster rule for a verified or persisted recipient.
func (p *Persons) SnapshotForRecipient(issuer, subject, person string, managed bool) RosterSnapshot {
	s := RosterSnapshot{issuer: issuer, subject: subject, person: record.CanonicalLogin(person)}
	if reason := p.notRostered(issuer, subject, managed); reason != "" {
		s.notRostered = reason
		return s
	}
	s.namespace = Namespace(subject)
	s.group = p.Rosters[s.namespace]
	_, s.Listed, s.Fresh, _ = record.GroupStanding(p.Groups, record.GroupPrefix+s.group, s.person)
	return s
}

func (s RosterSnapshot) Err() error {
	switch {
	case s.notRostered == legacyOwnerLabelRetired:
		return fmt.Errorf("%w: %s", ErrLegacyOwnerLabelRetired, s.subject)
	case s.notRostered != "":
		return fmt.Errorf("%w: %s: %s", ErrNotRostered, s.subject, s.notRostered)
	case !s.Fresh:
		return fmt.Errorf("%w: the roster group %s of the namespace %q has no read two hours old or newer, so it admits nobody now, %s among them", ErrRosterUnavailable, s.group, s.namespace, s.person)
	case !s.Listed:
		return fmt.Errorf("%w: the roster group %s of the namespace %q does not list %s", ErrNotEntitled, s.group, s.namespace, s.person)
	default:
		return nil
	}
}

func (p *Persons) Admit(issuer, subject, person string) error {
	return p.Snapshot(issuer, subject, person).Err()
}

func (p *Persons) Admits(issuer, subject, person string) bool {
	return p.Admit(issuer, subject, person) == nil
}

func SessionName(podUID string) string {
	return oauthwire.PersonPodSessionPrefix + podUID
}

func (p *Persons) PersonOfPod(ctx context.Context, token string, pod identity.PodClaims) (string, error) {
	person, _, err := p.PersonOfPodForLogin(ctx, token, pod)
	return person, err
}

// PersonOfOrdinaryPod checks the current owner of a Pod enrolled without a managed recipient.
func (p *Persons) PersonOfOrdinaryPod(ctx context.Context, token string, pod identity.PodClaims) (string, error) {
	return p.personOfPod(ctx, token, pod, nil, nil, nil)
}

// PersonOfPodForExchange returns the same person decision, with the pod's Sandbox and the session
// the session watch recorded on it where the configured namespace cutover makes the reviewed pod's
// controller reference authoritative and the cluster proves both.
func (p *Persons) PersonOfPodForExchange(ctx context.Context, token string, pod identity.PodClaims) (string, identity.SandboxAssignment, error) {
	var sandbox identity.SandboxAssignment
	person, err := p.personOfPod(ctx, token, pod, nil, &sandbox, nil)
	return person, sandbox, err
}

// PersonOfPodWithSnapshot verifies an ordinary Pod against the roster snapshot its login took.
// If its Sandbox cannot be read, enrollment waits because it keeps the session assigned here.
func (p *Persons) PersonOfPodWithSnapshot(ctx context.Context, token string, pod identity.PodClaims, snapshot RosterSnapshot) (string, identity.SandboxAssignment, error) {
	person, sandbox, _, err := p.LegacyPodForEnrollment(ctx, token, pod, snapshot)
	return person, sandbox, err
}

// LegacyPodForEnrollment returns the live roster decision and the creation evidence used for a managed worker's grace period.
func (p *Persons) LegacyPodForEnrollment(ctx context.Context, token string, pod identity.PodClaims, snapshot RosterSnapshot) (string, identity.SandboxAssignment, time.Time, error) {
	var sandbox identity.SandboxAssignment
	var born time.Time
	person, err := p.personOfPod(ctx, token, pod, &snapshot, &sandbox, &born)
	return person, sandbox, born, err
}

func (p *Persons) personOfPod(ctx context.Context, token string, pod identity.PodClaims, snapshot *RosterSnapshot, sandbox *identity.SandboxAssignment, born *time.Time) (string, error) {
	if reason := p.NotRostered(pod.Issuer, pod.Subject); reason == legacyOwnerLabelRetired {
		return "", fmt.Errorf("%w: %s", ErrLegacyOwnerLabelRetired, pod.Subject)
	} else if reason != "" {
		return "", fmt.Errorf("%w: %s: %s", ErrNotRostered, pod.Subject, reason)
	}
	if pod.PodUID == "" {
		return "", fmt.Errorf("%w: %s", ErrNotBoundToPod, pod.Subject)
	}
	cluster := p.Cluster
	var held Pod
	var name string
	var err error
	// unproven is the record of an owner-label admission in a managed worker's legacy window,
	// written once the admission is decided.
	var unproven *UnprovenOwnerUse
	if worker, scoped := p.workerFor(pod.Issuer, pod.Subject); scoped {
		cluster = worker.Worker
		held, name, err = worker.reviewedPod(ctx, p.Audiences, token, pod)
		if err != nil {
			return "", err
		}
		if worker.Settings.protected(held, name) || engineeringMarked(held.Annotations) {
			return "", ErrManagedPodUnverified
		}
		created, parseErr := time.Parse(time.RFC3339Nano, held.CreationTimestamp)
		cutover, until, _ := p.LegacyOwnerLabelWindow(pod.Issuer, pod.Subject)
		afterCutover := parseErr != nil || created.IsZero() || !created.Before(cutover)
		mode := worker.Settings.LegacyOwnerLabelMode
		if mode == "" {
			mode = LegacyOwnerLabelDeny
		}
		// Warn mode admits a Pod created after the cutover only where each admission is recorded.
		if afterCutover && !p.LegacyOwnerLabelWarns(pod.Issuer, pod.Subject) {
			return "", ErrLegacyOwnerLabelAfterCutover
		}
		if held.Deleting {
			return "", ErrPodGone
		}
		if born != nil {
			*born = created
		}
		unproven = &UnprovenOwnerUse{
			Issuer: pod.Issuer, Namespace: held.Namespace, Pod: name, PodUID: held.UID,
			Created: created, AfterCutover: afterCutover, Mode: mode, WindowEnds: until,
		}
		if parent := held.controllerSandbox(); parent != nil {
			unproven.SandboxUID = parent.UID
		}
	} else {
		held, name, err = reviewPod(ctx, cluster, p.Audiences, token, pod, false)
		if err != nil {
			return "", err
		}
	}
	namespace := Namespace(pod.Subject)
	person, err := p.owner(held, namespace, name)
	if err != nil {
		return "", err
	}
	// Only enrollment (LegacyPodForEnrollment) gives a snapshot, and only enrollment needs the
	// cluster to answer for the pod's Sandbox, since it keeps the session assigned here. The
	// exchange takes the pod without a Sandbox claim when the Sandbox read fails.
	sandboxAnswered := snapshot != nil
	if snapshot == nil {
		s := p.Snapshot(pod.Issuer, pod.Subject, person)
		snapshot = &s
	}
	if snapshot.issuer != pod.Issuer || snapshot.subject != pod.Subject {
		return "", fmt.Errorf("%w: the pod %s/%s runs as %s on %q", ErrSnapshotMismatch, namespace, name, pod.Subject, pod.Issuer)
	}
	if snapshot.person != record.CanonicalLogin(person) {
		return person, fmt.Errorf("%w: the owner of the pod %s/%s is %s", ErrOwnerChanged, namespace, name, person)
	}
	if err := snapshot.Err(); err != nil {
		return "", fmt.Errorf("%w (the owner of the pod %s/%s)", err, namespace, name)
	}
	if sandbox != nil && pod.Issuer == p.Issuer {
		assigned, err := assignment(ctx, cluster, held, namespace, p.SandboxAttestedAfter[namespace])
		if err != nil && sandboxAnswered {
			return "", err
		}
		*sandbox = assigned
	}
	if unproven != nil && p.UnprovenOwner != nil {
		unproven.LabelOwner = person
		if unproven.Namespace == "" {
			unproven.Namespace = namespace
		}
		if err := p.UnprovenOwner(ctx, *unproven); err != nil {
			return "", fmt.Errorf("record the owner-label admission of the pod %s/%s: %w", namespace, name, err)
		}
	}
	return person, nil
}

// VerifyHeldLegacyPod reads the Pod named by the worker's TokenReview for the bound token. A Pod the
// worker's settings protect, or one marked for an Engineering launch, is refused
// ErrManagedPodUnverified, as personOfPod refuses its admission: only a managed enrollment, which
// binds its recipient, receives credentials for it.
func (p *Persons) VerifyHeldLegacyPod(ctx context.Context, token string, claims identity.PodClaims) error {
	worker, configured := p.workerFor(claims.Issuer, claims.Subject)
	if !configured || worker.Worker == nil {
		return ErrClusterUnavailable
	}
	pod, name, err := reviewPod(ctx, worker.Worker, p.Audiences, token, claims, true)
	if err != nil {
		return err
	}
	if worker.Settings.protected(pod, name) || engineeringMarked(pod.Annotations) {
		return ErrManagedPodUnverified
	}
	if pod.Deleting {
		return ErrPodGone
	}
	return nil
}

// LegacyDeliveryNeedsProof reports whether the worker of issuer and subject's namespace protects any
// Pod (a name prefix or a class, owner or launcher annotation), so a credential delivery to a legacy
// enrollment of it must carry the Pod's projected token: without it the broker cannot read whether
// the Pod is one only a managed enrollment may receive for (VerifyHeldLegacyPod).
func (p *Persons) LegacyDeliveryNeedsProof(issuer, subject string) bool {
	worker, scoped := p.workerFor(issuer, subject)
	s := worker.Settings
	return scoped && (s.NamePrefix != "" || s.ClassAnnotation != "" || s.OwnerAnnotation != "" || s.LauncherAnnotation != "")
}

func reviewPod(ctx context.Context, cluster Cluster, audiences []string, token string, claims identity.PodClaims, exact bool) (Pod, string, error) {
	review, err := cluster.ReviewToken(ctx, token, audiences)
	if err != nil {
		return Pod{}, "", unavailable(err)
	}
	switch {
	case !review.Authenticated:
		return Pod{}, "", fmt.Errorf("%w: the cluster does not accept %s's token of the pod %s any more; the pod is gone or the token was revoked", ErrPodGone, claims.Subject, claims.PodUID)
	case review.Username != claims.Subject:
		return Pod{}, "", fmt.Errorf("%w: the cluster reads the token of %s as %s's", ErrPodGone, claims.Subject, review.Username)
	case review.PodUID != claims.PodUID || review.PodName == "" || (exact && !resourceName(review.PodName)):
		return Pod{}, "", fmt.Errorf("%w: the cluster binds the token of the pod %s to the pod %q (%s)", ErrPodGone, claims.PodUID, review.PodName, review.PodUID)
	}
	namespace := Namespace(claims.Subject)
	held, err := cluster.Pod(ctx, namespace, review.PodName)
	switch {
	case errors.Is(err, ErrPodNotFound):
		return Pod{}, "", fmt.Errorf("%w: the cluster holds no pod %s/%s", ErrPodGone, namespace, review.PodName)
	case err != nil:
		return Pod{}, "", unavailable(err)
	case held.UID != claims.PodUID:
		return Pod{}, "", fmt.Errorf("%w: the pod %s/%s is now another pod, %s, not the token's %s", ErrPodGone, namespace, review.PodName, held.UID, claims.PodUID)
	case exact && (held.Name != review.PodName || held.Namespace != namespace):
		return Pod{}, "", ErrManagedPodUnverified
	}
	held.review = review
	return held, review.PodName, nil
}

// ProvedPod is the Pod whose projected token the CONNECT of a proxy connection verified, and when that token expires.
type ProvedPod struct {
	Issuer, Subject, Namespace, Name, UID string
	Expires                               time.Time
}

// ExpiredAt reports whether the token the CONNECT verified had expired at now; a token of unknown expiry has not.
func (p ProvedPod) ExpiredAt(now time.Time) bool {
	return !p.Expires.IsZero() && !now.Before(p.Expires)
}

type provedPodKey struct{}

// WithProvedPod marks ctx as a request on a connection whose CONNECT verified pod's token; a pod with no UID marks nothing.
func WithProvedPod(ctx context.Context, pod ProvedPod) context.Context {
	if pod.UID == "" {
		return ctx
	}
	return context.WithValue(ctx, provedPodKey{}, pod)
}

// ProvedPodOf returns the Pod the CONNECT of ctx's connection verified, and false outside such a connection.
func ProvedPodOf(ctx context.Context) (ProvedPod, bool) {
	pod, ok := ctx.Value(provedPodKey{}).(ProvedPod)
	return pod, ok
}

// BoundManagedRecipient rechecks held against its live Pod with the broker's own reader and no token.
func (p *Persons) BoundManagedRecipient(ctx context.Context, claims identity.PodClaims, held *Recipient) (*Recipient, error) {
	worker, configured := p.workerFor(claims.Issuer, claims.Subject)
	namespace := Namespace(claims.Subject)
	if !configured || held == nil || claims.PodUID == "" || held.PodUID != claims.PodUID || held.Namespace != namespace ||
		!resourceName(held.Pod) || worker.Worker == nil || worker.Settings.Audience == "" ||
		(!worker.complete() && worker.Settings.Engineering == nil) {
		return nil, ErrManagedPodUnverified
	}
	pod, err := worker.Worker.Pod(ctx, namespace, held.Pod)
	switch {
	case errors.Is(err, ErrPodNotFound):
		return nil, fmt.Errorf("%w: the cluster holds no pod %s/%s", ErrPodGone, namespace, held.Pod)
	case err != nil:
		return nil, unavailable(err)
	case pod.UID != claims.PodUID || pod.Name != held.Pod || pod.Namespace != namespace || pod.Deleting:
		return nil, fmt.Errorf("%w: the pod %s/%s is not the live pod %s", ErrPodGone, namespace, held.Pod, claims.PodUID)
	}
	if engineeringMarked(pod.Annotations) {
		pod.review.UserUID = held.Engineering.ServiceAccountUID
		return worker.verifyEngineering(ctx, claims, pod)
	}
	if !worker.Settings.protected(pod, held.Pod) {
		return nil, ErrManagedPodUnverified
	}
	return p.managedRecipient(ctx, worker, claims, held.Pod, pod, nil)
}

// Admission protects controller references after the configured cutoff and permits only the
// session watch to write the recorded-session annotation.
func assignment(ctx context.Context, cluster Cluster, held Pod, namespace string, cutoff time.Time) (identity.SandboxAssignment, error) {
	owner := held.controllerSandboxAfter(cutoff)
	if owner == nil {
		return identity.SandboxAssignment{}, nil
	}
	box, err := cluster.Sandbox(ctx, namespace, owner.Name)
	switch {
	case errors.Is(err, ErrPodNotFound):
		return identity.SandboxAssignment{}, nil
	case err != nil:
		return identity.SandboxAssignment{}, fmt.Errorf("%w (the Sandbox %s/%s of the pod)", unavailable(err), namespace, owner.Name)
	}
	if box.APIVersion != SandboxAPIVersion || box.Kind != SandboxKind ||
		box.Name != owner.Name || box.Namespace != namespace || box.UID != owner.UID || box.Deleting {
		return identity.SandboxAssignment{}, nil
	}
	session := box.Annotations[RecordedSessionAnnotation]
	if !sessionID(session) {
		return identity.SandboxAssignment{}, nil
	}
	return identity.SandboxAssignment{
		UID: owner.UID, Session: session, PriorRegistrationAnnotation: box.Annotations[movePriorRegistrationAnnotation],
	}, nil
}

func sessionID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

func (p Pod) controllerSandboxAfter(cutoff time.Time) *OwnerReference {
	if cutoff.IsZero() {
		return nil
	}
	created, err := time.Parse(time.RFC3339, p.CreationTimestamp)
	if err != nil || !created.After(cutoff) {
		return nil
	}
	return p.controllerSandbox()
}

func (p Pod) controllerSandbox() *OwnerReference {
	owner := controllerOwner(p.OwnerReferences)
	if owner == nil || owner.APIVersion != SandboxAPIVersion || owner.Kind != SandboxKind || owner.Name == "" || owner.UID == "" {
		return nil
	}
	return owner
}

func controllerOwner(references []OwnerReference) *OwnerReference {
	var owner *OwnerReference
	for i := range references {
		ref := &references[i]
		if !ref.Controller {
			continue
		}
		if owner != nil {
			return nil
		}
		owner = ref
	}
	return owner
}

func (p *Persons) owner(pod Pod, namespace, name string) (string, error) {
	local := pod.Labels[OwnerLabel]
	if local == "" {
		return "", fmt.Errorf("%w: the pod %s/%s carries no %s label", ErrPodUnowned, namespace, name, OwnerLabel)
	}
	person := record.CanonicalLogin(local + "@" + p.Domain)
	if strings.Contains(local, "@") || p.Domain == "" || !policy.ValidPersonOwner(person) {
		return "", fmt.Errorf("%w: the pod %s/%s's %s label %q is no local part of an address of %q", ErrPodUnowned, namespace, name, OwnerLabel, local, p.Domain)
	}
	return person, nil
}

func unavailable(err error) error {
	if errors.Is(err, ErrClusterUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrClusterUnavailable, err)
}

func RosterGroups(rosters map[string]string) []string {
	return slices.Compact(slices.Sorted(maps.Values(rosters)))
}

const rosterForm = "<namespace>=<group address>"

var namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func ParseRosters(value string) (map[string]string, error) {
	var rosters map[string]string
	for _, text := range strings.Fields(value) {
		fields := strings.Split(text, "=")
		if len(fields) != 2 || fields[0] == "" || fields[1] == "" {
			return nil, fmt.Errorf("%s must be %s entries, such as engineering=engineering@example.com, got %q", RosterSetting, rosterForm, text)
		}
		namespace, group := fields[0], fields[1]
		switch {
		case !namespacePattern.MatchString(namespace):
			return nil, fmt.Errorf("%s: %q names no Kubernetes namespace: a namespace is lowercase letters, digits and hyphens, at most 63, opening and closing with a letter or digit", RosterSetting, text)
		case !policy.ValidGroupOwner(record.GroupPrefix + group):
			return nil, fmt.Errorf("%s: %q must name its group by the group's lowercase email, such as engineering@example.com", RosterSetting, text)
		case namespace == TrialNamespace:
			return nil, fmt.Errorf("%s: %q names a roster for the namespace %s, and no person's pod runs there yet: a trial ends at a date its membership carries, which the group reader does not read, so it could not end a trial person's access when the trial ends; take the entry out", RosterSetting, text, TrialNamespace)
		}
		if _, named := rosters[namespace]; named {
			return nil, fmt.Errorf("%s names the namespace %s twice, the second time as %q: one namespace is one role, with one roster group", RosterSetting, namespace, text)
		}
		if rosters == nil {
			rosters = map[string]string{}
		}
		rosters[namespace] = group
	}
	return rosters, nil
}
