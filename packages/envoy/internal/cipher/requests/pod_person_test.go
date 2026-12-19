// pod_person_test.go drives a person's pod of a role namespace (podperson), enrolled under its
// login as the person its owner label named. An enrolled pod's calls prove its enrollment key
// alone, never its login, so each decision here asks again whether the pod acts for its person:
// while the roster group of its namespace lists them in a fresh read, it does, and from the call
// after the roster drops them, or its read goes stale, it acts for no person, though it enrolled
// before.
package requests

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// TestTheAirlockCarriesNoGrantOfAPersonsPodTheRosterRefuses: the airlock proxy reads a grant's
// enrollment again at each connection, and a person's pod's grants are carried only while the
// pod acts for its person. A pod of engineering's account, enrolled for fixtureOperator, holds a
// grant the proxy carries; once engineering's roster drops fixtureOperator, a connection on the
// grant's placeholder and the read of the enrollment's grants are both refused, ErrGrantNotLive
// for a pod that acts for nobody, and the grant is left live, so it is carried again once the
// roster lists the person again (a stale read recovers).
func TestTheAirlockCarriesNoGrantOfAPersonsPodTheRosterRefuses(t *testing.T) {
	t.Parallel()
	const roster = "engineering@example.com"
	ctx := t.Context()
	m, _, _, _ := newPlaceholderFixture(t, bound(rule("AWS_KEY", "aws")))
	retag(t, m, policytest.Secret("AWS_KEY", policy.OwnerShared, policy.TierAgent, `{"acc`+`ess_key_id":"AKI`+`AONE","sec`+`ret_acc`+`ess_key":"real-secret"}`))
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: "https://central.issuer.example"}}
	directory := groupstest.New()
	directory.Set(roster, fixtureOperator)
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": roster}, Domain: "example.com", Groups: directory,
	}
	pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}
	enr, key := pod.enroll(t, m.Store, "pod-"+t.Name())
	_, grantID := grantOf(t, m, enr, key, "carried by the airlock", "AWS_KEY")
	release, err := m.Values(ctx, grantID, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
		t.Fatalf("Values(AWS_KEY) = %+v, %v; want a placeholder release", release, err)
	}
	placeholder := release.Airlock.ProxyPassword
	carried := func() bool {
		t.Helper()
		conn, err := m.AirlockConnection(ctx, placeholder)
		grants, listErr := m.ProxyGrantsOfEnrollment(ctx, enr, "", []string{"AWS_KEY"})
		switch {
		case err == nil && listErr == nil && conn.GrantID == grantID && slices.Equal(grantIDs(grants), []string{grantID}):
			return true
		case errors.Is(err, ErrGrantNotLive) && errors.Is(err, errPersonPodActsForNobody) &&
			errors.Is(listErr, ErrGrantNotLive) && errors.Is(listErr, errPersonPodActsForNobody) && len(grants) == 0:
			return false
		}
		t.Fatalf("AirlockConnection = %+v, %v; ProxyGrantsOfEnrollment = %v, %v; want both carried, or both refused for a pod that acts for nobody", conn, err, grantIDs(grants), listErr)
		return false
	}
	if !carried() {
		t.Fatal("the airlock refused the grant while engineering's roster lists its person; want it carried")
	}
	directory.Drop(roster, fixtureOperator)
	if carried() {
		t.Fatal("the airlock carried the grant after engineering's roster dropped its person; want it refused")
	}
	var revoked bool
	if err := m.Store.Pool.QueryRow(ctx, `select revoked_at is not null from grants where id=$1`, grantID).Scan(&revoked); err != nil || revoked {
		t.Fatalf("grant %s revoked = %t, %v after the roster refused its person; want it left live", grantID, revoked, err)
	}
	directory.Set(roster, fixtureOperator)
	if !carried() {
		t.Fatal("the airlock refused the grant once engineering's roster listed its person again; want it carried")
	}
}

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
