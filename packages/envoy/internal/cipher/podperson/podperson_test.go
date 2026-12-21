package podperson_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

const (
	cluster     = "central"
	otherIssuer = "elsewhere"
	engineering = "engineering@example.com"
	research    = "research@example.com"
	session     = "system:serviceaccount:engineering:agent-session"
	adaPodUID   = "0b6f7e4c-ada0-4c1e-9f00-000000000001"
	adaPodName  = "ada-agent-0"
	adaToken    = "ada-pod-projected-token"
)

// fakeCluster is the person pods' cluster as Persons reads it: each token it accepts, with the
// account and pod a TokenReview names for it, and each pod by namespace and name. It records every
// review and every pod read.
type fakeCluster struct {
	mu        sync.Mutex
	reviews   map[string]podperson.Review
	pods      map[string]podperson.Pod
	sandboxes map[string]podperson.Sandbox
	down      error
	reviewed  []reviewCall
	read      []string
}

type reviewCall struct {
	token     string
	audiences []string
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{
		reviews: map[string]podperson.Review{}, pods: map[string]podperson.Pod{},
		sandboxes: map[string]podperson.Sandbox{},
	}
}

func (c *fakeCluster) ReviewToken(_ context.Context, token string, audiences []string) (podperson.Review, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reviewed = append(c.reviewed, reviewCall{token, slices.Clone(audiences)})
	if c.down != nil {
		return podperson.Review{}, c.down
	}
	return c.reviews[token], nil
}

func (c *fakeCluster) Pod(_ context.Context, namespace, name string) (podperson.Pod, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read = append(c.read, namespace+"/"+name)
	if c.down != nil {
		return podperson.Pod{}, c.down
	}
	pod, ok := c.pods[namespace+"/"+name]
	if !ok {
		return podperson.Pod{}, podperson.ErrPodNotFound
	}
	return pod, nil
}

func (c *fakeCluster) Sandbox(_ context.Context, namespace, name string) (podperson.Sandbox, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read = append(c.read, "sandbox "+namespace+"/"+name)
	if c.down != nil {
		return podperson.Sandbox{}, c.down
	}
	box, ok := c.sandboxes[namespace+"/"+name]
	if !ok {
		return podperson.Sandbox{}, podperson.ErrPodNotFound
	}
	return box, nil
}

// rig is Persons over one cluster whose engineering namespace ada's pod runs in, labelled hers,
// with a token the cluster accepts for that pod, and whose roster groups list ada in engineering
// and grace in research alone.
type rig struct {
	persons *podperson.Persons
	cluster *fakeCluster
	groups  *groupstest.Directory
}

func newRig() rig {
	c := newFakeCluster()
	c.reviews[adaToken] = podperson.Review{Authenticated: true, Username: session, PodName: adaPodName, PodUID: adaPodUID}
	c.pods["engineering/"+adaPodName] = podperson.Pod{UID: adaPodUID, Labels: map[string]string{podperson.OwnerLabel: "ada"}}
	g := groupstest.New()
	g.Set(engineering, "ada@example.com")
	g.Set(research, "grace@example.com")
	return rig{
		persons: &podperson.Persons{
			Issuer: cluster, Rosters: map[string]string{"engineering": engineering, "research": research},
			Domain: "example.com", Audiences: []string{"agent-secrets", "broker-exchange"}, Cluster: c, Groups: g,
		},
		cluster: c, groups: g,
	}
}

func adaPod() identity.PodClaims {
	return identity.PodClaims{Subject: session, PodUID: adaPodUID, Issuer: cluster}
}

