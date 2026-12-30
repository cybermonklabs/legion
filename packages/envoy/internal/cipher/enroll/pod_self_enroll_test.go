package enroll

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	podLoginService      = "legion-daemon"
	selfAccount          = "system:serviceaccount:legion:k8s-session"
	launcherAccount      = "system:serviceaccount:legion:legion-daemon"
	workerPodAccount     = "system:serviceaccount:legion:legion-worker"
	otherLauncherAccount = "system:serviceaccount:other:other-daemon"
	strangerPodAccount   = "system:serviceaccount:other:stranger"
)

type podRig struct {
	svc    *Service
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func newPodRig(t *testing.T) podRig {
	t.Helper()
	svc := newService(t)
	issuer, key := withPodVerifier(t, svc)
	svc.ServiceLogins = map[string]ServiceLogin{selfAccount: {Service: podLoginService}, launcherAccount: {Service: podLoginService}}
	svc.ServicesByAccount = map[string]string{workerPodAccount: podLoginService}
	return podRig{svc: svc, issuer: issuer, key: key}
}

func (r podRig) token(t *testing.T, account, podUID string) string {
	t.Helper()
	if podUID == "" {
		return r.issuer.Mint(t, r.key, r.issuer.Claims(account, testAudience))
	}
	return mintPodToken(t, r.issuer, r.key, account, podUID)
}

func (r podRig) login(t *testing.T, account, podUID string) Credential {
	t.Helper()
	return r.loginWithKey(t, account, podUID, newLoginKey(t))
}

type loginKey struct {
	thumbprint string
	jwk        []byte
}

func newLoginKey(t *testing.T) loginKey {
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
	return loginKey{thumbprint: thumbprint, jwk: jwk}
}

func (r podRig) serviceOf(account string) string {
	return r.svc.ServiceLogins[account].Service
}

func (r podRig) loginWithKey(t *testing.T, account, podUID string, key loginKey) Credential {
	t.Helper()
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	id, err := r.svc.IssueTokenLogin(ctx, TokenLogin{
		Subject: account, Service: r.serviceOf(account), Host: "legion/" + account, PodUID: podUID,
		TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
	})
	if err != nil {
		t.Fatalf("IssueTokenLogin(%s, pod %q): %v", account, podUID, err)
	}
	cred, err := r.svc.CredentialForKey(ctx, id.String(), key.thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", id, err)
	}
	return cred
}

func (r podRig) podEnrollment(t *testing.T, cred Credential, account, podUID string) Enrollment {
	t.Helper()
	return Enrollment{
		Kind: "pod", RuntimeID: podUID, Thumbprint: "tp-" + podUID + "-" + cred.ID.String(),
		PodToken: r.token(t, account, podUID),
	}
}

func (r podRig) enroll(t *testing.T, cred Credential, account, podUID string) (Enrollment, error) {
	t.Helper()
	return r.svc.Create(context.Background(), cred, r.podEnrollment(t, cred, account, podUID))
}

func (r podRig) enrollSession(t *testing.T, cred Credential, account, podUID, session string) (Enrollment, error) {
	t.Helper()
	in := r.podEnrollment(t, cred, account, podUID)
	in.SessionID = str(session)
	return r.svc.Create(context.Background(), cred, in)
}

// If this test fails because it is brittle, delete it.
func TestAPodsOwnLoginEnrolsItsOwnPodAlone(t *testing.T) {
	r := newPodRig(t)
	cred := r.login(t, selfAccount, "pod-uid-self")
	if cred.Subject == nil || *cred.Subject != selfAccount || cred.PodUID != "pod-uid-self" {
		t.Fatalf("the pod's credential = %+v, want subject %s bound to pod-uid-self", cred, selfAccount)
	}

	enr, err := r.enroll(t, cred, selfAccount, "pod-uid-self")
	if err != nil || enr.Operator != nil || enr.Subject == nil || *enr.Subject != selfAccount {
		t.Fatalf("Create(its own pod) = %+v, %v; want a new enrollment with no operator and subject %s", enr, err, selfAccount)
	}

	other, err := r.enroll(t, cred, selfAccount, "pod-uid-other")
	if !errors.Is(err, ErrPodSelfEnrollOnly) {
		t.Fatalf("Create(another pod of its own account) = %+v, %v; want ErrPodSelfEnrollOnly", other, err)
	}
	if got := r.rows(t, "pod-uid-other"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-other = %d, want none", got)
	}

	both, err := r.enrollSession(t, cred, selfAccount, "pod-uid-other", "role-g1")
	if !errors.Is(err, ErrPodSelfEnrollOnly) {
		t.Fatalf("Create(another pod of its own account, under a session name) = %+v, %v; want ErrPodSelfEnrollOnly, the pod uid read before the name", both, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAccountInBothListsEnrolsItsOwnPodAlone(t *testing.T) {
	r := newPodRig(t)
	r.svc.ServicesByAccount[selfAccount] = podLoginService
	cred := r.login(t, selfAccount, "pod-uid-self")

	enr, err := r.enroll(t, cred, selfAccount, "pod-uid-self")
	if err != nil || enr.Subject == nil || *enr.Subject != selfAccount {
		t.Fatalf("Create(its own pod) = %+v, %v; want a new enrollment with subject %s", enr, err, selfAccount)
	}

	other, err := r.enroll(t, cred, selfAccount, "pod-uid-other")
	if !errors.Is(err, ErrPodSelfEnrollOnly) {
		t.Fatalf("Create(another pod of its own account) = %+v, %v; want ErrPodSelfEnrollOnly", other, err)
	}
	if got := r.rows(t, "pod-uid-other"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-other = %d, want none", got)
	}
}

func TestAPodEnrollingItselfStatesNoSessionNameAndTakesNoSiblingsGrant(t *testing.T) {
	r := newPodRig(t)
	r.svc.ServicesByAccount[selfAccount] = podLoginService
	launcher := r.login(t, launcherAccount, "pod-uid-launcher")

	victim, err := r.enrollSession(t, launcher, selfAccount, "pod-uid-victim", "role-g1")
	if err != nil {
		t.Fatalf("the launcher enrols the session's pod: %v", err)
	}
	grant := insertLiveGrant(t, r.svc, victim.ID)

	attacker := r.login(t, selfAccount, "pod-uid-attacker")
	enr, err := r.enrollSession(t, attacker, selfAccount, "pod-uid-attacker", "role-g1")
	if !errors.Is(err, ErrPodSelfEnrollNoSession) {
		t.Errorf("a pod enrolling itself under a sibling's session name = enrollment %s, %v; want ErrPodSelfEnrollNoSession", enr.ID, err)
	}
	if holder := grantHolder(t, r.svc, grant); holder != victim.ID {
		t.Errorf("the grant hangs off %s, want the pod it was granted to, %s", holder, victim.ID)
	}
	if r.revoked(t, victim.ID.String()) {
		t.Errorf("the refused enrolment ended the sibling's enrollment %s", victim.ID)
	}
	if got := r.rows(t, "pod-uid-attacker"); got != 0 {
		t.Errorf("enrollments naming pod-uid-attacker = %d, want none: the name is refused before anything is written", got)
	}
	if _, err := r.enroll(t, attacker, selfAccount, "pod-uid-attacker"); err != nil {
		t.Fatalf("the pod enrols itself with no session name: %v", err)
	}

	next, err := r.enrollSession(t, launcher, selfAccount, "pod-uid-next", "role-g1")
	if err != nil {
		t.Fatalf("the launcher enrols the session's next pod: %v", err)
	}
	if holder := grantHolder(t, r.svc, grant); holder != next.ID {
		t.Errorf("the launcher enrolled the session's next pod and the grant hangs off %s, want %s", holder, next.ID)
	}
}

func TestEveryPodOfAnAccountHoldsItsOwnLoginAtOnce(t *testing.T) {
	r := newPodRig(t)
	firstKey := newLoginKey(t)
	first := r.loginWithKey(t, selfAccount, "pod-uid-one", firstKey)
	second := r.login(t, selfAccount, "pod-uid-two")
	if first.ID == second.ID {
		t.Fatalf("the second pod's login took the first's credential %s, want one credential per pod", first.ID)
	}
	if live := r.liveRows(t, selfAccount); live != 2 {
		t.Fatalf("live credentials of %s = %d, want one per pod", selfAccount, live)
	}
	again, err := r.svc.CredentialForKey(context.Background(), first.ID.String(), firstKey.thumbprint)
	if err != nil || again.PodUID != "pod-uid-one" {
		t.Fatalf("the first pod's credential after the second logged in = %+v, %v; want it still pod-uid-one's", again, err)
	}
	for _, c := range []struct {
		cred Credential
		own  string
		them string
	}{{first, "pod-uid-one", "pod-uid-two"}, {second, "pod-uid-two", "pod-uid-one"}} {
		if enr, err := r.enroll(t, c.cred, selfAccount, c.own); err != nil {
			t.Fatalf("Create(%s under its own login) = %+v, %v; want it enrolled", c.own, enr, err)
		}
		if enr, err := r.enroll(t, c.cred, selfAccount, c.them); !errors.Is(err, ErrPodSelfEnrollOnly) {
			t.Fatalf("Create(%s under %s's login) = %+v, %v; want ErrPodSelfEnrollOnly", c.them, c.own, enr, err)
		}
	}
}

func TestRevokingOnePodsLoginEndsThatPodsEnrollmentsAlone(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	revoked := r.login(t, selfAccount, "pod-uid-revoked")
	ended, err := r.enroll(t, revoked, selfAccount, "pod-uid-revoked")
	if err != nil {
		t.Fatalf("Create(the first pod's own enrollment) = %v", err)
	}
	kept := r.login(t, selfAccount, "pod-uid-kept")
	live, err := r.enroll(t, kept, selfAccount, "pod-uid-kept")
	if err != nil {
		t.Fatalf("Create(the sibling pod's own enrollment) = %v", err)
	}

	if err := r.svc.RevokeCredential(ctx, revoked.ID.String(), "ada@example.com", "human:ada@example.com"); err != nil {
		t.Fatalf("RevokeCredential(the first pod's login) = %v", err)
	}
	if !r.revoked(t, ended.ID.String()) {
		t.Errorf("enrollment %s of the revoked login is still live, want it ended", ended.ID)
	}
	if r.revoked(t, live.ID.String()) {
		t.Errorf("revoking pod-uid-revoked's login ended the sibling pod's enrollment %s, want it live", live.ID)
	}
	if got := r.liveRows(t, selfAccount); got != 1 {
		t.Errorf("live credentials of %s = %d, want the sibling pod's one", selfAccount, got)
	}
}

func TestALoginBoundToNoPodIsItsAccountsOne(t *testing.T) {
	r := newPodRig(t)
	first := r.login(t, selfAccount, "")
	second := r.login(t, selfAccount, "")
	if first.ID != second.ID || second.PodUID != "" {
		t.Fatalf("a second pod-less login = %+v, want the account's one credential %s with no pod", second, first.ID)
	}
	if live := r.liveRows(t, selfAccount); live != 1 {
		t.Fatalf("live credentials of %s = %d, want its one pod-less login", selfAccount, live)
	}
	if enr, err := r.enroll(t, second, selfAccount, "pod-uid-anyone"); !errors.Is(err, ErrPodSelfEnrollOnly) {
		t.Fatalf("Create(a pod of its account) = %+v, %v; want ErrPodSelfEnrollOnly", enr, err)
	}
}

func TestALoginRelogsInFromItsOwnPodUnderTheSameCredential(t *testing.T) {
	r := newPodRig(t)
	key := newLoginKey(t)
	first := r.loginWithKey(t, launcherAccount, "pod-uid-daemon", key)
	if same := r.loginWithKey(t, launcherAccount, "pod-uid-daemon", key); same.ID != first.ID {
		t.Fatalf("the same key logging in again from the same pod = %s, want credential %s", same.ID, first.ID)
	}
	if fresh := r.login(t, launcherAccount, "pod-uid-daemon"); fresh.ID != first.ID {
		t.Fatalf("a new key logging in from the same pod = %s, want credential %s", fresh.ID, first.ID)
	}
	if live := r.liveRows(t, launcherAccount); live != 1 {
		t.Fatalf("live credentials of %s = %d, want the one its pod holds", launcherAccount, live)
	}
}

func TestALaunchersLoginEnrolsThePodsItsServiceLaunches(t *testing.T) {
	r := newPodRig(t)
	cred := r.login(t, launcherAccount, "pod-uid-daemon")
	for _, podUID := range []string{"pod-uid-worker-1", "pod-uid-worker-2"} {
		enr, err := r.enroll(t, cred, workerPodAccount, podUID)
		if err != nil || enr.Subject == nil || *enr.Subject != workerPodAccount {
			t.Fatalf("Create(worker pod %s) = %+v, %v; want it enrolled with subject %s", podUID, enr, err, workerPodAccount)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenLoginEnrolsNoPodOfAnAccountItsServiceDoesNotLaunch(t *testing.T) {
	r := newPodRig(t)
	r.svc.ServicesByAccount["system:serviceaccount:other:another-service-pod"] = "another-service"
	for who, cred := range map[string]Credential{
		"a pod's own login":  r.login(t, selfAccount, "pod-uid-self"),
		"a launcher's login": r.login(t, launcherAccount, "pod-uid-daemon"),
	} {
		for _, account := range []string{strangerPodAccount, "system:serviceaccount:other:another-service-pod"} {
			enr, err := r.enroll(t, cred, account, "pod-uid-"+who+"-"+account)
			if !errors.Is(err, ErrPodNotLaunched) {
				t.Errorf("Create(a %s pod under %s) = %+v, %v; want ErrPodNotLaunched", account, who, enr, err)
			}
		}
	}
}

func TestAServiceLoginAPersonApprovedEnrolsPodsAsBefore(t *testing.T) {
	r := newPodRig(t)
	cred := mintCredential(t, r.svc, nil, str(podLoginService), "legion/legion-daemon")
	for i, account := range []string{workerPodAccount, selfAccount, strangerPodAccount} {
		if enr, err := r.enroll(t, cred, account, "pod-uid-approved-"+string(rune('a'+i))); err != nil {
			t.Fatalf("Create(a %s pod under an approved service login) = %+v, %v; want it enrolled", account, enr, err)
		}
	}
}

func (r podRig) rows(t *testing.T, podUID string) int {
	t.Helper()
	var n int
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select count(*) from enrollments where runtime_id=$1`, podUID).Scan(&n); err != nil {
		t.Fatalf("count enrollments of %s: %v", podUID, err)
	}
	return n
}

func (r podRig) liveRows(t *testing.T, account string) int {
	t.Helper()
	var n int
	if err := r.svc.Store.Pool.QueryRow(context.Background(),
		`select count(*) from launcher_credentials where subject=$1 and revoked_at is null`, account).Scan(&n); err != nil {
		t.Fatalf("count live credentials of %s: %v", account, err)
	}
	return n
}

func (r podRig) revoked(t *testing.T, enrollmentID string) bool {
	t.Helper()
	var ended bool
	if err := r.svc.Store.Pool.QueryRow(context.Background(),
		`select revoked_at is not null from enrollments where id=$1`, enrollmentID).Scan(&ended); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollmentID, err)
	}
	return ended
}

func TestAReplacedLauncherPodEndsItsPredecessorsEnrollments(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	first := r.login(t, launcherAccount, "pod-uid-daemon-one")
	worker, err := r.enroll(t, first, workerPodAccount, "pod-uid-worker")
	if err != nil {
		t.Fatalf("Create(a worker pod under the first launcher pod) = %v", err)
	}

	next := r.login(t, launcherAccount, "pod-uid-daemon-two")
	if next.ID == first.ID {
		t.Fatalf("the replacement launcher pod took credential %s over, want one of its own", first.ID)
	}
	if err := r.svc.Revoke(ctx, next, worker.ID.String(), "launcher:"+next.ID.String()); err != nil {
		t.Fatalf("the replacement ends its predecessor's enrollment: %v", err)
	}
	if !r.revoked(t, worker.ID.String()) {
		t.Fatalf("enrollment %s is still live, want it ended at once rather than at its lease", worker.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestALauncherStillEndsItsOwnEnrollments(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	cred := r.login(t, launcherAccount, "pod-uid-daemon")
	worker, err := r.enroll(t, cred, workerPodAccount, "pod-uid-worker-own")
	if err != nil {
		t.Fatalf("Create(a worker pod) = %v", err)
	}
	if err := r.svc.Revoke(ctx, cred, worker.ID.String(), "launcher:"+cred.ID.String()); err != nil {
		t.Fatalf("the launcher ends the pod it enrolled: %v", err)
	}
	if !r.revoked(t, worker.ID.String()) {
		t.Fatalf("enrollment %s is still live, want it ended", worker.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestASelfEnrolledPodEndsNoOtherPodsEnrollment(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	first := r.login(t, selfAccount, "pod-uid-session-one")
	mine, err := r.enroll(t, first, selfAccount, "pod-uid-session-one")
	if err != nil {
		t.Fatalf("Create(the first session pod's own enrollment) = %v", err)
	}
	second := r.login(t, selfAccount, "pod-uid-session-two")
	if err := r.svc.Revoke(ctx, second, mine.ID.String(), "launcher:"+second.ID.String()); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("Revoke(another session pod's enrollment) = %v, want ErrNotEnrollingCredential", err)
	}
	if r.revoked(t, mine.ID.String()) {
		t.Fatalf("enrollment %s ended, want it untouched", mine.ID)
	}
}

func TestAPodOfAnAccountInBothListsEndsNoOtherPodsEnrollment(t *testing.T) {
	r := newPodRig(t)
	r.svc.ServicesByAccount[selfAccount] = podLoginService
	ctx := context.Background()
	first := r.login(t, selfAccount, "pod-uid-both-one")
	mine, err := r.enroll(t, first, selfAccount, "pod-uid-both-one")
	if err != nil {
		t.Fatalf("Create(the first session pod's own enrollment) = %v", err)
	}
	second := r.login(t, selfAccount, "pod-uid-both-two")
	if enr, err := r.enroll(t, second, selfAccount, "pod-uid-both-two"); err != nil {
		t.Fatalf("Create(the second session pod's own enrollment) = %+v, %v", enr, err)
	}

	if err := r.svc.Revoke(ctx, second, mine.ID.String(), "launcher:"+second.ID.String()); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("Revoke(another session pod's enrollment) = %v, want ErrNotEnrollingCredential", err)
	}
	if r.revoked(t, mine.ID.String()) {
		t.Fatalf("enrollment %s ended, want it untouched", mine.ID)
	}
	if got := r.rows(t, "pod-uid-both-one"); got != 1 {
		t.Fatalf("enrollments naming pod-uid-both-one = %d, want its one live enrollment", got)
	}

	if err := r.svc.Revoke(ctx, first, mine.ID.String(), "launcher:"+first.ID.String()); err != nil {
		t.Fatalf("the pod ends the enrollment its own credential made: %v", err)
	}
	if !r.revoked(t, mine.ID.String()) {
		t.Fatalf("enrollment %s is still live, want it ended by the credential that made it", mine.ID)
	}
}

func TestUnderARowTwoPodsSharedAPodEndsNoOtherPodsEnrollment(t *testing.T) {
	r := newPodRig(t)
	r.svc.ServicesByAccount[selfAccount] = podLoginService
	ctx := context.Background()
	first := r.login(t, selfAccount, "pod-uid-shared-one")
	mine, err := r.enroll(t, first, selfAccount, "pod-uid-shared-one")
	if err != nil {
		t.Fatalf("Create(the first session pod's own enrollment) = %v", err)
	}

	key := newLoginKey(t)
	if _, err := r.svc.Store.Pool.Exec(ctx, `update launcher_credentials set key_thumbprint=$1, public_jwk=$2, pod_uid=$3 where id=$4`,
		key.thumbprint, key.jwk, "pod-uid-shared-two", first.ID); err != nil {
		t.Fatalf("move the row onto the second pod: %v", err)
	}
	second, err := r.svc.CredentialForKey(ctx, first.ID.String(), key.thumbprint)
	if err != nil || second.PodUID != "pod-uid-shared-two" {
		t.Fatalf("the second pod's credential = %+v, %v; want the shared row naming pod-uid-shared-two", second, err)
	}
	if err := r.svc.Revoke(ctx, second, mine.ID.String(), "launcher:"+second.ID.String()); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("Revoke(the first pod's enrollment, by the second pod's login) = %v, want ErrNotEnrollingCredential", err)
	}
	if r.revoked(t, mine.ID.String()) {
		t.Fatalf("enrollment %s ended, want it untouched", mine.ID)
	}

	theirs, err := r.enroll(t, second, selfAccount, "pod-uid-shared-two")
	if err != nil {
		t.Fatalf("Create(the second session pod's own enrollment) = %v", err)
	}
	if err := r.svc.Revoke(ctx, second, theirs.ID.String(), "launcher:"+second.ID.String()); err != nil {
		t.Fatalf("the second pod ends its own enrollment: %v", err)
	}

	again := r.login(t, selfAccount, "pod-uid-shared-one")
	if again.ID == first.ID {
		t.Fatalf("the first pod's next login took the shared row %s back, want a credential of its own", first.ID)
	}
	if err := r.svc.Revoke(ctx, again, mine.ID.String(), "launcher:"+again.ID.String()); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("Revoke(the first pod's enrollment under the shared row, by its own next login) = %v, want ErrNotEnrollingCredential", err)
	}
	if r.revoked(t, mine.ID.String()) {
		t.Fatalf("enrollment %s ended, want it left to its lease", mine.ID)
	}
}

func TestATokenLoginEndsNoEnrollmentOfAnotherServicesPods(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	const otherService, otherPodAccount = "other-service", "system:serviceaccount:other:other-worker"
	r.svc.ServiceLogins[otherLauncherAccount] = ServiceLogin{Service: otherService}
	r.svc.ServicesByAccount[otherPodAccount] = otherService

	theirs := r.login(t, otherLauncherAccount, "pod-uid-other-daemon")
	pod, err := r.enroll(t, theirs, otherPodAccount, "pod-uid-other-worker")
	if err != nil {
		t.Fatalf("Create(the other service's pod) = %v", err)
	}
	ours := r.login(t, launcherAccount, "pod-uid-daemon")
	if err := r.svc.Revoke(ctx, ours, pod.ID.String(), "launcher:"+ours.ID.String()); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("Revoke(another service's pod) = %v, want ErrNotEnrollingCredential", err)
	}
	if r.revoked(t, pod.ID.String()) {
		t.Fatalf("enrollment %s ended, want it untouched", pod.ID)
	}
}

func (r podRig) tokenLoginOf(account, podUID string, key loginKey) TokenLogin {
	expires := time.Now().Add(time.Hour)
	return TokenLogin{
		Subject: account, Service: r.serviceOf(account), Host: "legion/" + account, PodUID: podUID,
		TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
	}
}

func TestTwoLoginsInFlightDoNotWaitForEachOther(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	first, err := r.svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err := r.svc.IssueTokenLoginTx(ctx, first, r.tokenLoginOf(selfAccount, "pod-uid-first", newLoginKey(t))); err != nil {
		t.Fatalf("the first pod's login: %v", err)
	}

	secondKey := newLoginKey(t)
	done := make(chan error, 1)
	go func() {
		second, err := r.svc.Store.Pool.Begin(context.Background())
		if err != nil {
			done <- err
			return
		}
		defer second.Rollback(context.Background())
		_, err = r.svc.IssueTokenLoginTx(context.Background(), second, r.tokenLoginOf(selfAccount, "pod-uid-second", secondKey))
		done <- err
	}()
	if err := testwait.Receive(t, "the second pod's login to finish while the first's is open", done); err != nil {
		t.Fatalf("the second pod's login while the first's is open: %v; the logins of two pods must not wait for each other", err)
	}
}

// TestAPodsOwnLoginReplacesTheEnrollmentOfTheKeyItsPodLost: a restart of a pod's sandbox keeps its
// UID and empties the in-memory volume that held its key, so the pod logs in again and enrols a new
// key. Its own login takes the slot at once and ends the lost key's enrollment as a revoke by that
// login ends it, rather than waiting out the lease of a key nothing holds any more.
func TestAPodsOwnLoginReplacesTheEnrollmentOfTheKeyItsPodLost(t *testing.T) {
	for name, slot := range map[string]string{"the pod's one slot": "", "a named slot": "implementer-g1"} {
		t.Run(name, func(t *testing.T) {
			r := newPodRig(t)
			ctx := context.Background()
			const podUID = "pod-uid-restarted"
			first := r.login(t, selfAccount, podUID)
			in := r.podEnrollment(t, first, selfAccount, podUID)
			in.Slot, in.Thumbprint = slot, "tp-lost-with-the-sandbox"
			lost, err := r.svc.Create(ctx, first, in)
			if err != nil {
				t.Fatalf("Create(the pod's first key) = %v", err)
			}
			grant := insertLiveGrant(t, r.svc, lost.ID)
			request := insertPendingRequest(t, r.svc, lost.ID)

			again := r.login(t, selfAccount, podUID)
			if again.ID != first.ID {
				t.Fatalf("the restarted pod's login = credential %s, want its first login's %s", again.ID, first.ID)
			}
			in = r.podEnrollment(t, again, selfAccount, podUID)
			in.Slot, in.Thumbprint = slot, "tp-made-after-the-restart"
			made, err := r.svc.Create(ctx, again, in)
			if err != nil || made.Existing || made.ID == lost.ID {
				t.Fatalf("Create(a new key of the same pod while the lost key's enrollment %s is live) = %+v, %v; want a new enrollment at once", lost.ID, made, err)
			}
			if !r.revoked(t, lost.ID.String()) {
				t.Errorf("the lost key's enrollment %s is still live, want it ended", lost.ID)
			}
			var grantEnded bool
			if err := r.svc.Store.Pool.QueryRow(ctx, `select revoked_at is not null from grants where id=$1`, grant).Scan(&grantEnded); err != nil || !grantEnded {
				t.Errorf("the lost key's grant %s revoked = %v (%v), want it revoked, as a revoke by the pod's login revokes it", grant, grantEnded, err)
			}
			if holder := grantHolder(t, r.svc, grant); holder != lost.ID {
				t.Errorf("the lost key's grant hangs off %s, want it left on %s: a pod's own enrollment carries nothing to its next", holder, lost.ID)
			}
			actor := "launcher:" + again.ID.String()
			if state, by, audits, _ := requestState(t, r.svc, request); state != "cancelled" || by != actor || audits != 1 {
				t.Errorf("the lost key's pending request = %s by %q with %d audit rows, want cancelled by %s with one", state, by, audits, actor)
			}
			if rows := auditRows(t, r.svc, lost.ID, "enrollment.replaced"); rows != 1 {
				t.Errorf("enrollment.replaced audit rows of %s = %d, want 1", lost.ID, rows)
			}
			var live int
			if err := r.svc.Store.Pool.QueryRow(ctx, `select count(*) from enrollments where runtime_id=$1 and slot=$2 and revoked_at is null`, podUID, slot).Scan(&live); err != nil || live != 1 {
				t.Errorf("live enrollments in the slot = %d (%v), want the new key's alone", live, err)
			}
		})
	}
}

// TestALaunchersNewKeyForAPodStillFindsItsSlotHeld: the slot goes to a new key only from the pod's
// own login. A launcher that logs in again and names another key for a pod it enrolled is refused,
// and the pod's enrollment and grant stay.
func TestALaunchersNewKeyForAPodStillFindsItsSlotHeld(t *testing.T) {
	r := newPodRig(t)
	ctx := context.Background()
	launcher := r.login(t, launcherAccount, "pod-uid-daemon")
	worker, err := r.enroll(t, launcher, workerPodAccount, "pod-uid-worker")
	if err != nil {
		t.Fatalf("Create(a worker pod under the launcher) = %v", err)
	}
	grant := insertLiveGrant(t, r.svc, worker.ID)
	again := r.login(t, launcherAccount, "pod-uid-daemon")
	if again.ID != launcher.ID {
		t.Fatalf("the launcher's second login = credential %s, want %s", again.ID, launcher.ID)
	}
	in := r.podEnrollment(t, again, workerPodAccount, "pod-uid-worker")
	in.Thumbprint = "tp-another-key"
	if made, err := r.svc.Create(ctx, again, in); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("Create(another key for the worker pod, under its launcher's login) = %+v, %v; want ErrAlreadyEnrolled", made, err)
	}
	if r.revoked(t, worker.ID.String()) {
		t.Errorf("the worker pod's enrollment %s ended, want it live", worker.ID)
	}
	if holder := grantHolder(t, r.svc, grant); holder != worker.ID {
		t.Errorf("the worker pod's grant hangs off %s, want %s", holder, worker.ID)
	}
}
