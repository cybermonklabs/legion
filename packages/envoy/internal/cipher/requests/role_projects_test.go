package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// recordRoleProjects writes what enroll.Service.Create records for a pod whose roles covered
// projects under the exchange family (enrollments.role_projects); nil writes the null of a pod
// enrolled without that family.
func recordRoleProjects(t *testing.T, m *Machine, enrollmentID string, projects []string) {
	t.Helper()
	if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set role_projects=$2 where id=$1`, enrollmentID, projects); err != nil {
		t.Fatalf("record the pod's role projects: %v", err)
	}
}

// mapAccount replaces m's exchange set with one entry that maps account to project, for insider.
func mapAccount(t *testing.T, m *Machine, account, project string) {
	t.Helper()
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: account, Project: project, Person: insider}})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	m.Exchange = set
}

// TestUnderTheExchangeFamilyAPodNamesNoProjectItsEntryGainedAfterItEnrolled: a pod's roles
// covered TEAM, the project its entry mapped it to when it enrolled. The entry then maps it to
// PRIV. Under the exchange family the pod names only what its roles covered, so it is denied
// PRIV_KEY project-not-named; with PRIV recorded as covered it is granted and released PRIV_KEY.
func TestUnderTheExchangeFamilyAPodNamesNoProjectItsEntryGainedAfterItEnrolled(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	m.ExchangeFromRoles = true
	mapAccount(t, m, fixtureSubject, teamProject)
	pod, key := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-gained-"+t.Name())
	recordRoleProjects(t, m, pod, []string{teamProject})
	mapAccount(t, m, fixtureSubject, privProject)

	request, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "deploy", "PRIV_KEY"), "")
	deniedFor(t, "a request for PRIV_KEY from a pod whose entry gained PRIV after its roles covered TEAM", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)

	recordRoleProjects(t, m, pod, []string{privProject})
	_, grantID := grantOf(t, m, pod, key, "deploy", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("control, roles that covered PRIV: Values(PRIV_KEY) = %v, %v; want its value", release.Values, err)
	}
}

// TestUnderTheExchangeFamilyAPodEnrolledBeforeItNamesNoProject: a pod enrolled before the family
// turned on recorded no covered project, so under the family it names none of its entry's and is
// denied PRIV_KEY until it enrolls again.
func TestUnderTheExchangeFamilyAPodEnrolledBeforeItNamesNoProject(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	mapAccount(t, m, fixtureSubject, privProject)
	pod, key := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-before-"+t.Name())
	m.ExchangeFromRoles = true
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "deploy", "PRIV_KEY"), "")
	deniedFor(t, "a request for PRIV_KEY from a pod that recorded no covered project", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
}

// TestWithTheExchangeFamilyLeftOutAPodNamesWhatItsEntryNamesNow: the same pod and the same change
// of its entry as TestUnderTheExchangeFamilyAPodNamesNoProjectItsEntryGainedAfterItEnrolled, on a
// broker whose exchange family is left out or off. The recorded projects are not read, and the pod
// names what its entry names now, as it did before the role front: it is granted PRIV_KEY.
func TestWithTheExchangeFamilyLeftOutAPodNamesWhatItsEntryNamesNow(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	mapAccount(t, m, fixtureSubject, teamProject)
	pod, key := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-off-"+t.Name())
	recordRoleProjects(t, m, pod, []string{teamProject})
	mapAccount(t, m, fixtureSubject, privProject)
	if _, grantID := grantOf(t, m, pod, key, "deploy", "PRIV_KEY"); grantID == "" {
		t.Fatal("the pod of PRIV got no grant with the exchange family off")
	}
}

// TestUnderTheExchangeFamilyAPersonsPodNamesTheProjectsItNamed: a person's pod names the projects
// its enrollment named (enrollments.projects, principalOf), under the exchange family as before
// it. A role_projects value on its row, which no person's pod's enrollment writes, changes nothing.
func TestUnderTheExchangeFamilyAPersonsPodNamesTheProjectsItNamed(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	m.Persons.PodOperators = map[string]string{samisPod.account: samisPod.person}
	pod, key := samisPod.enroll(t, m.Store, "pod-sami-"+t.Name())
	nameProjects(t, m, pod, privProject)
	recordRoleProjects(t, m, pod, []string{teamProject})
	m.ExchangeFromRoles = true
	if got := fixturePrincipal(t, m, pod); got.Person != samisPod.person || len(got.Projects) != 1 || got.Projects[0] != privProject {
		t.Fatalf("the person's pod's principal = %+v; want %s and the project %s its enrollment named", got, samisPod.person, privProject)
	}
	_, grantID := grantOf(t, m, pod, key, "deploy", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) for the person's pod = %v, %v; want its value", release.Values, err)
	}
}