// TestPersonOfPodIsThePodsOwner: a token the cluster accepts for ada's pod, whose owner label
// names ada, in a namespace whose roster group lists her, acts for ada@example.com. The cluster is
// asked once about the token, with the token itself and every audience the broker takes a pod's
// token for, and once about the pod the review names.
func TestPersonOfPodIsThePodsOwner(t *testing.T) {
	r := newRig()
	person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod())
	if err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPod(ada's pod) = %q, %v; want ada@example.com", person, err)
	}
	if want := []reviewCall{{adaToken, []string{"agent-secrets", "broker-exchange"}}}; !slices.EqualFunc(r.cluster.reviewed, want, func(a, b reviewCall) bool {
		return a.token == b.token && slices.Equal(a.audiences, b.audiences)
	}) {
		t.Errorf("the cluster reviewed %+v, want %+v", r.cluster.reviewed, want)
	}
	if want := []string{"engineering/" + adaPodName}; !slices.Equal(r.cluster.read, want) {
		t.Errorf("the cluster was asked for pods %v, want %v: the pod the review names", r.cluster.read, want)
	}
}

// TestPersonOfPodFoldsTheOwnersCase: an owner label in another case names the same person, in
// record.CanonicalLogin's form.
func TestPersonOfPodFoldsTheOwnersCase(t *testing.T) {
	r := newRig()
	r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "Ada"
	if person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod()); err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPod(ada's pod labelled Ada) = %q, %v; want ada@example.com", person, err)
	}
}

// TestPersonOfPodRefuses: each way a token or its pod fails to name an entitled person is refused,
// with the error that says which.
func TestPersonOfPodRefuses(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(r rig, pod *identity.PodClaims)
		want   error
		says   string
	}{
		{"a token bound to no pod", func(_ rig, pod *identity.PodClaims) { pod.PodUID = "" }, podperson.ErrNotBoundToPod, "bound to no pod"},
		{"a token the cluster no longer accepts, its pod deleted", func(r rig, _ *identity.PodClaims) {
			// Every field but authenticated as before, so only that answer refuses it.
			review := r.cluster.reviews[adaToken]
			review.Authenticated = false
			r.cluster.reviews[adaToken] = review
		}, podperson.ErrPodGone, "does not accept"},
		{"a token the cluster reads as another account", func(r rig, _ *identity.PodClaims) {
			review := r.cluster.reviews[adaToken]
			review.Username = "system:serviceaccount:engineering:other"
			r.cluster.reviews[adaToken] = review
		}, podperson.ErrPodGone, "system:serviceaccount:engineering:other"},
		{"a token the cluster binds to another pod", func(r rig, _ *identity.PodClaims) {
			review := r.cluster.reviews[adaToken]
			review.PodUID = "another-uid"
			r.cluster.reviews[adaToken] = review
		}, podperson.ErrPodGone, "another-uid"},
		{"a pod that is gone", func(r rig, _ *identity.PodClaims) {
			delete(r.cluster.pods, "engineering/"+adaPodName)
		}, podperson.ErrPodGone, adaPodName},
		{"a new pod of the same name", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName] = podperson.Pod{UID: "replacement-uid", Labels: map[string]string{podperson.OwnerLabel: "ada"}}
		}, podperson.ErrPodGone, "replacement-uid"},
		{"an unlabelled pod", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName] = podperson.Pod{UID: adaPodUID, Labels: map[string]string{"app": "agent"}}
		}, podperson.ErrPodUnowned, podperson.OwnerLabel},
		{"an owner label naming an address", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "ada@elsewhere.example"
		}, podperson.ErrPodUnowned, "ada@elsewhere.example"},
		{"an owner label naming no person", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "ada lovelace"
		}, podperson.ErrPodUnowned, "ada lovelace"},
		{"an owner of another role, whom engineering's roster does not list", func(r rig, _ *identity.PodClaims) {
			r.cluster.pods["engineering/"+adaPodName].Labels[podperson.OwnerLabel] = "grace"
		}, podperson.ErrNotEntitled, "grace@example.com"},
		{"an owner whose roster group has no fresh read", func(r rig, _ *identity.PodClaims) {
			r.groups.MarkStale(engineering)
		}, podperson.ErrRosterUnavailable, "no read two hours old or newer"},
		{"a cluster that does not answer", func(r rig, _ *identity.PodClaims) {
			r.cluster.down = errors.New("dial tcp: connection refused")
		}, podperson.ErrClusterUnavailable, "connection refused"},
		{"a token of another issuer", func(_ rig, pod *identity.PodClaims) { pod.Issuer = otherIssuer }, podperson.ErrNotRostered, otherIssuer},
		{"an account of a namespace with no roster group", func(_ rig, pod *identity.PodClaims) {
			pod.Subject = "system:serviceaccount:legion:agent-session"
		}, podperson.ErrNotRostered, "legion"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig()
			pod := adaPod()
			row.change(r, &pod)
			person, err := r.persons.PersonOfPod(t.Context(), adaToken, pod)
			if !errors.Is(err, row.want) || person != "" {
				t.Fatalf("PersonOfPod = %q, %v; want no person and %v", person, err, row.want)
			}
			if !strings.Contains(err.Error(), row.says) {
				t.Errorf("the refusal %q does not say %q", err, row.says)
			}
			if strings.Contains(err.Error(), adaToken) {
				t.Errorf("the refusal %q quotes the token", err)
			}
		})
	}
}

