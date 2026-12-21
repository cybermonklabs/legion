// Package podperson decides whom a person's pod acts for. A person's pods run in a role namespace
// of one cluster (BROKER_PERSON_POD_ISSUER), as an account the role's pods share, and the launcher
// writes the person's name on each pod as its owner label (OwnerLabel). The broker takes the
// person from that label, read from the cluster's API server for the pod the pod's own token is
// bound to, and admits them only while the roster group of the pod's namespace lists them
// (BROKER_PERSON_ROSTER_GROUPS). So no setting names any person or any person's account.
//
// The cluster is asked twice for each decision: a TokenReview of the pod's token, so a token whose
// pod is gone stops working at once, as the API server stops accepting it, and a read of the pod
// the review names, whose UID must be the token's, for its label. Within a role every member may
// run a pod there with any owner label; the role's members trust each other as they do on the
// role's shared boxes, and the roster check keeps a person of another role out.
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

// LoginService is the service every person's pod logs in as with its token, in place of a
// BROKER_SERVICE_LOGINS entry. It is no service: no setting may name it, so no secret names it as
// its owner and no launcher logs in as it.
const LoginService = "person"

// OwnerLabel is the pod label that names the person a pod acts for, by the local part of their
// address in BROKER_PERSON_DOMAIN: a label value cannot hold "@".
const OwnerLabel = "agent-session/owner"

// SandboxAPIVersion is the one API version of the Sandbox kind a pod's controller owner reference
// may name: the custom resource the session controller manages a person's pod through.
const SandboxAPIVersion = "agents.x-k8s.io/v1beta1"

// SandboxKind is the one owner kind an attested pod has, beside SandboxAPIVersion.
const SandboxKind = "Sandbox"

// RecordedSessionAnnotation is the Sandbox annotation the session watch writes with the Oh My Pi
// session the Sandbox's pod runs, which a move keeps as the moving session's own id. The broker
// reads it rather than taking a session name from the pod; admission lets only the watch's own
// accounts write it, as it lets only the controller own the pod. The launcher's proposal of a
// move is a different annotation, which the broker never reads.
const RecordedSessionAnnotation = "agent-session/recorded-omp-session"

// RosterSetting is the variable the roster groups are read from: whitespace-separated
// <namespace>=<group address> entries, each role namespace of the person pods' cluster and the
// Google group whose members are that role's people.
const RosterSetting = "BROKER_PERSON_ROSTER_GROUPS"

// TrialNamespace is the role namespace of people on a work trial, which no roster may name: a
// trial ends at a date its membership carries, and the group reader keeps only who is a member, so
// it could not end a trial person's access when the trial ends.
const TrialNamespace = "trial"

