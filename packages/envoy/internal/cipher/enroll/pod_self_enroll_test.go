// pod_self_enroll_test.go drives the pods a service's token login may enrol: the pod whose own
// token made it, and the pods of an account BROKER_SERVICES binds to its service — the Legion
// daemon's workers — and nothing else. It also drives the per-pod machine login behind the first
// of those: every pod of an account may hold a login at the same time, each with its own key and
// its own pod.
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
	// podLoginService is the service every login below logs in as.
	podLoginService = "legion-daemon"
	// selfAccount is an account BROKER_SERVICE_LOGINS lists: the pods that run as it hold a
	// login of their own and enrol themselves. newPodRig leaves BROKER_SERVICES binding it for
	// no service's pods, and each test of an account both settings name binds it to
	// podLoginService itself.
	selfAccount = "system:serviceaccount:legion:k8s-session"
	// launcherAccount is the account a launcher logs in as, and workerPodAccount the account the
	// pods it launches run as, which BROKER_SERVICES binds to the launcher's service.
	launcherAccount  = "system:serviceaccount:legion:legion-daemon"
	workerPodAccount = "system:serviceaccount:legion:legion-worker"
	// otherLauncherAccount is a second service's launcher login.
	otherLauncherAccount = "system:serviceaccount:other:other-daemon"
	// strangerPodAccount is an account no setting binds to anything: no login enrols its pods.
	strangerPodAccount = "system:serviceaccount:other:stranger"
)

// podRig is a Service with a pod verifier and the one BROKER_SERVICES binding of the deployment
// this file models, so a test mints projected tokens and the token logins that present them.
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

// token is account's projected token, bound to pod podUID ("" for a token bound to no pod).
func (r podRig) token(t *testing.T, account, podUID string) string {
	t.Helper()
	if podUID == "" {
		return r.issuer.Mint(t, r.key, r.issuer.Claims(account, testAudience))
	}
	return mintPodToken(t, r.issuer, r.key, account, podUID)
}

// login issues account's launcher credential as its token login does, from a token bound to pod
// podUID ("" for one bound to no pod), with a fresh key, and reads it back as Create sees it.
func (r podRig) login(t *testing.T, account, podUID string) Credential {
	t.Helper()
	return r.loginWithKey(t, account, podUID, newLoginKey(t))
}

// loginKey is one machine login's key, as its request object proved it.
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

// serviceOf is the service BROKER_SERVICE_LOGINS gives account, as machine.Service.TokenLogin
// resolves it before issuing the credential.
func (r podRig) serviceOf(account string) string {
	return r.svc.ServiceLogins[account].Service
}

// loginWithKey is login proving key, so a test can log in twice with one key as a daemon does.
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

// podEnrollment is the pod enrollment account's pod podUID presents under cred, the one row
// enroll and enrollSession both send.
func (r podRig) podEnrollment(t *testing.T, cred Credential, account, podUID string) Enrollment {
	t.Helper()
	return Enrollment{
		Kind: "pod", RuntimeID: podUID, Thumbprint: "tp-" + podUID + "-" + cred.ID.String(),
		PodToken: r.token(t, account, podUID),
	}
}

// enroll enrols podUID under cred with the token account presents for it.
func (r podRig) enroll(t *testing.T, cred Credential, account, podUID string) (Enrollment, error) {
	t.Helper()
	return r.svc.Create(context.Background(), cred, r.podEnrollment(t, cred, account, podUID))
}

// enrollSession is enroll stating session as the agent session the enrollment belongs to: what
// the daemon sends for each worker pod it starts, and what a pod picking a name for itself would
// send.
func (r podRig) enrollSession(t *testing.T, cred Credential, account, podUID, session string) (Enrollment, error) {
	t.Helper()
	in := r.podEnrollment(t, cred, account, podUID)
	in.SessionID = str(session)
	return r.svc.Create(context.Background(), cred, in)
}

// TestAPodsOwnLoginEnrolsItsOwnPodAlone: a pod that logs in with its own projected token holds a
// credential bound to that one pod, and it enrols that pod. Another pod UID of the same account,
// whose token it would have to have read out of that pod, is refused ErrPodSelfEnrollOnly — the
// narrowing kind vm already makes, without which one pod holding such a login enrols every pod
// whose token it can read. A request carrying both faults, another pod UID and a session name,
// is answered the pod UID's refusal: podUnderTokenLogin reads the pod UID first.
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

