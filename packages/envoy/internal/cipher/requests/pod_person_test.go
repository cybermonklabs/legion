// pod_person_test.go drives a person's pod of a role namespace (podperson), enrolled under its
// login as the person its owner label named. An enrolled pod's calls prove its enrollment key
// alone, never its login, so each decision here asks again whether the pod acts for its person:
// while the roster group of its namespace lists them in a fresh read, it does, and from the call
// after the roster drops them, or its read goes stale, it acts for no person, though it enrolled
// before.
package requests

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

// enrollAs inserts the rows a pod's token login and enrolment write, as the enroll service writes
// them: the launcher credential with p.person as its operator, p.service as its service, p.account
// as its subject, issuer as its issuer and podUID as its pod, and the live pod enrollment under it
// with p.person as its operator, p.account as its subject, issuer as its issuer, and the person's
// principal as its owner (enroll's ownerKey). It answers the enrollment's id and its signing key.
func (p personPod) enrollAs(t *testing.T, st *store.Store, podUID, issuer string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate enrollment key: %v", err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	host := strings.ReplaceAll(strings.TrimPrefix(p.account, "system:serviceaccount:"), ":", "/")
	credentialID := uuid.New()
	if _, err := st.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, service, host, subject, issuer, pod_uid, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,'{}'::jsonb, now() + interval '1 hour')`, credentialID, p.person, p.service, host, p.account, issuer, podUID, uuid.NewString()); err != nil {
		t.Fatalf("insert the launcher credential of %s's pod %s: %v", p.person, podUID, err)
	}
	id := uuid.NewString()
	if _, err := st.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, issuer, owner, launcher_credential_id, lease_expires_at)
		values ($1,'pod',$2,$3,$4,$5,$6,$7,$8, now() + interval '1 hour')`, id, podUID, p.person, thumbprint, p.account, issuer, exchange.PersonPrincipal(p.person), credentialID); err != nil {
		t.Fatalf("insert the enrollment of %s's pod %s: %v", p.person, podUID, err)
	}
	return id, key
}

