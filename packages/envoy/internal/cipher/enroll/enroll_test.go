package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testAudience = "broker"

var RequestsPendingEnder PendingEnder

func newService(t *testing.T, params ...string) *Service {
	t.Helper()
	return serviceOn(t, storetest.Open(t, params...))
}

func serviceOn(t testing.TB, st *store.Store) *Service {
	t.Helper()
	registry := registryOf(nil)
	svc, err := New(&Service{Store: st, Lease: time.Hour, Sessions: oauthstore.New(st.Pool), Subjects: registry, Policy: registry.Policy()}, RequestsPendingEnder)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc
}

type issuerTestKey struct {
	once sync.Once
	key  *oidctest.Key
}

func (k *issuerTestKey) publish(t *testing.T, issuer *oidctest.Issuer, kid string) *oidctest.Key {
	t.Helper()
	k.once.Do(func() { k.key = oidctest.NewKey(t, kid) })
	if k.key == nil {
		t.Fatalf("the test issuer's key %q could not be generated", kid)
	}
	issuer.Publish(k.key)
	return k.key
}

var podVerifierTestKey issuerTestKey

func withPodVerifier(t *testing.T, svc *Service) (*oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	issuer := oidctest.New(t)
	key := podVerifierTestKey.publish(t, issuer, "signing-key")
	svc.Issuers = []oidc.NamedIssuer{{URL: issuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{Issuers: svc.Issuers, WaitArm: testwait.BoundArm(t)})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	svc.Pod = pods.PodVerifier([]string{testAudience})
	return issuer, key
}

func mintPodToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, subject, podUID string) string {
	t.Helper()
	claims := issuer.Claims(subject, testAudience)
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	merged["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return issuer.Mint(t, key, merged)
}

func str(s string) *string { return &s }

func mintCredential(t *testing.T, svc *Service, operator, service *string, host string) Credential {
	t.Helper()
	return mintCredentialFrom(t, svc, operator, service, host, "")
}

func mintCredentialFrom(t *testing.T, svc *Service, operator, service *string, host, recordID string) Credential {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := (jose.JSONWebKey{Key: &key.PublicKey}).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.mintLauncherCredential(context.Background(), svc.Store.Pool, operator, service, host, thumbprint, jwk, recordID, time.Now().Add(time.Hour), store.IssuerSubject{}, nil)
	if err != nil {
		t.Fatalf("mintLauncherCredential: %v", err)
	}
	if operator != nil {
		operator = new(record.CanonicalLogin(*operator))
	}
	return Credential{ID: id, Operator: operator, Service: service, Host: host}
}

func TestAnOperatorCredentialEnrollsItsOwnOperator(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")

	for i, tc := range []struct {
		name   string
		stated *string
	}{
		{"the credential's email", str("ada@example.com")},
		{"that email in other casing", str(" Ada@Example.COM ")},
		{"no operator", nil},
	} {
		runtimeID := fmt.Sprintf("host-ada-%d", i)
		enr, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: runtimeID, Operator: tc.stated, Thumbprint: "tp-" + runtimeID})
		if err != nil {
			t.Fatalf("Create(stating %s): %v", tc.name, err)
		}
		if enr.ID == uuid.Nil || enr.Existing || enr.Operator == nil || *enr.Operator != "ada@example.com" {
			t.Fatalf("Create(stating %s) = %+v, want a fresh enrollment of ada@example.com", tc.name, enr)
		}
		stored, err := svc.Get(ctx, enr.ID.String())
		if err != nil || stored.Operator == nil || *stored.Operator != "ada@example.com" {
			t.Fatalf("Get(enrollment stating %s) = %+v %v, want operator ada@example.com", tc.name, stored, err)
		}
	}

	_, err := svc.Create(ctx, cred, Enrollment{
		Kind: "session", RuntimeID: "host-mallory", Operator: str("mallory@example.com"), Thumbprint: "tp-mallory",
	})
	if !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Create(another person's email) = %v, want ErrOperatorMismatch", err)
	}
}

func TestOperatorCredentialRefusesPodEnrollment(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	issuer, key := withPodVerifier(t, svc)
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")

	_, err := svc.Create(ctx, cred, Enrollment{
		Kind: "pod", RuntimeID: "pod-op-1", Operator: str("ada@example.com"), Thumbprint: "tp-op-pod",
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-op-1"),
	})
	if !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Create(operator credential, kind pod, matching operator and valid pod token) = %v, want ErrOperatorMismatch", err)
	}
}

func TestServiceCredentialEnrolsPodOnlyWithNoOperator(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	issuer, key := withPodVerifier(t, svc)
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	if cred.Operator != nil {
		t.Fatalf("service credential has operator %v, want nil", *cred.Operator)
	}

	_, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-1"})
	if !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Create(service cred, kind session) = %v, want ErrOperatorMismatch", err)
	}

	_, err = svc.Create(ctx, cred, Enrollment{
		Kind: "pod", RuntimeID: "pod-uid-1", Operator: str("ada@example.com"),
		Thumbprint: "tp-1", PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-uid-1"),
	})
	if !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Create(service cred, kind pod, operator set) = %v, want ErrOperatorMismatch", err)
	}

	enr, err := svc.Create(ctx, cred, Enrollment{
		Kind: "pod", RuntimeID: "pod-uid-2", Thumbprint: "tp-2",
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-uid-2"),
	})
	if err != nil {
		t.Fatalf("Create(service cred, kind pod, matching token): %v", err)
	}
	if enr.Kind != "pod" || enr.Operator != nil {
		t.Fatalf("enrollment = %+v, want kind pod and nil operator", enr)
	}
}