// TestRosteredIsTheIssuersRosteredNamespaces: a subject is a person pod's account only for the
// named issuer and in a namespace the rosters name, and only as a ServiceAccount.
func TestRosteredIsTheIssuersRosteredNamespaces(t *testing.T) {
	r := newRig()
	for _, row := range []struct {
		issuer, subject string
		want            bool
	}{
		{cluster, session, true},
		{cluster, "system:serviceaccount:research:agent-session", true},
		{cluster, "system:serviceaccount:engineering:default", false},
		{cluster, "system:serviceaccount:engineering:fans", false},
		{otherIssuer, session, false},
		{cluster, "system:serviceaccount:trial:agent-session", false},
		{cluster, "system:serviceaccount:legion:agent-session", false},
		{cluster, "engineering:agent-session", false},
		{cluster, "system:serviceaccount:engineering", false},
	} {
		if got := r.persons.Rostered(row.issuer, row.subject); got != row.want {
			t.Errorf("Rostered(%s, %s) = %v, want %v", row.issuer, row.subject, got, row.want)
		}
	}
	var none *podperson.Persons
	if none.Rostered(cluster, session) {
		t.Error("nil Persons rosters an account; want none")
	}
}

// TestAdmitsIsTheRosterGroupNow: Admits asks the roster group of the subject's namespace about the
// person as it is now, and a stale group admits nobody.
func TestAdmitsIsTheRosterGroupNow(t *testing.T) {
	r := newRig()
	if !r.persons.Admits(cluster, session, "ada@example.com") {
		t.Fatal("Admits(engineering, ada) = false, want true")
	}
	if r.persons.Admits(cluster, session, "grace@example.com") {
		t.Error("Admits(engineering, grace) = true, want false: engineering's roster does not list her")
	}
	if r.persons.Admits(otherIssuer, session, "ada@example.com") {
		t.Error("Admits(another issuer's engineering, ada) = true, want false")
	}
	r.groups.Drop(engineering, "ada@example.com")
	if r.persons.Admits(cluster, session, "ada@example.com") {
		t.Error("Admits(engineering, ada) after the group dropped her = true, want false")
	}
	r.groups.Set(engineering, "ada@example.com")
	r.groups.MarkStale(engineering)
	if r.persons.Admits(cluster, session, "ada@example.com") {
		t.Error("Admits(engineering, ada) with a stale group = true, want false")
	}
}

