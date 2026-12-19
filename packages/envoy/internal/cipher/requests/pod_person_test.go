// pod_person_test.go drives a person's pod of a role namespace (podperson), enrolled under its
// login as the person its owner label named. An enrolled pod's calls prove its enrollment key
// alone, never its login, so each decision here asks again whether the pod acts for its person:
// while the roster group of its namespace lists them in a fresh read, it does, and from the call
// after the roster drops them, or its read goes stale, it acts for no person, though it enrolled
// before.
package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/oidc"
)

// TestAPersonsPodActsForItsOwnerOnlyWhileTheRosterListsThem: two pods of engineering's one
// account, one fixtureOperator's and one otherPerson's, enrolled under the person login service.
// fixtureOperator's acts for fixtureOperator while engineering's roster lists them, and for no
// person once it drops them or its read goes stale; otherPerson's, whom the roster never listed,
// acts for no person. The control: a pod of an account BROKER_POD_OPERATORS maps acts for its
// person whatever the roster says, since the roster holds person pods of role namespaces alone.
func TestAPersonsPodActsForItsOwnerOnlyWhileTheRosterListsThem(t *testing.T) {
	t.Parallel()
	const roster = "engineering@example.com"
	m, _, _, _ := newFixture(t)
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: "https://central.issuer.example"}}
	directory := groupstest.New()
	directory.Set(roster, fixtureOperator)
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": roster}, Domain: "example.com", Groups: directory,
	}
	m.Persons.PodOperators = map[string]string{samisPod.account: samisPod.person}
	const account = "system:serviceaccount:engineering:agent-session"
	owned, _ := personPod{person: fixtureOperator, service: podperson.LoginService, account: account}.enroll(t, m.Store, "pod-owned-"+t.Name())
	others, _ := personPod{person: otherPerson, service: podperson.LoginService, account: account}.enroll(t, m.Store, "pod-others-"+t.Name())
	mapped, _ := samisPod.enroll(t, m.Store, "pod-mapped-"+t.Name())

	actsFor := func(enrollment string) string {
		t.Helper()
		row, err := m.enrollment(t.Context(), enrollment)
		if err != nil {
			t.Fatalf("read enrollment %s: %v", enrollment, err)
		}
		return deref(m.operatorOf(row))
	}
	if got := actsFor(owned); got != fixtureOperator {
		t.Fatalf("%s's pod, the roster listing them, acts for %q, want %s", fixtureOperator, got, fixtureOperator)
	}
	if got := actsFor(others); got != "" {
		t.Fatalf("%s's pod, whom engineering's roster does not list, acts for %q, want no person", otherPerson, got)
	}
	directory.Drop(roster, fixtureOperator)
	if got := actsFor(owned); got != "" {
		t.Fatalf("%s's pod, enrolled while the roster listed them and it no longer does, acts for %q, want no person", fixtureOperator, got)
	}
	if got := actsFor(mapped); got != fixtureOperator {
		t.Fatalf("the pod of the account BROKER_POD_OPERATORS maps, the roster not listing %s, acts for %q, want %s", fixtureOperator, got, fixtureOperator)
	}
	directory.Set(roster, fixtureOperator)
	directory.MarkStale(roster)
	if got := actsFor(owned); got != "" {
		t.Fatalf("%s's pod, the roster's read stale, acts for %q, want no person", fixtureOperator, got)
	}
	directory.Set(roster, fixtureOperator)
	if got := actsFor(owned); got != fixtureOperator {
		t.Fatalf("%s's pod, the roster listing them again, acts for %q, want %s", fixtureOperator, got, fixtureOperator)
	}
}