var (
	// ErrNotRostered is a token of an account that is no person's pod's (NotRostered says why): a
	// setting names it, or it is no role namespace's agent-session of the person pods' cluster.
	ErrNotRostered = errors.New("this account is no person's pod's account")
	// ErrNotBoundToPod refuses a person pod account's token bound to no pod, such as one
	// `kubectl create token` mints: only a pod's own token names the pod whose owner it acts for.
	ErrNotBoundToPod = errors.New("a person's pod acts only with its pod's own token, and this token is bound to no pod")
	// ErrPodGone refuses a token the cluster no longer accepts for the pod it names: the pod is
	// deleted, or replaced by a new pod of the same name, or the token was revoked.
	ErrPodGone = errors.New("the cluster does not accept this token for a live pod")
	// ErrPodUnowned refuses a pod whose owner label names no person of the deployment's domain.
	ErrPodUnowned = errors.New("the pod's " + OwnerLabel + " label names no person")
	// ErrSnapshotMismatch refuses a snapshot made for a different account or issuer than the pod
	// now proves. A caller must not authorize one account with another's reading.
	ErrSnapshotMismatch = errors.New("the pod's account does not match its roster snapshot")
	// ErrOwnerChanged reports that the pod's owner label now names someone other than the person
	// the caller's snapshot was taken for. The caller refuses the pod; its login acts for the
	// person the snapshot names, so the pod logs in again as its new owner.
	ErrOwnerChanged = errors.New("the pod's owner label names another person than its login")
	// ErrNotEntitled refuses a pod's owner whom a read of the roster group of the pod's namespace,
	// two hours old or newer, does not list. It is final: the read answered about the person.
	ErrNotEntitled = errors.New("the pod's owner is not a member of its namespace's roster group now")
	// ErrRosterUnavailable refuses a person's pod whose namespace's roster group has no read two
	// hours old or newer: such a group admits nobody (R14), and its answer says nothing about the
	// person, so the broker answers 503 wherever it surfaces (the login, the enrolment, the
	// renewal, each signed call and the airlock), and the pod asks again rather than stopping.
	ErrRosterUnavailable = errors.New("the roster group of the pod's namespace has no fresh read")
	// ErrClusterUnavailable is a decision the cluster's API server did not answer: the broker
	// asks again at the pod's next call.
	ErrClusterUnavailable = errors.New("the person pods' cluster could not be asked")
	// ErrPodNotFound is Cluster.Pod's answer for a pod the API server does not hold.
	ErrPodNotFound = errors.New("no such pod")
)

// Review is what a TokenReview answers about a token: whether the API server accepts it now, and
// the account and the pod it names.
type Review struct {
	Authenticated             bool
	Username, PodName, PodUID string
}

// Pod is what the broker reads from the Kubernetes API for the reviewed token.
type Pod struct {
	UID               string
	Labels            map[string]string
	CreationTimestamp string
	OwnerReferences   []podOwner
}

type podOwner struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Controller bool   `json:"controller"`
}

// Sandbox is what the broker reads of the Sandbox a pod's controller owner reference names: its
// identity, whether it is being deleted, and the session watch's own annotations.
type Sandbox struct {
	APIVersion  string
	Kind        string
	Name        string
	Namespace   string
	UID         string
	Deleting    bool
	Annotations map[string]string
}

// Cluster is the person pods' cluster's API server, as the broker reads it (APIServer).
type Cluster interface {
	// ReviewToken creates a TokenReview of token for audiences.
	ReviewToken(ctx context.Context, token string, audiences []string) (Review, error)
	// Pod reads the pod namespace/name, ErrPodNotFound where there is none.
	Pod(ctx context.Context, namespace, name string) (Pod, error)
	// Sandbox reads the Sandbox namespace/name, ErrPodNotFound where there is none.
	Sandbox(ctx context.Context, namespace, name string) (Sandbox, error)
}

// Persons is the broker's decision of whom a person's pod acts for. Issuer is the name, in
// BROKER_K8S_OIDC_ISSUER, of the cluster the person pods run on; Rosters each of its role
// namespaces' roster group; Domain the person's domain (BROKER_PERSON_DOMAIN); Audiences every
// audience the broker takes a pod's token for, which each TokenReview names; Cluster that
// cluster's API server; Groups the broker's group reader. Named is each account a setting of the
// broker names, BROKER_POD_OPERATORS, BROKER_SERVICE_LOGINS or BROKER_SERVICES, with why: an
// account a setting names is that setting's, never a person's pod's, at every decision that asks
// Rostered, on every path that lets such a pod in by its token. cmd/cipherd builds it from the
// settings (newPersons). A nil Persons rosters nobody.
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
}

// Namespace is the namespace of the ServiceAccount subject,
// system:serviceaccount:<namespace>:<name>, and "" for a subject of no ServiceAccount.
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

// SessionAccount is the one ServiceAccount every person's pod of a role namespace runs as. Another
// account of the namespace, such as an agent's own, is no person's pod's, whatever labels its
// pods carry.
const SessionAccount = "agent-session"