func TestCreateIsIdempotentAndRefusesConflictingThumbprint(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")

	first, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-idem-1", Operator: str("ada@example.com"), Thumbprint: "tp-same"})
	if err != nil {
		t.Fatalf("Create(first): %v", err)
	}

	again, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-idem-1", Operator: str("ada@example.com"), Thumbprint: "tp-same"})
	if err != nil {
		t.Fatalf("Create(retry, same thumbprint): %v", err)
	}
	if !again.Existing || again.ID != first.ID {
		t.Fatalf("Create(retry) = %+v, want Existing=true and ID=%s", again, first.ID)
	}

	_, err = svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-idem-1", Operator: str("ada@example.com"), Thumbprint: "tp-different"})
	if !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("Create(retry, different thumbprint) = %v, want ErrAlreadyEnrolled", err)
	}
}

func TestTmuxEnrollmentRetryReportsAnEndedLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc := newService(t)
	const (
		service = "legion-daemon"
		claim   = "legion-example-stage-41-implementer"
	)
	registry := registryOf([]google.GoogleEntry{{Account: machineAccountEmail, Service: service}})
	svc.Subjects, svc.Policy = registry, registry.Policy()
	launcher := func(instance string) Credential {
		t.Helper()
		key := newLoginKey(t)
		box := google.Identity{Account: machineAccountEmail, Compute: google.ComputeEngine{
			Project: "example-project", Zone: "example-zone-a", Instance: instance, InstanceID: instance,
		}}
		expires := time.Now().Add(time.Hour)
		id, err := svc.IssueTokenLogin(ctx, TokenLogin{
			Subject: google.MachineSubject(box, key.thumbprint), Service: service, Host: "example-project/example-zone-a/" + instance,
			TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
		})
		if err != nil {
			t.Fatalf("issue launcher credential: %v", err)
		}
		cred, err := svc.CredentialForKey(ctx, id.String(), key.thumbprint)
		if err != nil {
			t.Fatalf("read launcher credential: %v", err)
		}
		return cred
	}
	cred := launcher("41")
	svc.TmuxLauncherThumbprint = cred.proofThumbprint
	in := Enrollment{Kind: "tmux", RuntimeID: claim, Claim: claim, Generation: 2, Thumbprint: newLoginKey(t).thumbprint}
	first, err := svc.Create(ctx, cred, in)
	if err != nil || first.ID == uuid.Nil || first.Existing {
		t.Fatalf("create launch = %+v, %v, want a new enrollment", first, err)
	}
	live, err := svc.Create(ctx, cred, in)
	if err != nil || !live.Existing || live.ID != first.ID || !live.LeaseExpires.Equal(first.LeaseExpires) {
		t.Fatalf("retry live launch = %+v, %v, want existing enrollment %s with lease %v", live, err, first.ID, first.LeaseExpires)
	}
	if _, err := svc.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 hour' where id=$1`, first.ID); err != nil {
		t.Fatalf("expire launch lease: %v", err)
	}

	older := in
	older.Generation--
	if _, err := svc.Create(ctx, cred, older); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Errorf("retry older generation = %v, want ErrAlreadyEnrolled", err)
	}
	otherKey := in
	otherKey.Thumbprint = newLoginKey(t).thumbprint
	if _, err := svc.Create(ctx, cred, otherKey); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Errorf("retry different launch key = %v, want ErrAlreadyEnrolled", err)
	}
	other := launcher("42")
	svc.TmuxLauncherThumbprint = other.proofThumbprint
	if _, err := svc.Create(ctx, other, in); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Errorf("retry different launcher subject = %v, want ErrAlreadyEnrolled", err)
	}
	svc.TmuxLauncherThumbprint = cred.proofThumbprint

	ended, err := svc.Create(ctx, cred, in)
	if !errors.Is(err, ErrNotLive) || ended.ID != uuid.Nil || !ended.LeaseExpires.IsZero() {
		t.Fatalf("retry expired launch = %+v, %v, want ErrNotLive with no enrollment", ended, err)
	}
}

func TestIdempotentRetryNeedsOnlyOneConnection(t *testing.T) {
	svc := newService(t, "pool_max_conns=1")
	ctx := testwait.Context(t)
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	in := Enrollment{Kind: "session", RuntimeID: "box-one-conn", Operator: str("ada@example.com"), Thumbprint: "tp-one-conn"}
	first, err := svc.Create(ctx, cred, in)
	if err != nil {
		t.Fatalf("Create(first): %v", err)
	}
	again, err := svc.Create(ctx, cred, in)
	if err != nil {
		t.Fatalf("Create(retry) on a one-connection pool: %v", err)
	}
	if !again.Existing || again.ID != first.ID {
		t.Fatalf("Create(retry) = %+v, want Existing with ID %s", again, first.ID)
	}
}