// TestAnAccountInBothListsEnrolsItsOwnPodAlone: a session pod runs as an account that
// BROKER_SERVICE_LOGINS lists and BROKER_SERVICES binds for the service's pods, the pair
// config.Load accepts, so every such pod logs the service in and enrols itself. The binding
// does not widen that login: podUnderTokenLogin reads the login's own account first, so the same
// pod asking for another pod UID of the account is ErrPodSelfEnrollOnly and never allowed as a
// pod its service launches.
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

// TestAPodEnrollingItselfStatesNoSessionNameAndTakesNoSiblingsGrant: the account these pods run
// as is in both settings — BROKER_SERVICE_LOGINS lists it, so each of its pods logs the service
// in and enrols itself, and BROKER_SERVICES binds it, so the daemon enrols pods of that account
// and states each one's session name. Every pod of the account therefore enrols under one carry
// principal, so a session name a pod picked for itself is a name a sibling pod holds, and the
// enrolment would take that sibling's live grant off it (adopt) and leave the sibling running
// with nothing. Create refuses the name instead (ErrPodSelfEnrollNoSession) before it writes
// anything: the sibling keeps its grant and its enrollment, and the pod enrols itself with no
// name, as `agent-secrets enroll --pod` has always sent it. The launcher's own enrolment is left
// alone — it states a session name for each pod it starts, and the next pod of that session
// takes the grant as before.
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

// TestEveryPodOfAnAccountHoldsItsOwnLoginAtOnce: several pods run as one self-enrolling account at
// the same time, so each holds a machine login of its own, with its own key and its own pod, and
// one pod's login never takes another's over. Each enrols its own pod and is refused the other's.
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

// TestRevokingOnePodsLoginEndsThatPodsEnrollmentsAlone: a person revoking the machine login of one
// pod of a ServiceAccount (RevokeCredential, the revoke of the machine-logins page) ends the
// enrollment that login made and nothing of a sibling pod's. Each pod's login is a credential of
// its own, so the sibling's credential and the enrollment it made stay live. Were the account to
// hold one login, both pods would enrol under it, and revoking either pod's login would end
// every pod's enrollment of the account.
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

// TestALoginBoundToNoPodIsItsAccountsOne: a token `kubectl create token` mints carries no pod, so
// every such login of an account is the same credential, as a launcher's is, and it belongs to no
// pod, so it enrols none of its own account's pods.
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

// TestALoginRelogsInFromItsOwnPodUnderTheSameCredential: a daemon that logs in again from the same
// pod, proving the key it already holds, keeps its credential id, so every pod it enrolled stays
// under it. The same holds when it mints a new key, as a restarted process does.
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

// TestALaunchersLoginEnrolsThePodsItsServiceLaunches: the Legion daemon logs in as its own account
// from its own pod and enrols pods running as the account BROKER_SERVICES binds to its service,
// several of them, none of them its own pod.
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

// TestATokenLoginEnrolsNoPodOfAnAccountItsServiceDoesNotLaunch: the whole authorization of a token
// login is the deployment's settings, so a pod token it was handed proves whose pod the token is
// and never who may enrol it. A pod of an account BROKER_SERVICES binds to no service, or to
// another service than the login's, is ErrPodNotLaunched — including under a pod's own login,
// which would otherwise reach every account but its own.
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

// TestAServiceLoginAPersonApprovedEnrolsPodsAsBefore: a service's login a person approved through a
// machine-login code carries no subject at all. A person's approval is its authorization, not the
// deployment's settings, so neither rule reaches it and it enrols the pods it launches, whatever
// account they run as.
func TestAServiceLoginAPersonApprovedEnrolsPodsAsBefore(t *testing.T) {
	r := newPodRig(t)
	cred := mintCredential(t, r.svc, nil, str(podLoginService), "legion/legion-daemon")
	for i, account := range []string{workerPodAccount, selfAccount, strangerPodAccount} {
		if enr, err := r.enroll(t, cred, account, "pod-uid-approved-"+string(rune('a'+i))); err != nil {
			t.Fatalf("Create(a %s pod under an approved service login) = %+v, %v; want it enrolled", account, enr, err)
		}
	}
}