// Rostered reports whether subject, the account of a token of the issuer named issuer, is the
// account of a person's pod: SessionAccount of a namespace Rosters names, on the cluster Issuer
// names, and named by no setting (Named).
func (p *Persons) Rostered(issuer, subject string) bool {
	return p.NotRostered(issuer, subject) == ""
}

// NotRostered is why subject, the account of a token of the issuer named issuer, is no person's
// pod's account: the setting that names it (Named), or the one rule of Rostered it fails, in words
// an operator reads in a refused login. It is "" for an account Rostered admits.
func (p *Persons) NotRostered(issuer, subject string) string {
	namespace := Namespace(subject)
	switch {
	case p == nil || len(p.Rosters) == 0:
		return RosterSetting + " names no namespace, so no pod acts for a person"
	case p.Named[subject] != "":
		return p.Named[subject]
	case issuer == "" || issuer != p.Issuer:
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

// RosterSnapshot is one decision's immutable view of a person's roster membership. Listed and
// Fresh come from the same Membership call; Fresh does not change if the snapshot ages while the
// decision is in progress. Its identity fields bind it to the account and person checked.
type RosterSnapshot struct {
	Listed, Fresh                 bool
	issuer, subject, person       string
	group, namespace, notRostered string
}

// Snapshot reads a role pod's roster exactly once. A subject that is not rostered needs no
// membership read; Err explains that refusal. The caller passes the value through the decision.
func (p *Persons) Snapshot(issuer, subject, person string) RosterSnapshot {
	s := RosterSnapshot{issuer: issuer, subject: subject, person: record.CanonicalLogin(person)}
	if reason := p.NotRostered(issuer, subject); reason != "" {
		s.notRostered = reason
		return s
	}
	s.namespace = Namespace(subject)
	s.group = p.Rosters[s.namespace]
	_, s.Listed, s.Fresh, _ = record.GroupStanding(p.Groups, record.GroupPrefix+s.group, s.person)
	return s
}

// Err classifies the captured reading without consulting the group reader again.
func (s RosterSnapshot) Err() error {
	switch {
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

// Admit answers the roster question from one membership reading.
func (p *Persons) Admit(issuer, subject, person string) error {
	return p.Snapshot(issuer, subject, person).Err()
}

// Admits reports whether Admit admits person as a pod of subject's now.
func (p *Persons) Admits(issuer, subject, person string) bool {
	return p.Admit(issuer, subject, person) == nil
}

// SessionName is the session name the broker gives the enrollment of a person's pod: pod/<UID>,
// the UID of the pod its own verified token is bound to. A pod's UID is the one identity of a pod
// that no other pod ever takes: a pod's name is chosen by whoever creates it, every person's pod
// of a role namespace runs as one account, and the broker binds a session name to the account
// that first enrolled under it, so a name-keyed session could be taken by another person's pod.
// A replacement pod has a new UID and so is a new session; the same pod enrolling again names the
// same session.
func SessionName(podUID string) string {
	return oauthwire.PersonPodSessionPrefix + podUID
}

// PersonOfPod answers the person the pod token proves acts for, in record.CanonicalLogin's form:
// pod is the token's verified claims, and token the token itself. The pod's account must be
// Rostered (ErrNotRostered) and the token bound to a pod (ErrNotBoundToPod). The cluster must
// accept the token now as that account's, bound to that pod (ErrPodGone), and hold that pod, of
// that UID (ErrPodGone). The pod's owner label, joined to Domain, must name a person
// (ErrPodUnowned), whom the roster of the pod's namespace admits now (Admit: ErrNotEntitled, or
// ErrRosterUnavailable for a group with no fresh read). A cluster that does not answer is
// ErrClusterUnavailable. No refusal quotes the token.
//
// The token login, each enrollment and each renewal of a person's pod ask it, so every path that
// lets such a pod in by its token keys on one decision.
func (p *Persons) PersonOfPod(ctx context.Context, token string, pod identity.PodClaims) (string, error) {
	return p.personOfPod(ctx, token, pod, nil, nil)
}

// PersonOfPodForExchange returns the same person decision, with the pod's Sandbox and the session
// the session watch recorded on it where the configured namespace cutover makes the reviewed pod's
// controller reference authoritative and the cluster proves both.
func (p *Persons) PersonOfPodForExchange(ctx context.Context, token string, pod identity.PodClaims) (string, identity.SandboxAssignment, error) {
	var sandbox identity.SandboxAssignment
	person, err := p.personOfPod(ctx, token, pod, nil, &sandbox)
	return person, sandbox, err
}

// PersonOfPodWithSnapshot verifies the pod against a roster snapshot already taken for this
// decision. It refuses a snapshot for another issuer, account or owner and never rereads the
// roster. The caller cannot use another person's membership to authorize the pod.
func (p *Persons) PersonOfPodWithSnapshot(ctx context.Context, token string, pod identity.PodClaims, snapshot RosterSnapshot) (string, error) {
	return p.personOfPod(ctx, token, pod, &snapshot, nil)
}

func (p *Persons) personOfPod(ctx context.Context, token string, pod identity.PodClaims, snapshot *RosterSnapshot, sandbox *identity.SandboxAssignment) (string, error) {
	if reason := p.NotRostered(pod.Issuer, pod.Subject); reason != "" {
		return "", fmt.Errorf("%w: %s: %s", ErrNotRostered, pod.Subject, reason)
	}
	if pod.PodUID == "" {
		return "", fmt.Errorf("%w: %s", ErrNotBoundToPod, pod.Subject)
	}
	review, err := p.Cluster.ReviewToken(ctx, token, p.Audiences)
	if err != nil {
		return "", unavailable(err)
	}
	switch {
	case !review.Authenticated:
		return "", fmt.Errorf("%w: the cluster does not accept %s's token of the pod %s any more; the pod is gone or the token was revoked", ErrPodGone, pod.Subject, pod.PodUID)
	case review.Username != pod.Subject:
		return "", fmt.Errorf("%w: the cluster reads the token of %s as %s's", ErrPodGone, pod.Subject, review.Username)
	case review.PodUID != pod.PodUID || review.PodName == "":
		return "", fmt.Errorf("%w: the cluster binds the token of the pod %s to the pod %q (%s)", ErrPodGone, pod.PodUID, review.PodName, review.PodUID)
	}
	namespace := Namespace(pod.Subject)
	held, err := p.Cluster.Pod(ctx, namespace, review.PodName)
	switch {
	case errors.Is(err, ErrPodNotFound):
		return "", fmt.Errorf("%w: the cluster holds no pod %s/%s", ErrPodGone, namespace, review.PodName)
	case err != nil:
		return "", unavailable(err)
	case held.UID != pod.PodUID:
		return "", fmt.Errorf("%w: the pod %s/%s is now another pod, %s, not the token's %s", ErrPodGone, namespace, review.PodName, held.UID, pod.PodUID)
	}
	person, err := p.owner(held, namespace, review.PodName)
	if err != nil {
		return "", err
	}
	if snapshot == nil {
		s := p.Snapshot(pod.Issuer, pod.Subject, person)
		snapshot = &s
	}
	if snapshot.issuer != pod.Issuer || snapshot.subject != pod.Subject {
		return "", fmt.Errorf("%w: the pod %s/%s runs as %s on %q", ErrSnapshotMismatch, namespace, review.PodName, pod.Subject, pod.Issuer)
	}
	if snapshot.person != record.CanonicalLogin(person) {
		return person, fmt.Errorf("%w: the owner of the pod %s/%s is %s", ErrOwnerChanged, namespace, review.PodName, person)
	}
	if err := snapshot.Err(); err != nil {
		return "", fmt.Errorf("%w (the owner of the pod %s/%s)", err, namespace, review.PodName)
	}
	if sandbox != nil {
		*sandbox = p.assignment(ctx, held, namespace, p.SandboxAttestedAfter[namespace])
	}
	return person, nil
}

// assignment is what the cluster proves of the Sandbox the pod belongs to and the session it runs,
// or the empty assignment where it proves either not. A missing proof is never a refusal of the
// trade: it mints a token that carries no Sandbox evidence.
//
// The pod must have been created after the namespace's cutover, since only from then does
// admission keep a writer other than the Sandbox controller from setting a controller reference,
// and it must have exactly one such reference, to a Sandbox of SandboxAPIVersion. The Sandbox
// itself must still be there, under that name, namespace and UID, and not be deleting, so a
// replaced Sandbox proves nothing. Its session watch annotation, which admission lets only the
// watch write, names the session.
func (p *Persons) assignment(ctx context.Context, held Pod, namespace string, cutoff time.Time) identity.SandboxAssignment {
	owner := held.controllerSandboxAfter(cutoff)
	if owner == nil {
		return identity.SandboxAssignment{}
	}
	box, err := p.Cluster.Sandbox(ctx, namespace, owner.Name)
	if err != nil || box.APIVersion != SandboxAPIVersion || box.Kind != SandboxKind ||
		box.Name != owner.Name || box.Namespace != namespace || box.UID != owner.UID || box.Deleting {
		return identity.SandboxAssignment{}
	}
	session := box.Annotations[RecordedSessionAnnotation]
	if !sessionID(session) {
		return identity.SandboxAssignment{}
	}
	return identity.SandboxAssignment{UID: owner.UID, Session: session}
}

// sessionID reports whether an annotation holds an Oh My Pi session id in the one form Dispatch
// keeps an ask's author under: a canonical lowercase UUID. A session the watch has not written
// yet is empty and fails here, as does any other text a writer could leave behind.
func sessionID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

// controllerSandboxAfter is the pod's one controller owner reference to a Sandbox, where the pod
// was created after cutoff, and nil otherwise. An unset cutoff attests nothing: a namespace whose
// admission has not been proven to refuse an untrusted reference answers for no pod of it.
func (p Pod) controllerSandboxAfter(cutoff time.Time) *podOwner {
	if cutoff.IsZero() {
		return nil
	}
	created, err := time.Parse(time.RFC3339, p.CreationTimestamp)
	if err != nil || !created.After(cutoff) {
		return nil
	}
	var owner *podOwner
	for i := range p.OwnerReferences {
		ref := &p.OwnerReferences[i]
		if !ref.Controller {
			continue
		}
		if owner != nil {
			return nil
		}
		owner = ref
	}
	if owner == nil || owner.APIVersion != SandboxAPIVersion || owner.Kind != SandboxKind || owner.Name == "" || owner.UID == "" {
		return nil
	}
	return owner
}

// owner is the person the owner label of the pod namespace/name names: the label's value as the
// local part of an address of Domain, in record.CanonicalLogin's form.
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

// unavailable is err as ErrClusterUnavailable, unless it already is one.
func unavailable(err error) error {
	if errors.Is(err, ErrClusterUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrClusterUnavailable, err)
}

// RosterGroups answers every group of rosters (ParseRosters' namespace-to-group map), each once and
// sorted: the groups the broker's group reader must read beside the policy's own
// (policy.Loader.Rosters).
func RosterGroups(rosters map[string]string) []string {
	return slices.Compact(slices.Sorted(maps.Values(rosters)))
}

// rosterForm is the entry form every refusal of a roster entry quotes.
const rosterForm = "<namespace>=<group address>"

// namespacePattern is a Kubernetes namespace's name, an RFC 1123 label.
var namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// ParseRosters reads value's whitespace-separated entries, each <namespace>=<group address>, into
// each namespace's roster group. It refuses, naming RosterSetting and the entry: one not of that
// form; a namespace that is no Kubernetes namespace name; a group that is no lowercase email; a
// namespace named twice, since one namespace is one role; and TrialNamespace. No entry answers
// nil.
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