// TestNotRosteredSaysWhichRuleTheAccountFails: for an account that is no person's pod's, the reason
// names the one rule it fails, so an operator reading a refused login sees which: another cluster's
// token, a namespace no roster names, or another account of a role namespace. A person's pod's
// account has no reason.
func TestNotRosteredSaysWhichRuleTheAccountFails(t *testing.T) {
	r := newRig()
	for _, row := range []struct {
		name, issuer, subject string
		says                  []string
	}{
		{"a token of another cluster", otherIssuer, session, []string{otherIssuer, cluster, "BROKER_PERSON_POD_ISSUER"}},
		{"a namespace no roster names", cluster, "system:serviceaccount:legion:agent-session", []string{`"legion"`, podperson.RosterSetting}},
		{"another account of a role namespace", cluster, "system:serviceaccount:engineering:fans", []string{"system:serviceaccount:engineering:fans", podperson.SessionAccount}},
		{"no ServiceAccount", cluster, "google:robot@example.com", []string{"no Kubernetes ServiceAccount"}},
	} {
		got := r.persons.NotRostered(row.issuer, row.subject)
		for _, want := range row.says {
			if !strings.Contains(got, want) {
				t.Errorf("%s: NotRostered(%s, %s) = %q, want it to say %s", row.name, row.issuer, row.subject, got, want)
			}
		}
	}
	if got := r.persons.NotRostered(cluster, session); got != "" {
		t.Errorf("NotRostered(a person's pod's account) = %q, want no reason", got)
	}
	var none *podperson.Persons
	if got := none.NotRostered(cluster, session); !strings.Contains(got, podperson.RosterSetting) {
		t.Errorf("NotRostered(no rosters) = %q, want it to name %s", got, podperson.RosterSetting)
	}
}

// TestAdmitAnswersOnceWithItsReason: Admit is the one answer of the roster about a person's pod: nil
// for a person a fresh read lists; ErrNotEntitled, final, for one a fresh read does not list;
// ErrRosterUnavailable for a group with no fresh read, whoever the person; ErrNotRostered for an
// account that is no person's pod's. Each refusal names the group, the namespace and the person,
// or the rule the account fails.
func TestAdmitAnswersOnceWithItsReason(t *testing.T) {
	r := newRig()
	if err := r.persons.Admit(cluster, session, "ada@example.com"); err != nil {
		t.Fatalf("Admit(engineering, ada, listed) = %v, want nil", err)
	}
	check := func(name string, err, want error, says ...string) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("Admit(%s) = %v, want %v", name, err, want)
		}
		for _, word := range says {
			if !strings.Contains(err.Error(), word) {
				t.Errorf("Admit(%s) = %q, want it to say %s", name, err, word)
			}
		}
	}
	notListed := r.persons.Admit(cluster, session, "grace@example.com")
	check("engineering, grace, not listed", notListed, podperson.ErrNotEntitled, engineering, `"engineering"`, "grace@example.com", "does not list")
	if errors.Is(notListed, podperson.ErrRosterUnavailable) {
		t.Errorf("Admit(engineering, grace, not listed) = %v; a fresh read's refusal is no ErrRosterUnavailable", notListed)
	}
	check("legion's agent-session", r.persons.Admit(cluster, "system:serviceaccount:legion:agent-session", "ada@example.com"), podperson.ErrNotRostered, `"legion"`)
	r.groups.MarkStale(engineering)
	stale := r.persons.Admit(cluster, session, "ada@example.com")
	check("engineering, ada, stale", stale, podperson.ErrRosterUnavailable, engineering, `"engineering"`, "ada@example.com")
	if errors.Is(stale, podperson.ErrNotEntitled) {
		t.Errorf("Admit(engineering, ada, stale) = %v; a stale read's refusal is no ErrNotEntitled", stale)
	}
}