// TestAPersonsPodIsItsPersonsAtEveryRead: a pod of a role namespace acts for its person at every
// read of the request machine, as a pod of an account BROKER_POD_OPERATORS maps does (the control):
// its owner is its person's (EnrollmentOwner, and OwnerAndState of its request, the columns Cancel
// reads), its grant is on its person's Live grants (GrantsForApprover), and its person may end that
// grant, which withholds its names from the pod (RevokeByApprover). The person pods' issuer is not
// the first of m.Issuers, so a read that leaves out the enrollment's issuer, which answers the
// first issuer, or the login's service, fails each check for the role pod.
func TestAPersonsPodIsItsPersonsAtEveryRead(t *testing.T) {
	t.Parallel()
	const (
		roster     = "engineering@example.com"
		centralURL = "https://central.issuer.example"
	)
	m, _, _ := newPersonPodFixture(t)
	m.Issuers = []oidc.NamedIssuer{{Name: "elsewhere", URL: "https://elsewhere.issuer.example"}, {Name: "central", URL: centralURL}}
	directory := groupstest.New()
	directory.Set(roster, otherPerson)
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": roster}, Domain: "example.com", Groups: directory,
	}
	for _, pod := range []struct {
		name string
		of   personPod
	}{
		{"a pod of a role namespace", personPod{person: otherPerson, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}},
		{"the control: a pod of an account BROKER_POD_OPERATORS maps", samisPod},
	} {
		t.Run(pod.name, func(t *testing.T) {
			ctx := t.Context()
			enr, key := pod.of.enrollAs(t, m.Store, "pod-"+uuid.NewString(), centralURL)
			want := exchange.PersonPrincipal(pod.of.person)
			if owner, err := m.EnrollmentOwner(ctx, enr); err != nil || owner != want {
				t.Fatalf("EnrollmentOwner(%s's pod) = %q, %v; want %q", pod.of.person, owner, err, want)
			}
			req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "needs the shared token", personPodShared), "")
			if err != nil || req.State != "granted" || req.GrantID == nil {
				t.Fatalf("Create(%s) from %s's pod = %+v, %v; want it granted", personPodShared, pod.of.person, req, err)
			}
			if owner, _, _, err := m.OwnerAndState(ctx, req.ID); err != nil || owner != want {
				t.Fatalf("OwnerAndState(the pod's request) = %q, %v; want %q", owner, err, want)
			}
			// A box session of the same person reads the pod's request: GET /v1/requests/{id} and
			// Cancel ask HideRequestFromSession first for a session that does not hold the request,
			// which reads the box's own credential columns.
			box, _ := newEnrollment(t, m.Store, "session", "box-"+uuid.NewString(), new(pod.of.person), nil)
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set owner=$2 where id=$1`, box, want); err != nil {
				t.Fatalf("record owner %s on %s's box: %v", want, pod.of.person, err)
			}
			if err := m.HideRequestFromSession(ctx, req.ID, box); err != nil {
				t.Fatalf("HideRequestFromSession(the pod's request, %s's box) = %v; want nil: the box reads its person's pod's request", pod.of.person, err)
			}
			if !listsGrant(t, m, pod.of.person, *req.GrantID) {
				t.Fatalf("GrantsForApprover(%s) does not list grant %s of their own pod", pod.of.person, *req.GrantID)
			}
			if err := m.RevokeByApprover(ctx, *req.GrantID, pod.of.person, "human:"+pod.of.person); err != nil {
				t.Fatalf("RevokeByApprover(the pod's grant, by %s) = %v; want it ended", pod.of.person, err)
			}
			var withheld int
			if err := m.Store.Pool.QueryRow(ctx, `select count(*) from withheld_secrets where enrollment_id=$1 and name=$2`, enr, personPodShared).Scan(&withheld); err != nil || withheld != 1 {
				t.Fatalf("withheld %s from the pod %d times, %v; want once", personPodShared, withheld, err)
			}
		})
	}
}

// TestTheAirlockCarriesNoGrantOfAPersonsPodTheRosterRefuses: the airlock proxy reads a grant's
// enrollment again at each connection, and a person's pod's grants are carried only while the
// pod acts for its person. A pod of engineering's account, enrolled for fixtureOperator, holds a
// grant the proxy carries; once a fresh read of engineering's roster drops fixtureOperator, a
// connection on the grant's placeholder and the read of the enrollment's grants are both refused,
// ErrGrantNotLive for a pod that acts for nobody. While the roster's read is stale, both are
// refused podperson.ErrRosterUnavailable, which the proxy answers 503, and never ErrGrantNotLive.
// The grant is left live throughout, so it is carried again once a fresh read lists the person.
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
	directory.MarkStale(roster)
	conn, err := m.AirlockConnection(ctx, placeholder)
	grants, listErr := m.ProxyGrantsOfEnrollment(ctx, enr, "", []string{"AWS_KEY"})
	if !errors.Is(err, podperson.ErrRosterUnavailable) || errors.Is(err, ErrGrantNotLive) ||
		!errors.Is(listErr, podperson.ErrRosterUnavailable) || errors.Is(listErr, ErrGrantNotLive) || len(grants) != 0 {
		t.Fatalf("with the roster stale: AirlockConnection = %+v, %v; ProxyGrantsOfEnrollment = %v, %v; want both podperson.ErrRosterUnavailable and not ErrGrantNotLive", conn, err, grantIDs(grants), listErr)
	}
	directory.Set(roster, fixtureOperator)
	if !carried() {
		t.Fatal("the airlock refused the grant once a fresh read listed its person again; want it carried")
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
	row, err := m.enrollment(t.Context(), owned)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.requester(t.Context(), m.Store.Pool, row, projectFacts{}); !errors.Is(err, podperson.ErrRosterUnavailable) {
		t.Fatalf("requester(the role pod, roster stale) = %v; want ErrRosterUnavailable, not a decision for an unmapped pod", err)
	}
	directory.Set(roster, fixtureOperator)
	if got := actsFor(owned); got != fixtureOperator {
		t.Fatalf("%s's pod, the roster listing them again, acts for %q, want %s", fixtureOperator, got, fixtureOperator)
	}
}
