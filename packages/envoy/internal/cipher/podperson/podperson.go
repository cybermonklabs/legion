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

// RosterSetting is the variable the roster groups are read from: whitespace-separated
// <namespace>=<group address> entries, each role namespace of the person pods' cluster and the
// Google group whose members are that role's people.
const RosterSetting = "BROKER_PERSON_ROSTER_GROUPS"

// TrialNamespace is the role namespace of people on a work trial, which no roster may name: a
// trial ends at a date its membership carries, and the group reader keeps only who is a member, so
// it could not end a trial person's access when the trial ends.
const TrialNamespace = "trial"

var (
	// ErrNotRostered is a token of an account outside every rostered namespace of the person pods'
	// cluster: no person's pod. A caller asks Rostered first.
	ErrNotRostered = errors.New("this account is in no role namespace of the person pods' cluster")
	// ErrNotBoundToPod refuses a person pod account's token bound to no pod, such as one
	// `kubectl create token` mints: only a pod's own token names the pod whose owner it acts for.
	ErrNotBoundToPod = errors.New("a person's pod acts only with its pod's own token, and this token is bound to no pod")
	// ErrPodGone refuses a token the cluster no longer accepts for the pod it names: the pod is
	// deleted, or replaced by a new pod of the same name, or the token was revoked.
	ErrPodGone = errors.New("the cluster does not accept this token for a live pod")
	// ErrPodUnowned refuses a pod whose owner label names no person of the deployment's domain.
	ErrPodUnowned = errors.New("the pod's " + OwnerLabel + " label names no person")
	// ErrNotEntitled refuses a pod's owner whom the roster group of the pod's namespace does not
	// list in a read two hours old or newer.
	ErrNotEntitled = errors.New("the pod's owner is not a member of its namespace's roster group now")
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

// Pod is what the broker reads of a pod: its UID and its labels.
type Pod struct {
	UID    string
	Labels map[string]string
}

// Cluster is the person pods' cluster's API server, as the broker reads it (APIServer).
type Cluster interface {
	// ReviewToken creates a TokenReview of token for audiences.
	ReviewToken(ctx context.Context, token string, audiences []string) (Review, error)
	// Pod reads the pod namespace/name, ErrPodNotFound where there is none.
	Pod(ctx context.Context, namespace, name string) (Pod, error)
}

// Persons is the broker's decision of whom a person's pod acts for. Issuer is the name, in
// BROKER_K8S_OIDC_ISSUER, of the cluster the person pods run on; Rosters each of its role
// namespaces' roster group; Domain the person's domain (BROKER_PERSON_DOMAIN); Audiences every
// audience the broker takes a pod's token for, which each TokenReview names; Cluster that
// cluster's API server; Groups the broker's group reader. Named answers why a setting of the
// broker holds an account (BROKER_POD_OPERATORS, BROKER_SERVICE_LOGINS or BROKER_SERVICES), ""
// for none: an account a setting names is that setting's, never a person's pod's (PodAccount).
// cmd/cipherd sets it to the enroll service's SettingThatNames once that service exists, and it is
// read at each call; nil names no account. A nil Persons rosters nobody.
type Persons struct {
	Issuer    string
	Rosters   map[string]string
	Domain    string
	Audiences []string
	Cluster   Cluster
	Groups    record.Groups
	Named     func(subject string) string
}

// named is Named's answer for subject, "" where no Named is set.
func (p *Persons) named(subject string) string {
	if p == nil || p.Named == nil {
		return ""
	}
	return p.Named(subject)
}

// PodAccount reports whether subject, the account of a token of the issuer named issuer, is a
// person's pod's: Rostered, and named by no setting (Named). Every path that takes a person's pod
// (the token login, the enrolment, the token exchange) asks it before PersonOfPod, so all of them
// keep one precedence.
func (p *Persons) PodAccount(issuer, subject string) bool {
	return p.named(subject) == "" && p.Rostered(issuer, subject)
}

// NotAPodAccount is why subject is no person's pod's account (PodAccount): the setting that holds
// it (Named), or the rule of the rosters it fails (NotRostered). It is "" for a person's pod's
// account.
func (p *Persons) NotAPodAccount(issuer, subject string) string {
	if reason := p.named(subject); reason != "" {
		return reason
	}
	return p.NotRostered(issuer, subject)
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
// names. A caller holds the accounts its settings name apart (an account a setting names is that
// setting's).
func (p *Persons) Rostered(issuer, subject string) bool {
	if p == nil || issuer == "" || issuer != p.Issuer {
		return false
	}
	namespace := Namespace(subject)
	_, rostered := p.Rosters[namespace]
	return rostered && subject == oauthwire.AccountSubjectPrefix+namespace+":"+SessionAccount
}

// NotRostered is why subject, the account of a token of the issuer named issuer, is no person's
// pod's account: the one rule of Rostered it fails, in words an operator reads in a refused login.
// It is "" for an account Rostered admits.
func (p *Persons) NotRostered(issuer, subject string) string {
	namespace := Namespace(subject)
	switch {
	case p == nil || len(p.Rosters) == 0:
		return RosterSetting + " names no namespace, so no pod acts for a person"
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

// Admits reports whether person acts for themself as a pod of subject's now: subject is Rostered,
// and the last good read of its namespace's roster group lists person and is two hours old or
// newer (record.GroupAdmits); the reader reads nested members too. Every decision after the
// login that lets a person's pod act asks it, since a pod's signed calls prove its enrollment key
// and never the cluster's word again.
func (p *Persons) Admits(issuer, subject, person string) bool {
	if !p.Rostered(issuer, subject) {
		return false
	}
	return record.GroupAdmits(p.Groups, record.GroupPrefix+p.Rosters[Namespace(subject)], person)
}

// Refusal is why the roster refuses person as a pod of subject's now, naming the roster group,
// the namespace and the person: the group has no read two hours old or newer, or it does not list
// the person, or subject is no person's pod's (NotRostered). It is "" where Admits admits the
// person. A decision that turns a person's pod away by the roster logs it, since the pod's answer
// says only that its enrollment is not live.
func (p *Persons) Refusal(issuer, subject, person string) string {
	if reason := p.NotRostered(issuer, subject); reason != "" {
		return reason
	}
	namespace := Namespace(subject)
	group := p.Rosters[namespace]
	switch _, listed, fresh, _ := record.GroupStanding(p.Groups, record.GroupPrefix+group, person); {
	case !fresh:
		return fmt.Sprintf("the roster group %s of the namespace %q has no fresh read, so it admits nobody, %s among them", group, namespace, person)
	case !listed:
		return fmt.Sprintf("the roster group %s of the namespace %q does not list %s", group, namespace, person)
	}
	return ""
}

// SessionName is the session name the broker gives the enrollment of a person's pod: pod/<UID>,
// the UID of the pod its own verified token is bound to. A pod's UID is the one identity of a pod
// that no other pod ever takes: a pod's name is chosen by whoever creates it, every person's pod
// of a role namespace runs as one account, and the broker binds a session name to the account
// that first enrolled under it, so a name-keyed session could be taken by another person's pod.
// A replacement pod has a new UID and so is a new session; the same pod enrolling again names the
// same session.
func SessionName(podUID string) string {
	return "pod/" + podUID
}

// PersonOfPod answers the person the pod token proves acts for, in record.CanonicalLogin's form:
// pod is the token's verified claims, and token the token itself. The pod's account must be
// Rostered (ErrNotRostered) and the token bound to a pod (ErrNotBoundToPod). The cluster must
// accept the token now as that account's, bound to that pod (ErrPodGone), and hold that pod, of
// that UID (ErrPodGone). The pod's owner label, joined to Domain, must name a person
// (ErrPodUnowned), whom the roster group of the pod's namespace lists now (ErrNotEntitled). A
// cluster that does not answer is ErrClusterUnavailable. No refusal quotes the token.
//
// The token login, each enrollment and each renewal of a person's pod ask it, and so does the
// token exchange of such a pod, so every path keys on one decision.
func (p *Persons) PersonOfPod(ctx context.Context, token string, pod identity.PodClaims) (string, error) {
	if !p.Rostered(pod.Issuer, pod.Subject) {
		return "", fmt.Errorf("%w: %s of the issuer %q", ErrNotRostered, pod.Subject, pod.Issuer)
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
	group := p.Rosters[namespace]
	if _, listed, fresh, _ := record.GroupStanding(p.Groups, record.GroupPrefix+group, person); !fresh {
		return "", fmt.Errorf("%w: the roster group %s of the namespace %s has no fresh read, so it admits nobody", ErrNotEntitled, group, namespace)
	} else if !listed {
		return "", fmt.Errorf("%w: the roster group %s of the namespace %s does not list %s, the owner of the pod %s/%s", ErrNotEntitled, group, namespace, person, namespace, review.PodName)
	}
	return person, nil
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

// RosterGroups answers every roster group, each once and sorted: the groups the broker's group
// reader must read beside the policy's own (policy.Loader.Rosters).
func (p *Persons) RosterGroups() []string {
	if p == nil {
		return nil
	}
	return slices.Compact(slices.Sorted(maps.Values(p.Rosters)))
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