// TestAnAccountASettingNamesIsNoPersonsPod: an account a setting names (Named) is that setting's,
// never a person's pod's, whatever its namespace: Rostered refuses it with the setting's reason,
// and PersonOfPod refuses its token as ErrNotRostered without asking the cluster, so the token
// exchange, which keys on PersonOfPod alone, answers no person for an account BROKER_SERVICES
// binds. The control: with no Named, the same account and token are the pod owner's.
func TestAnAccountASettingNamesIsNoPersonsPod(t *testing.T) {
	r := newRig()
	if !r.persons.Rostered(cluster, session) || r.persons.NotRostered(cluster, session) != "" {
		t.Fatalf("Rostered(engineering's agent-session, no Named) = %v, %q; want a person's pod's account", r.persons.Rostered(cluster, session), r.persons.NotRostered(cluster, session))
	}
	if person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod()); err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPod(ada's pod, no Named) = %q, %v; want ada@example.com", person, err)
	}
	const why = "BROKER_SERVICES binds it to the service legion-daemon"
	r.persons.Named = map[string]string{session: why}
	if r.persons.Rostered(cluster, session) {
		t.Error("Rostered(an account a setting names) = true, want false")
	}
	if got := r.persons.NotRostered(cluster, session); got != why {
		t.Errorf("NotRostered(an account a setting names) = %q, want the setting's reason", got)
	}
	reviews := len(r.cluster.reviewed)
	person, err := r.persons.PersonOfPod(t.Context(), adaToken, adaPod())
	if !errors.Is(err, podperson.ErrNotRostered) || person != "" || !strings.Contains(err.Error(), why) {
		t.Fatalf("PersonOfPod(ada's pod, its account bound by BROKER_SERVICES) = %q, %v; want no person and ErrNotRostered saying %q", person, err, why)
	}
	if len(r.cluster.reviewed) != reviews {
		t.Errorf("PersonOfPod asked the cluster about an account a setting names; want no TokenReview")
	}
	if got := r.persons.NotRostered(cluster, "system:serviceaccount:legion:agent-session"); !strings.Contains(got, `"legion"`) {
		t.Errorf("NotRostered(a namespace no roster names, no setting naming it) = %q, want the roster's reason", got)
	}
}

// TestRosterGroupsIsEachGroupOnce: the groups the reader must read beside the policy's.
func TestRosterGroupsIsEachGroupOnce(t *testing.T) {
	rosters := map[string]string{"engineering": engineering, "research": research, "platform": engineering}
	if got, want := podperson.RosterGroups(rosters), []string{engineering, research}; !slices.Equal(got, want) {
		t.Fatalf("RosterGroups(%v) = %v, want %v", rosters, got, want)
	}
}

// TestParseRosters reads <namespace>=<group> entries and refuses what it cannot read, naming the
// setting and the entry.
func TestParseRosters(t *testing.T) {
	got, err := podperson.ParseRosters(" engineering=" + engineering + "\nresearch=" + research + " ")
	if err != nil || len(got) != 2 || got["engineering"] != engineering || got["research"] != research {
		t.Fatalf("ParseRosters = %v, %v; want engineering and research", got, err)
	}
	if got, err := podperson.ParseRosters(""); err != nil || got != nil {
		t.Fatalf("ParseRosters(\"\") = %v, %v; want nil", got, err)
	}
	for _, row := range []struct{ value, says string }{
		{"engineering", "<namespace>=<group address>"},
		{"engineering=" + engineering + "=x", "<namespace>=<group address>"},
		{"=" + engineering, "<namespace>=<group address>"},
		{"Engineering=" + engineering, "names no Kubernetes namespace"},
		{"engineering=Engineering@example.com", "lowercase email"},
		{"engineering=group:" + engineering, "lowercase email"},
		{"engineering=" + engineering + " engineering=" + research, "twice"},
		{"trial=trial@example.com", "trial"},
	} {
		if _, err := podperson.ParseRosters(row.value); err == nil || !strings.Contains(err.Error(), podperson.RosterSetting) || !strings.Contains(err.Error(), row.says) {
			t.Errorf("ParseRosters(%q) = %v; want a refusal naming %s and saying %q", row.value, err, podperson.RosterSetting, row.says)
		}
	}
}