func TestRevokeThenLookupReportsNotLive(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	enr, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-revoke-1", Operator: str("ada@example.com"), Thumbprint: "tp-revoke"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if _, live, err := svc.Lookup(ctx, enr.ID.String()); err != nil || !live {
		t.Fatalf("Lookup(before revoke) = live=%v err=%v, want live=true", live, err)
	}

	if err := svc.Revoke(ctx, cred, enr.ID.String(), "ada@example.com"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if _, live, err := svc.Lookup(ctx, enr.ID.String()); err != nil || live {
		t.Fatalf("Lookup(after revoke) = live=%v err=%v, want live=false, err=nil", live, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestRevokeNonexistentEnrollmentReturnsErrNotLive(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	id := uuid.New().String()

	if err := svc.Revoke(ctx, Credential{}, id, "ada@example.com"); !errors.Is(err, ErrNotLive) {
		t.Fatalf("Revoke(nonexistent) = %v, want ErrNotLive", err)
	}

	var n int
	if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='enrollment.revoked' and enrollment_id=$1`, id).Scan(&n); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if n != 0 {
		t.Fatalf("audit rows for nonexistent enrollment = %d, want 0", n)
	}
}

func TestRevokeTwiceReturnsErrNotLive(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	enr, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-revoke-twice", Operator: str("ada@example.com"), Thumbprint: "tp-revoke-twice"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := svc.Revoke(ctx, cred, enr.ID.String(), "ada@example.com"); err != nil {
		t.Fatalf("Revoke(first): %v", err)
	}
	if err := svc.Revoke(ctx, cred, enr.ID.String(), "ada@example.com"); !errors.Is(err, ErrNotLive) {
		t.Fatalf("Revoke(second) = %v, want ErrNotLive", err)
	}

	var n int
	if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='enrollment.revoked' and enrollment_id=$1`, enr.ID).Scan(&n); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if n != 1 {
		t.Fatalf("audit rows for enrollment = %d, want exactly 1", n)
	}
}

func TestRevokeRevokesLiveGrantsUnderEnrollment(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	enr, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-revoke-grant", Operator: str("ada@example.com"), Thumbprint: "tp-revoke-grant"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	grantID := insertLiveGrant(t, svc, enr.ID)

	if err := svc.Revoke(ctx, cred, enr.ID.String(), "ada@example.com"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	var revokedAt *time.Time
	var revokedBy *string
	if err := svc.Store.Pool.QueryRow(ctx, `select revoked_at, revoked_by from grants where id=$1`, grantID).Scan(&revokedAt, &revokedBy); err != nil {
		t.Fatalf("read grant: %v", err)
	}
	if revokedAt == nil || revokedBy == nil || *revokedBy != "ada@example.com" {
		t.Fatalf("grant revoked_at=%v revoked_by=%v, want both set with revoked_by=ada@example.com", revokedAt, revokedBy)
	}
}

func TestRevokeRefusesWrongOperator(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()

	credB := mintCredential(t, svc, str("bob@example.com"), nil, "bobs-box")
	enrB, err := svc.Create(ctx, credB, Enrollment{Kind: "session", RuntimeID: "box-bob-1", Operator: str("bob@example.com"), Thumbprint: "tp-bob"})
	if err != nil {
		t.Fatalf("Create(bob's enrollment): %v", err)
	}

	credA := mintCredential(t, svc, str("alice@example.com"), nil, "alices-box")

	if err := svc.Revoke(ctx, credA, enrB.ID.String(), "alice@example.com"); !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Revoke(alice's credential, bob's enrollment) = %v, want ErrOperatorMismatch", err)
	}

	if _, live, err := svc.Lookup(ctx, enrB.ID.String()); err != nil || !live {
		t.Fatalf("Lookup(bob's enrollment after refused cross-operator revoke) = live=%v err=%v, want live=true", live, err)
	}
}

func TestOnlyTheCredentialThatEnrolledAPodEndsItsEnrollment(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	issuer, key := withPodVerifier(t, svc)
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	enr, err := svc.Create(ctx, cred, Enrollment{
		Kind: "pod", RuntimeID: "pod-revoke-1", Thumbprint: "tp-pod-revoke",
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-revoke-1"),
	})
	if err != nil {
		t.Fatalf("Create(pod): %v", err)
	}

	for name, other := range map[string]Credential{
		"another service's credential":       mintCredential(t, svc, nil, str("other-service"), "elsewhere"),
		"a second credential of the service": mintCredential(t, svc, nil, str("legion-daemon"), "cluster"),
	} {
		if err := svc.Revoke(ctx, other, enr.ID.String(), "launcher:other"); !errors.Is(err, ErrNotEnrollingCredential) {
			t.Fatalf("Revoke(%s, pod enrollment) = %v, want ErrNotEnrollingCredential", name, err)
		}
		if _, live, err := svc.Lookup(ctx, enr.ID.String()); err != nil || !live {
			t.Fatalf("Lookup(after the refused revoke by %s) = live=%v err=%v, want live", name, live, err)
		}
	}

	if err := svc.Revoke(ctx, cred, enr.ID.String(), "legion-daemon"); err != nil {
		t.Fatalf("Revoke(the enrolling credential, pod enrollment) = %v, want nil", err)
	}
	if _, live, err := svc.Lookup(ctx, enr.ID.String()); err != nil || live {
		t.Fatalf("Lookup(after revoke) = live=%v err=%v, want live=false", live, err)
	}
}

func TestRevokeRefusesOperatorCredentialForPodEnrollment(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	issuer, key := withPodVerifier(t, svc)
	serviceCred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	enr, err := svc.Create(ctx, serviceCred, Enrollment{
		Kind: "pod", RuntimeID: "pod-revoke-2", Thumbprint: "tp-pod-revoke-2",
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-revoke-2"),
	})
	if err != nil {
		t.Fatalf("Create(pod): %v", err)
	}

	opCred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")

	if err := svc.Revoke(ctx, opCred, enr.ID.String(), "ada@example.com"); !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Revoke(operator credential, pod enrollment) = %v, want ErrOperatorMismatch", err)
	}
	if _, live, err := svc.Lookup(ctx, enr.ID.String()); err != nil || !live {
		t.Fatalf("Lookup(pod enrollment after refused revoke) = live=%v err=%v, want live=true", live, err)
	}
}

func TestReplayReportsFreshOnceThenSeen(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	jti := uuid.New().String()

	fresh, err := svc.Replay(ctx, jti, expires)
	if err != nil || !fresh {
		t.Fatalf("Replay(first) = fresh=%v err=%v, want fresh=true", fresh, err)
	}

	fresh, err = svc.Replay(ctx, jti, expires)
	if err != nil || fresh {
		t.Fatalf("Replay(second, same jti) = fresh=%v err=%v, want fresh=false", fresh, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestReplayPrunesTheExpiredJTIsOnceAnInterval(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	expired := func(jti string) {
		t.Helper()
		if _, err := svc.Store.Pool.Exec(ctx, `insert into proof_jtis (jti, expires_at) values ($1, now() - interval '1 minute')`, jti); err != nil {
			t.Fatalf("record the expired jti %s: %v", jti, err)
		}
	}
	kept := func(jti string) bool {
		t.Helper()
		var present bool
		if err := svc.Store.Pool.QueryRow(ctx, `select exists (select 1 from proof_jtis where jti = $1)`, jti).Scan(&present); err != nil {
			t.Fatalf("read the jti %s: %v", jti, err)
		}
		return present
	}
	replay := func() {
		t.Helper()
		if fresh, err := svc.Replay(ctx, uuid.New().String(), time.Now().Add(time.Hour)); err != nil || !fresh {
			t.Fatalf("Replay(a new jti) = fresh=%v err=%v, want fresh=true", fresh, err)
		}
	}

	expired("expired-before-the-first")
	replay()
	if kept("expired-before-the-first") {
		t.Fatal("the first Replay of the process left an expired jti; want it pruned")
	}
	expired("expired-within-the-interval")
	for range 5 {
		replay()
	}
	if !kept("expired-within-the-interval") {
		t.Fatal("a Replay within jtiPruneEvery of the last prune pruned again; want one prune an interval")
	}
	svc.jtiPruneMu.Lock()
	svc.jtiPruneAfter = time.Now().Add(-time.Second)
	svc.jtiPruneMu.Unlock()
	replay()
	if kept("expired-within-the-interval") {
		t.Fatal("the first Replay after the interval left the expired jti; want it pruned")
	}
}

func TestReplayRecordsInTheTransactionItIsHanded(t *testing.T) {
	svc := newService(t, "pool_max_conns=1")
	ctx := testwait.Context(t)
	expires := time.Now().Add(time.Hour)
	jti := uuid.New().String()

	tx, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	txCtx := oauthstore.WithTx(ctx, tx)
	if fresh, err := svc.Replay(txCtx, jti, expires); err != nil || !fresh {
		t.Fatalf("Replay(first, in the transaction) = fresh=%v err=%v, want fresh=true", fresh, err)
	}
	if fresh, err := svc.Replay(txCtx, jti, expires); err != nil || fresh {
		t.Fatalf("Replay(second, in the transaction) = fresh=%v err=%v, want fresh=false", fresh, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if fresh, err := svc.Replay(ctx, jti, expires); err != nil || !fresh {
		t.Fatalf("Replay(after the rollback) = fresh=%v err=%v, want fresh=true", fresh, err)
	}
}

func TestPodEnrollmentRejectsBadOrMismatchedToken(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	issuer, key := withPodVerifier(t, svc)
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")

	_, err := svc.Create(ctx, cred, Enrollment{Kind: "pod", RuntimeID: "pod-bad-1", Thumbprint: "tp-bad", PodToken: "not-a-jwt"})
	if !errors.Is(err, ErrPodIdentity) {
		t.Fatalf("Create(garbage pod token) = %v, want ErrPodIdentity", err)
	}

	mismatched := mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-actual-uid")
	_, err = svc.Create(ctx, cred, Enrollment{Kind: "pod", RuntimeID: "pod-claimed-uid", Thumbprint: "tp-mismatch", PodToken: mismatched})
	if !errors.Is(err, ErrPodIdentity) {
		t.Fatalf("Create(mismatched pod token) = %v, want ErrPodIdentity", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestPodEnrollmentWithAnExpiredTokenNamesItsExpiry(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	issuer, key := withPodVerifier(t, svc)
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")

	expiry := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	claims := issuer.Claims("system:serviceaccount:legion:worker", testAudience)
	claims["iat"], claims["exp"] = expiry.Add(-10*time.Minute).Unix(), expiry.Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "pod-expired-uid"}}
	expired := issuer.Mint(t, key, claims)

	_, err := svc.Create(ctx, cred, Enrollment{Kind: "pod", RuntimeID: "pod-expired-uid", Thumbprint: "tp-expired", PodToken: expired})
	if !errors.Is(err, ErrPodTokenExpired) || errors.Is(err, ErrPodIdentity) {
		t.Fatalf("Create(expired pod token) = %v, want ErrPodTokenExpired and not ErrPodIdentity", err)
	}
	if want := expiry.UTC().Format(time.RFC3339); !strings.Contains(err.Error(), want) {
		t.Fatalf("Create(expired pod token) = %q, want the error to name its expiry %s", err, want)
	}
}

func TestCreateRetriesWhenConflictingRowIsRevokedBeforeRecovery(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")

	first, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-race-1", Operator: str("ada@example.com"), Thumbprint: "tp-race-first"})
	if err != nil {
		t.Fatalf("Create(first): %v", err)
	}

	var hookCalls int
	svc.testConflictHook = func() {
		hookCalls++
		if hookCalls > 1 {
			return
		}
		if err := svc.Revoke(ctx, cred, first.ID.String(), "race-test"); err != nil {
			t.Fatalf("Revoke inside hook: %v", err)
		}
	}

	second, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-race-1", Operator: str("ada@example.com"), Thumbprint: "tp-race-second"})
	if err != nil {
		t.Fatalf("Create(second, races a concurrent revoke): %v", err)
	}
	if hookCalls == 0 {
		t.Fatal("testConflictHook never ran; the insert didn't conflict, so this test didn't exercise the race path")
	}
	if second.Existing {
		t.Fatalf("Create(second) = %+v, want a fresh enrollment (the conflicting row was revoked, not idempotently matched)", second)
	}
	if second.ID == first.ID {
		t.Fatalf("Create(second).ID = %s, want a new id distinct from the revoked enrollment %s", second.ID, first.ID)
	}
	if second.Thumbprint != "tp-race-second" {
		t.Fatalf("Create(second).Thumbprint = %q, want tp-race-second", second.Thumbprint)
	}
}

// If this test fails because it is brittle, delete it.
func TestLookupRejectsNonUUIDWithoutError(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()

	row, live, err := svc.Lookup(ctx, "'; drop table enrollments; --")
	if err != nil {
		t.Fatalf("Lookup(non-UUID) returned an error, want nil: %v", err)
	}
	if live {
		t.Fatalf("Lookup(non-UUID) live = true, want false")
	}
	if row.Thumbprint != "" {
		t.Fatalf("Lookup(non-UUID) thumbprint = %q, want empty", row.Thumbprint)
	}
}

func TestLookupNamesThePersonAnEnrollmentActsFor(t *testing.T) {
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
	want := func(enr Enrollment, operator string, live bool, when string) {
		t.Helper()
		row, gotLive, err := svc.Lookup(ctx, enr.ID.String())
		got := ""
		if row.Operator != nil {
			got = *row.Operator
		}
		if err != nil || got != operator || gotLive != live {
			t.Fatalf("Lookup(%s) %s = operator %q, live %v, %v; want %q, live %v", enr.RuntimeID, when, got, gotLive, err, operator, live)
		}
	}
	want(session, aliceLogin, true, "live")
	want(pod, "", true, "live")
	if err := svc.Revoke(ctx, daemon, pod.ID.String(), "test"); err != nil {
		t.Fatalf("Revoke(pod): %v", err)
	}
	want(pod, "", false, "once ended")
	if err := svc.Revoke(ctx, cred, session.ID.String(), "test"); err != nil {
		t.Fatalf("Revoke(session): %v", err)
	}
	want(session, aliceLogin, false, "once ended")

	missing := uuid.NewString()
	if row, live, err := svc.Lookup(ctx, missing); err != nil || live || row.Operator != nil {
		t.Fatalf("Lookup(%s), an id no row has = operator %v, live %v, %v; want no row", missing, row.Operator, live, err)
	}
}

func insertPendingRequest(t *testing.T, svc *Service, enrollmentID uuid.UUID) string {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	recordID := strings.ReplaceAll(id, "-", "")
	if _, err := svc.Store.Pool.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
		values ($1,'body','agent_secret','ada@example.com',$2, now() + interval '1 hour')`, recordID, enrollmentID); err != nil {
		t.Fatalf("insert record: %v", err)
	}
	if _, err := svc.Store.Pool.Exec(ctx, `insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, pending_expires_at, record_id)
		values ($1,$2,'need it','pending','ada@example.com','v',3600, now() + interval '1 hour', $3)`, id, enrollmentID, recordID); err != nil {
		t.Fatalf("insert pending request: %v", err)
	}
	return id
}

func requestState(t *testing.T, svc *Service, id string) (state, decidedBy string, audits int, recordEvent string) {
	t.Helper()
	ctx := context.Background()
	if err := svc.Store.Pool.QueryRow(ctx, `select state, coalesce(decided_by, '') from requests where id=$1`, id).Scan(&state, &decidedBy); err != nil {
		t.Fatalf("read request %s: %v", id, err)
	}
	if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='request.cancelled' and request_id=$1`, id).Scan(&audits); err != nil {
		t.Fatalf("count request.cancelled audit rows: %v", err)
	}
	if err := svc.Store.Pool.QueryRow(ctx, `select coalesce((select ev.event || ' by ' || ev.actor from credential_request_events ev
		join requests r on r.record_id = ev.record_id where r.id=$1), '')`, id).Scan(&recordEvent); err != nil {
		t.Fatalf("read the record's event: %v", err)
	}
	return state, decidedBy, audits, recordEvent
}

// If this test fails because it is brittle, delete it.
func TestRevokeCancelsPendingRequests(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	enr, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-cancel", Operator: str("ada@example.com"), Thumbprint: "tp-cancel"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	requestID := insertPendingRequest(t, svc, enr.ID)
	if err := svc.Revoke(ctx, cred, enr.ID.String(), "launcher:test"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if state, by, audits, event := requestState(t, svc, requestID); state != "cancelled" || by != "launcher:test" || audits != 1 || event != "cancelled by launcher:test" {
		t.Fatalf("pending request after revoke: state=%s decided_by=%s audit rows=%d record event=%q, want cancelled by launcher:test with one audit row and a cancelled record event", state, by, audits, event)
	}
}

func TestLapsedLeaseReleasesTheRuntimeID(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	in := Enrollment{Kind: "session", RuntimeID: "box-lapse", Operator: str("ada@example.com"), Thumbprint: "tp-lapse"}
	lapse := func(id uuid.UUID) {
		t.Helper()
		if _, err := svc.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 minute' where id=$1`, id); err != nil {
			t.Fatalf("lapse lease: %v", err)
		}
	}

	first, err := svc.Create(ctx, cred, in)
	if err != nil {
		t.Fatalf("Create(first): %v", err)
	}
	pending := insertPendingRequest(t, svc, first.ID)
	lapse(first.ID)
	sameKey, err := svc.Create(ctx, cred, in)
	if err != nil {
		t.Fatalf("Create(same key after the lease lapsed): %v", err)
	}
	if sameKey.Existing || sameKey.ID == first.ID {
		t.Fatalf("Create(same key after lapse) = %+v, want a fresh enrollment, not the dead %s", sameKey, first.ID)
	}
	if _, err := svc.Renew(ctx, sameKey.ID.String(), ""); err != nil {
		t.Fatalf("Renew(the fresh enrollment): %v", err)
	}
	var revoked bool
	var expiredAudits int
	if err := svc.Store.Pool.QueryRow(ctx, `select revoked_at is not null, (select count(*) from audit where kind='enrollment.expired' and enrollment_id=$1) from enrollments where id=$1`, first.ID).Scan(&revoked, &expiredAudits); err != nil {
		t.Fatalf("read the lapsed enrollment: %v", err)
	}
	if !revoked || expiredAudits != 1 {
		t.Fatalf("lapsed enrollment revoked=%v enrollment.expired audit rows=%d, want revoked with one", revoked, expiredAudits)
	}
	if state, by, audits, event := requestState(t, svc, pending); state != "cancelled" || by != "broker" || audits != 1 || event != "cancelled by broker" {
		t.Fatalf("pending request of the lapsed enrollment: state=%s decided_by=%s audit rows=%d record event=%q, want cancelled by broker with a cancelled record event", state, by, audits, event)
	}

	lapse(sameKey.ID)
	otherKey := in
	otherKey.Thumbprint = "tp-lapse-rotated"
	rotated, err := svc.Create(ctx, cred, otherKey)
	if err != nil {
		t.Fatalf("Create(different key after the lease lapsed) = %v, want a fresh enrollment", err)
	}
	if rotated.Existing || rotated.ID == sameKey.ID {
		t.Fatalf("Create(different key after lapse) = %+v, want a fresh enrollment", rotated)
	}
}

func TestEndLapsedEndsEveryLapsedEnrollmentAcrossBatches(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	live, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-live", Operator: str("ada@example.com"), Thumbprint: "tp-live"})
	if err != nil {
		t.Fatalf("Create(live): %v", err)
	}
	lapsed := lapsedBatch + 20
	if _, err := svc.Store.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		select gen_random_uuid(), 'session', 'box-batch-'||g, 'ada@example.com', 'tp-batch-'||g, $1, now() - interval '1 minute'
		from generate_series(1, $2::int) g`, cred.ID, lapsed); err != nil {
		t.Fatalf("insert lapsed enrollments: %v", err)
	}

	ended, err := svc.EndLapsed(ctx)
	if err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
	if len(ended) != lapsed {
		t.Fatalf("EndLapsed ended %d enrollments, want all %d lapsed ones", len(ended), lapsed)
	}
	var unended, expiredAudits int
	if err := svc.Store.Pool.QueryRow(ctx, `select (select count(*) from enrollments where runtime_id like 'box-batch-%' and revoked_at is null),
		(select count(*) from audit where kind='enrollment.expired' and actor='broker')`).Scan(&unended, &expiredAudits); err != nil {
		t.Fatalf("count: %v", err)
	}
	if unended != 0 || expiredAudits != lapsed {
		t.Fatalf("after EndLapsed: %d lapsed enrollments still unrevoked, %d enrollment.expired audit rows; want 0 and %d", unended, expiredAudits, lapsed)
	}
	if _, err := svc.Renew(ctx, live.ID.String(), ""); err != nil {
		t.Fatalf("the live enrollment must be untouched and still renew: %v", err)
	}

	again, err := svc.EndLapsed(ctx)
	if err != nil || len(again) != 0 {
		t.Fatalf("a second EndLapsed = %d ended, %v; want nothing left to end", len(again), err)
	}
}

func TestPodEnrollmentRecordsTheVerifiedSubject(t *testing.T) {
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	ctx := context.Background()
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	pod, err := svc.Create(ctx, cred, Enrollment{
		Kind: "pod", RuntimeID: "pod-subject",
		Thumbprint: "tp-subject", Subject: str("system:serviceaccount:spoofed:caller"),
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-subject"),
	})
	if err != nil {
		t.Fatalf("Create(pod): %v", err)
	}
	var subject *string
	if err := svc.Store.Pool.QueryRow(ctx, `select subject from enrollments where id=$1`, pod.ID).Scan(&subject); err != nil {
		t.Fatalf("read subject: %v", err)
	}
	if subject == nil || *subject != "system:serviceaccount:legion:worker" {
		t.Fatalf("stored subject = %v, want the token's system:serviceaccount:legion:worker, never the caller's", subject)
	}
}

func TestEachSlotOfAPodIsAnEnrollmentOfItsOwn(t *testing.T) {
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	ctx := context.Background()
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	const podUID = "pod-uid-roles"
	pod := func(slot, thumbprint string) Enrollment {
		return Enrollment{
			Kind: "pod", RuntimeID: podUID, Slot: slot, Thumbprint: thumbprint,
			PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", podUID),
		}
	}
	ids := map[uuid.UUID]string{}
	for _, in := range []Enrollment{
		pod("implementer-g1", "tp-implementer-g1"),
		pod("reviewer-g1", "tp-reviewer-g1"),
		pod("implementer-g2", "tp-implementer-g2"),
		pod("", "tp-no-slot"),
	} {
		enr, err := svc.Create(ctx, cred, in)
		if err != nil || enr.Existing {
			t.Fatalf("Create(slot %q) = %+v, %v; want a fresh enrollment", in.Slot, enr, err)
		}
		ids[enr.ID] = in.Slot
		got, err := svc.Get(ctx, enr.ID.String())
		if err != nil || got.Slot != in.Slot || got.RuntimeID != podUID {
			t.Fatalf("Get(slot %q) = %+v, %v; want runtime %s in that slot", in.Slot, got, err, podUID)
		}
	}
	if len(ids) != 4 {
		t.Fatalf("enrollments %v, want four distinct ids", ids)
	}
	var implementerG1 uuid.UUID
	for id, slot := range ids {
		if slot == "implementer-g1" {
			implementerG1 = id
		}
	}

	again, err := svc.Create(ctx, cred, pod("implementer-g1", "tp-implementer-g1"))
	if err != nil || !again.Existing || again.ID != implementerG1 {
		t.Fatalf("Create(implementer-g1 retry, same key) = %+v, %v; want Existing %s", again, err, implementerG1)
	}
	if _, err := svc.Create(ctx, cred, pod("implementer-g1", "tp-copied")); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("Create(implementer-g1, a different key) = %v, want ErrAlreadyEnrolled", err)
	}

	if err := svc.Revoke(ctx, cred, implementerG1.String(), record.LauncherActor(cred.ID.String())); err != nil {
		t.Fatalf("Revoke(implementer-g1): %v", err)
	}
	for id, slot := range ids {
		_, live, err := svc.Lookup(ctx, id.String())
		if err != nil || live != (id != implementerG1) {
			t.Fatalf("Lookup(slot %q) live = %v, %v after revoking implementer-g1 alone", slot, live, err)
		}
	}
}

func TestASlotIsRefusedOffAPodAndWhenMalformed(t *testing.T) {
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	ctx := context.Background()
	operatorCred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox")
	serviceCred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")

	if _, err := svc.Create(ctx, operatorCred, Enrollment{Kind: "session", RuntimeID: "session-slot", Operator: str("ada@example.com"), Thumbprint: "tp-session", Slot: "implementer-g1"}); !errors.Is(err, ErrInvalidSlot) {
		t.Fatalf("Create(session with a slot) = %v, want ErrInvalidSlot", err)
	}
	for _, slot := range []string{"Implementer-g1", "1mplementer", "-implementer", "implementer_g1", "a" + strings.Repeat("b", 63)} {
		_, err := svc.Create(ctx, serviceCred, Enrollment{
			Kind: "pod", RuntimeID: "pod-uid-bad-slot", Thumbprint: "tp-bad-slot", Slot: slot,
			PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-uid-bad-slot"),
		})
		if !errors.Is(err, ErrInvalidSlot) {
			t.Fatalf("Create(pod, slot %q) = %v, want ErrInvalidSlot", slot, err)
		}
	}
	_, err := svc.Create(ctx, serviceCred, Enrollment{
		Kind: "pod", RuntimeID: "pod-uid-composed/implementer", Thumbprint: "tp-composed", Slot: "implementer-g1",
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-uid-composed"),
	})
	if !errors.Is(err, ErrPodIdentity) {
		t.Fatalf("Create(pod, runtime id composed with a role) = %v, want ErrPodIdentity", err)
	}
	var n int
	if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from enrollments`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("enrollments written by refused creates = %d (%v), want none", n, err)
	}
}

func TestADaemonLoginEnrolsItsWorkerPods(t *testing.T) {
	const cachePodAccount = "system:serviceaccount:legion:legion-cache"
	r := newPodRig(t)
	r.svc.ServiceLogins = map[string]ServiceLogin{launcherAccount: {Service: "legion-daemon"}}
	r.svc.ServicesByAccount = map[string]string{workerPodAccount: "legion-worker", cachePodAccount: "legion-cache"}
	daemon := r.login(t, launcherAccount, "pod-uid-daemon")

	for _, control := range []struct {
		name      string
		enrollers map[string][]string
	}{
		{name: "unset"},
		{name: "empty", enrollers: map[string][]string{}},
	} {
		r.svc.ServiceEnrollers = control.enrollers
		podUID := "pod-uid-worker-" + control.name
		if enr, err := r.enrollSession(t, daemon, workerPodAccount, podUID, "worker-"+control.name); !errors.Is(err, ErrPodNotLaunched) {
			t.Fatalf("Create(a worker pod under the daemon's login, the setting %s) = %+v, %v; want ErrPodNotLaunched", control.name, enr, err)
		}
	}

	r.svc.ServiceEnrollers = map[string][]string{"legion-daemon": {"legion-worker"}}
	enr, err := r.enrollSession(t, daemon, workerPodAccount, "pod-uid-worker", "worker-g1")
	if err != nil || enr.Subject == nil || *enr.Subject != workerPodAccount {
		t.Fatalf("Create(a worker pod under the daemon's login, legion-daemon=legion-worker listed) = %+v, %v; want it enrolled with subject %s", enr, err, workerPodAccount)
	}
	for i, account := range []string{cachePodAccount, strangerPodAccount} {
		podUID := "pod-uid-unlisted-" + string(rune('a'+i))
		if enr, err := r.enrollSession(t, daemon, account, podUID, "unlisted-"+string(rune('a'+i))); !errors.Is(err, ErrPodNotLaunched) {
			t.Errorf("Create(a %s pod under the daemon's login, legion-daemon=legion-worker listed) = %+v, %v; want ErrPodNotLaunched", account, enr, err)
		}
	}
}

func TestADaemonLoginEndsTheWorkerPodsItEnrolled(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	r.svc.ServiceLogins = map[string]ServiceLogin{launcherAccount: {Service: "legion-daemon"}, otherLauncherAccount: {Service: "other-launcher"}}
	r.svc.ServicesByAccount = map[string]string{workerPodAccount: "legion-worker"}
	r.svc.ServiceEnrollers = map[string][]string{"legion-daemon": {"legion-worker"}}

	first := r.login(t, launcherAccount, "pod-uid-daemon-1")
	worker, err := r.enrollSession(t, first, workerPodAccount, "pod-uid-worker", "worker-g1")
	if err != nil {
		t.Fatalf("Create(a worker pod under the daemon's first login) = %v", err)
	}
	id := worker.ID.String()

	other := r.login(t, otherLauncherAccount, "pod-uid-other")
	if enr, err := r.enrollSession(t, other, workerPodAccount, "pod-uid-worker-other", "worker-g2"); !errors.Is(err, ErrPodNotLaunched) {
		t.Fatalf("Create(a worker pod under the other-launcher login) = %+v, %v; want ErrPodNotLaunched", enr, err)
	}
	if err := r.svc.Revoke(ctx, other, id, "launcher:"+other.ID.String()); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("Revoke(the daemon's worker pod, by the other-launcher login) = %v, want ErrNotEnrollingCredential", err)
	}
	if r.revoked(t, id) {
		t.Fatalf("enrollment %s ended, want it untouched by the other-launcher login", id)
	}

	second := r.login(t, launcherAccount, "pod-uid-daemon-2")
	if second.ID == first.ID {
		t.Fatalf("the second daemon pod's credential = %s, the first's: the row needs a credential of its own so the end goes through sameLauncher", second.ID)
	}
	if err := r.svc.Revoke(ctx, second, id, "launcher:"+second.ID.String()); err != nil {
		t.Fatalf("the second daemon pod ends the worker pod its predecessor enrolled: %v", err)
	}
	if !r.revoked(t, id) {
		t.Fatalf("enrollment %s is still live, want it ended by the second daemon pod", id)
	}
}
