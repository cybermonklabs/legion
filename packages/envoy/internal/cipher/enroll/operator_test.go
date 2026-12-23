package enroll

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// EnrollmentOperator reports the recorded person even after revocation. A service
// pod has no person, and an ID with no record returns ErrNoEnrollment.
func TestEnrollmentOperatorIsThePersonAnEnrollmentActsFor(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str(aliceLogin), nil, "devbox")
	session, err := svc.Create(ctx, cred,
		Enrollment{Kind: "session", RuntimeID: "box-alice", Thumbprint: "tp-box-alice"})
	if err != nil {
		t.Fatalf("Create(alice's session): %v", err)
	}
	issuer, key := withPodVerifier(t, svc)
	daemon := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	pod, err := svc.Create(ctx, daemon, Enrollment{
		Kind: "pod", RuntimeID: "pod-operator-1", Thumbprint: "tp-pod-operator",
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-operator-1"),
	})
	if err != nil {
		t.Fatalf("Create(pod): %v", err)
	}
	want := func(enr Enrollment, operator, when string) {
		t.Helper()
		if got, err := svc.EnrollmentOperator(ctx, enr.ID.String()); err != nil || got != operator {
			t.Fatalf("EnrollmentOperator(%s) %s = %q, %v; want %q", enr.RuntimeID, when, got, err, operator)
		}
	}
	want(session, aliceLogin, "live")
	want(pod, "", "live")
	if err := svc.Revoke(ctx, daemon, pod.ID.String(), "test"); err != nil {
		t.Fatalf("Revoke(pod): %v", err)
	}
	want(pod, "", "once ended")
	if err := svc.Revoke(ctx, cred, session.ID.String(), "test"); err != nil {
		t.Fatalf("Revoke(session): %v", err)
	}
	want(session, aliceLogin, "once ended")

	missing := uuid.NewString()
	if got, err := svc.EnrollmentOperator(ctx, missing); !errors.Is(err, ErrNoEnrollment) || got != "" {
		t.Fatalf("EnrollmentOperator(%s), an id no row has = %q, %v; want ErrNoEnrollment", missing, got, err)
	}
}