// rows counts the enrollments naming podUID, live or not.
func (r podRig) rows(t *testing.T, podUID string) int {
	t.Helper()
	var n int
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select count(*) from enrollments where runtime_id=$1`, podUID).Scan(&n); err != nil {
		t.Fatalf("count enrollments of %s: %v", podUID, err)
	}
	return n
}

// liveRows counts account's live launcher credentials.
func (r podRig) liveRows(t *testing.T, account string) int {
	t.Helper()
	var n int
	if err := r.svc.Store.Pool.QueryRow(context.Background(),
		`select count(*) from launcher_credentials where subject=$1 and revoked_at is null`, account).Scan(&n); err != nil {
		t.Fatalf("count live credentials of %s: %v", account, err)
	}
	return n
}

// revoked reports whether the enrollment has ended.
func (r podRig) revoked(t *testing.T, enrollmentID string) bool {
	t.Helper()
	var ended bool
	if err := r.svc.Store.Pool.QueryRow(context.Background(),
		`select revoked_at is not null from enrollments where id=$1`, enrollmentID).Scan(&ended); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollmentID, err)
	}
	return ended
}

// TestAReplacedLauncherPodEndsItsPredecessorsEnrollments: a machine login is per pod, so the pod
// that replaces a launcher holds a credential of its own, not its predecessor's. Without this it
// could end none of the enrollments the pods before it made, and the first boot after a deploy
// replaces every launcher at once, leaving every enrollment they made to run to its lease with
// nothing able to revoke it. The new credential ends them at once: same ServiceAccount, same
// service, and a pod of an account BROKER_SERVICES binds to that service.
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

// TestALauncherStillEndsItsOwnEnrollments: the rule above adds to the enrolling credential's own
// revoke and replaces nothing — a launcher ends the pods it enrolled itself, as before.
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

// TestASelfEnrolledPodEndsNoOtherPodsEnrollment: the account these session pods run as is one
// BROKER_SERVICES binds to nothing, so no service launches them and one session pod can never
// end another's enrollment, whichever of them logged in last. This is what keeps the
// replaced-launcher rule to launchers; the account BROKER_SERVICES does bind is the test below.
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

// TestAPodOfAnAccountInBothListsEndsNoOtherPodsEnrollment: an account BROKER_SERVICE_LOGINS
// lists and BROKER_SERVICES binds for the service's pods — the pair config.Load accepts —
// makes every session pod of that account both a login of the service and a pod that service
// launches, so the launcher relation holds between any two of them and, left at that, either
// could end the other's enrollment. Revoke's own-account branch answers a pod enrollment of the
// login's own account itself (ownPod), before the launcher relation is read at all, so the
// second pod is refused the first's enrollment. The half that keeps working: the credential
// that made the enrollment, which is the first pod's own, still ends it.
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

// TestUnderARowTwoPodsSharedAPodEndsNoOtherPodsEnrollment: a row made before migration 0064 can
// hold the enrollments of two pods of one account, since until then each login of any pod of the
// account moved that one row onto its own key and pod. The row then names the pod that logged in
// last, and that pod's credential is the enrolling credential of the other pod's enrollment as
// well, so the enrolling-credential test reads true for it and sameLauncher is never consulted.
// The other pod stays live, its enrollment key renewing on, since Renew holds no pod enrollment
// to its launcher's liveness, so only the pod uid in Revoke's own-account branch keeps one live
// session pod from ending another's. The pod that holds the row still ends its own enrollment.
// The other pod's next login is a credential of its own, which made none of the row's
// enrollments, so its enrollment under the row ends at its lease.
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

// TestATokenLoginEndsNoEnrollmentOfAnotherServicesPods: the same ServiceAccount is not enough on
// its own — the pod's account must be one BROKER_SERVICES binds to the login's own service, so a
// login of one service ends nothing of another's pods.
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

// tokenLoginOf is one token login of account from pod podUID, as machine.Service.TokenLogin
// hands it to IssueTokenLoginTx.
func (r podRig) tokenLoginOf(account, podUID string, key loginKey) TokenLogin {
	expires := time.Now().Add(time.Hour)
	return TokenLogin{
		Subject: account, Service: r.serviceOf(account), Host: "legion/" + account, PodUID: podUID,
		TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
	}
}

// TestTwoLoginsInFlightDoNotWaitForEachOther: two pods of one account log in at once, each in a
// transaction of its own and neither committed, and both finish. Each login writes the row of its
// own pod, so neither waits on the other's; were the account to hold one login, the second would
// wait on the first's uncommitted row and then move it onto its own key.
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
