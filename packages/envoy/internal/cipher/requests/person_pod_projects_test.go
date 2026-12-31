package requests

import (
	"crypto/ecdsa"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// personPodNaming is newProjectFixture with samisPod's account mapped to its person, the fixture's
// operator, whom PRIV's access list names, on a broker whose exchange entries are entries. It enrols
// one pod of that account, whose enrollment names projects, and answers the Machine, the pod's
// enrollment id and its signing key.
func personPodNaming(t *testing.T, podUID string, entries []kubernetes.AccountEntry, projects ...string) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	set, err := kubernetesPolicy(entries)
	if err != nil {
		t.Fatalf("the exchange's listed identities: %v", err)
	}
	m.Exchange = set
	m.Persons.PodOperators = map[string]string{samisPod.account: samisPod.person}
	pod, key := samisPod.enroll(t, m.Store, podUID)
	nameProjects(t, m, pod, projects...)
	return m, pod, key
}

// TestAPersonsPodNamingAPrivateProjectGetsItsSecretWhileItsPersonSeesIt: sami's pod, whose account
// an operator's entry maps to PRIV and whose enrollment names PRIV, is granted PRIV_KEY at once and
// released its value, as sami's session naming PRIV is. Once PRIV's access list no longer names
// sami, the next release ends the grant for good, as it ends a session's. The same account's pod
// naming no project is denied PRIV_KEY project-not-named, though PRIV's list names sami (control).
func TestAPersonsPodNamingAPrivateProjectGetsItsSecretWhileItsPersonSeesIt(t *testing.T) {
	t.Parallel()
	entries := []kubernetes.AccountEntry{{Account: samisPod.account, Project: privProject, Person: samisPod.person}}
	m, pod, key := personPodNaming(t, "pod-sami-priv", entries, privProject)
	_, grantID := grantOf(t, m, pod, key, "read it", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) to sami's pod naming PRIV = %v, %v; want its value", release.Values, err)
	}

	answerFrom(t, m, map[string]projectaccesstest.Row{
		privProject: {Visibility: "private", Owner: otherPerson, Listed: []string{insider}},
		teamProject: publicTeam,
	})
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values of grant %s once PRIV's list no longer names %s = %v, %v; want ErrGrantNotLive", grantID, samisPod.person, release.Values, err)
	}
	if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
		t.Fatalf("grant %s revoked by %q, want %q", grantID, by, GrantEndedActor)
	}

	other, unnamed, unnamedKey := personPodNaming(t, "pod-sami-none", entries)
	request, err := other.Create(t.Context(), fixturePrincipal(t, other, unnamed), signRequest(t, other, unnamedKey, "read it", "PRIV_KEY"), "")
	deniedFor(t, "a request for PRIV_KEY from sami's pod naming no project", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
}

// TestAnUnmappedPersonsPodNamesNoListOfItsOwn: the record of a request of sami's pod, its enrollment
// naming PRIV, names PRIV among its session's projects. Once BROKER_POD_OPERATORS drops the pod's
// account, the pod acts for no person, so it names what a pod of no person names: its operator
// entry's project, and here no entry maps the account. The record then names no project.
// If this test fails because it is brittle, delete it.
func TestAnUnmappedPersonsPodNamesNoListOfItsOwn(t *testing.T) {
	t.Parallel()
	m, pod, key := personPodNaming(t, "pod-sami-unmapped", nil, privProject)
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "rotate the vendor key", "SHARED_KEY"), "")
	if err != nil || request.RecordID == nil {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want pending", request, err)
	}
	named := func() []string {
		t.Helper()
		detail, err := m.ReadRecord(t.Context(), *request.RecordID)
		if err != nil {
			t.Fatalf("ReadRecord(%s): %v", *request.RecordID, err)
		}
		return detail.SessionProjects
	}
	if got := named(); !slices.Equal(got, []string{privProject}) {
		t.Fatalf("the record of the pod's request names the session's projects %v; want [%s]", got, privProject)
	}
	delete(m.Persons.PodOperators, samisPod.account)
	if got := named(); len(got) != 0 {
		t.Fatalf("the record names the session's projects %v once the setting drops %s; want none", got, samisPod.account)
	}
}

// TestAnUnmappedPersonsPodKeepsNoGrantOfItsOwnList: once BROKER_POD_OPERATORS drops the account of
// sami's pod, the pod acts for no person, and its project is its entry's, checked against the person
// whom the entry names. That is mallory by then, whom PRIV's list does not name, so the next release
// ends the grant for good.
func TestAnUnmappedPersonsPodKeepsNoGrantOfItsOwnList(t *testing.T) {
	t.Parallel()
	entry := kubernetes.AccountEntry{Account: samisPod.account, Project: privProject, Person: samisPod.person}
	m, pod, key := personPodNaming(t, "pod-sami-dropped", []kubernetes.AccountEntry{entry}, privProject)
	_, grantID := grantOf(t, m, pod, key, "read it", "PRIV_KEY")
	entry.Person = outsider
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{entry})
	if err != nil {
		t.Fatalf("the exchange's listed identities: %v", err)
	}
	m.Exchange = set
	delete(m.Persons.PodOperators, samisPod.account)
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values of grant %s once the setting drops %s = %v, %v; want ErrGrantNotLive", grantID, samisPod.account, release.Values, err)
	}
	if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
		t.Fatalf("grant %s revoked by %q, want %q", grantID, by, GrantEndedActor)
	}
}
