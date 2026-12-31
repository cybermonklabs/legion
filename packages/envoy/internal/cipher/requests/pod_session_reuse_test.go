package requests

import (
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/groups/groupstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheRolePodASessionMovedIntoGetsTheGrantItsPersonApprovedOnTheBox: a person's box session
// holds a grant the person approved of their own human-tier secret, whose requesters tag names
// them. The session moves into a pod of a role namespace that the pod's cluster proves runs it, and
// enroll.Create's adoption hands the pod the box's rows (moveSession stands in for it, as in
// moved_session_test.go). The pod's ask for the same name for the same lifetime is answered with
// that grant, which releases to the pod, and no second card is opened.
func TestTheRolePodASessionMovedIntoGetsTheGrantItsPersonApprovedOnTheBox(t *testing.T) {
	t.Parallel()
	const (
		roster     = "engineering@example.com"
		centralURL = "https://central.issuer.example"
		session    = "019a0000-0000-7000-8000-0000000000aa"
	)
	ctx := testwait.Context(t)
	m, _, _ := newPersonPodFixture(t)
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: centralURL}}
	directory := groupstest.New()
	directory.Set(roster, fixtureOperator)
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": roster}, Domain: "example.com", Groups: directory,
	}
	box, boxKey := newEnrollment(t, m.Store, "session", "box-"+uuid.NewString(), new(fixtureOperator), nil)
	rolePod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}
	pod, podKey := rolePod.enrollAs(t, m.Store, "pod-"+uuid.NewString(), centralURL)
	for _, id := range []string{box, pod} {
		if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id=$2, carry_principal=$3 where id=$1`,
			id, session, exchange.PersonPrincipal(fixtureOperator)); err != nil {
			t.Fatalf("name enrollment %s for the session %s: %v", id, session, err)
		}
	}

	req, err := m.Create(ctx, fixturePrincipal(t, m, box), signRequestFor(t, m, boxKey, anHour, personPodListedHuman), "")
	if err != nil {
		t.Fatalf("Create(%s) from %s's box: %v", personPodListedHuman, fixtureOperator, err)
	}
	grant := approveAsPerson(t, m, req)
	moveSession(t, m, box, pod)

	again, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequestFor(t, m, podKey, anHour, personPodListedHuman), "")
	if err != nil || again.ID != req.ID || again.State != "granted" || again.GrantID == nil || *again.GrantID != grant {
		t.Fatalf("Create(%s) from the role pod the session moved into = %+v, %v; want request %s and its grant %s back", personPodListedHuman, again, err, req.ID, grant)
	}
	if requests, grants, records := heldRows(t, m); requests != 1 || grants != 1 || records != 1 {
		t.Fatalf("the broker holds %d requests, %d grants and %d records; want one of each: the pod asked for what its session holds", requests, grants, records)
	}
	if released, err := m.Values(ctx, grant, pod, ReleaseCall{}); err != nil || released.Values[personPodListedHuman] != listedValue {
		t.Fatalf("Values(grant %s) from the role pod = %v; want %s released with its stored value", grant, err, personPodListedHuman)
	}
}
