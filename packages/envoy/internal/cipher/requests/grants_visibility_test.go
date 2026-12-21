// grants_visibility_test.go pins who sees automatic grants on the Live grants page: a grant is
// on the list of the person its session acts for now, and on no list where it acts for nobody.
package requests

import (
	"context"
	"slices"
	"testing"
)

// handLaunchedAccount is the ServiceAccount of a pod an operator launches by hand: it holds a
// machine login of its own, BROKER_SERVICES binds it for no service's pods, and so the pod reaches
// the shared agent-tier secrets and no service's.
const handLaunchedAccount = "system:serviceaccount:legion:k8s-session"

// TestAServicePodsAutomaticGrantIsOnNoPersonsGrantList: a service pod's automatic grant has no
// approver and its session acts for no person, so it is on nobody's grant list. The holding pod
// still releases it. The operator's own automatic grant stays on the operator's list alone.
func TestAServicePodsAutomaticGrantIsOnNoPersonsGrantList(t *testing.T) {
	t.Parallel()
	m, session, sessionKey, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()

	const podUID = "pod-uid-hand-launched"
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, handLaunchedAccount, podUID)
	auto, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, podKey, "the pod needs it", sharedToken), "")
	if err != nil || auto.State != "granted" || auto.GrantID == nil || auto.RecordID != nil {
		t.Fatalf("Create(the pod's request) = %+v, %v; want an automatic grant", auto, err)
	}
	own, err := m.Create(ctx, fixturePrincipal(t, m, session), signRequest(t, m, sessionKey, "the session needs it", "AUTO_TOKEN"), "")
	if err != nil || own.State != "granted" || own.GrantID == nil {
		t.Fatalf("Create(the operator's own request) = %+v, %v; want an automatic grant", own, err)
	}

	for _, viewer := range []string{operator, otherPerson, carol} {
		var want []string
		if viewer == operator {
			want = []string{*own.GrantID}
		}
		if listed := approverGrants(t, m, viewer); !slices.Equal(listed, want) {
			t.Fatalf("GrantsForApprover(%s) = %v; want %v, without the service pod's automatic grant %s", viewer, listed, want, *auto.GrantID)
		}
	}
	if release, err := m.Values(ctx, *auto.GrantID, pod, ReleaseCall{}); err != nil || release.Values[sharedToken] == "" {
		t.Fatalf("Values(the unlisted service pod grant %s) = %+v, %v; want its shared token still released", *auto.GrantID, release, err)
	}
}

// TestAGrantUnderNoServicesLoginStaysOffEveryoneElsesList: a pod no service's launcher enrolled
// holds an automatic grant with no approver and no operator. It is on nobody's list, just as a
// service pod's is. A grant on a person's own session stays that person's alone.
func TestAGrantUnderNoServicesLoginStaysOffEveryoneElsesList(t *testing.T) {
	t.Parallel()
	m, _, _, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()

	// A pod no service's launcher enrolled: no operator on the enrollment, no service on the
	// credential, and the policy gives it the shared agent-tier secret without asking.
	plain, plainKey := insertEnrollment(t, m.Store, "pod", "plain-pod-"+t.Name(), nil, nil, new(handLaunchedAccount))
	orphan, err := m.Create(ctx, fixturePrincipal(t, m, plain), signRequest(t, m, plainKey, "need it", sharedToken), "")
	if err != nil || orphan.GrantID == nil {
		t.Fatalf("Create(a pod no service's launcher enrolled) = %+v, %v; want an automatic grant", orphan, err)
	}

	// A box session of the operator's own machine: its credential names no service either.
	box, key := newEnrollment(t, m.Store, "session", "box-c-"+t.Name(), new(fixtureOperator), nil)
	auto, err := m.Create(ctx, fixturePrincipal(t, m, box), signRequest(t, m, key, "need it", sharedToken), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(the operator's session) = %+v, %v; want an automatic grant", auto, err)
	}

	if listed, err := m.GrantsForApprover(ctx, operator); err != nil || len(listed) != 1 || listed[0].GrantID != *auto.GrantID {
		t.Fatalf("GrantsForApprover(%s) = %+v, %v; want the operator's own grant alone", operator, listed, err)
	}
	for _, viewer := range []string{otherPerson, carol} {
		if listed, err := m.GrantsForApprover(ctx, viewer); err != nil || len(listed) != 0 {
			t.Fatalf("GrantsForApprover(%s) = %+v, %v; want nothing: neither grant names them as approver or current operator", viewer, listed, err)
		}
	}
}
