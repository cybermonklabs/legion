package enroll

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

const (
	adaPerson            = "ada@example.com"
	gracePerson          = "grace@example.com"
	adaPodAccount        = "system:serviceaccount:people:ada"
	adaLoginService      = "person-ada"
	adaBatchAccount      = "system:serviceaccount:people:ada-batch"
	adaBatchLoginService = "person-ada-batch"
	adaBoxSession        = "ada-devbox-session"
)

func newPersonPodRig(t *testing.T) podRig {
	t.Helper()
	r := newPodRig(t)
	r.svc.ServiceLogins[adaPodAccount] = ServiceLogin{Service: adaLoginService}
	r.svc.PodOperators = map[string]string{adaPodAccount: adaPerson}
	return r
}

func personLogin(t *testing.T, r podRig, account, podUID, person string) Credential {
	t.Helper()
	ctx := context.Background()
	key := newLoginKey(t)
	login := r.tokenLoginOf(account, podUID, key)
	login.Operator = person
	id, err := r.svc.IssueTokenLogin(ctx, login)
	if err != nil {
		t.Fatalf("IssueTokenLogin(%s, pod %q, operator %s): %v", account, podUID, person, err)
	}
	cred, err := r.svc.CredentialForKey(ctx, id.String(), key.thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", id, err)
	}
	return cred
}

func personsSignIn(t *testing.T, svc *Service, person string) Credential {
	t.Helper()
	ctx := context.Background()
	key := newLoginKey(t)
	expires := time.Now().Add(time.Hour)
	id, err := svc.IssueTokenLogin(ctx, TokenLogin{
		Subject: google.PersonSubject(person, machineAccountEmail, key.thumbprint), Service: machineFleet,
		Operator: person, Host: "example-project/example-zone-a/example-machine-1",
		TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
	})
	if err != nil {
		t.Fatalf("IssueTokenLogin(%s's sign-in): %v", person, err)
	}
	cred, err := svc.CredentialForKey(ctx, id.String(), key.thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", id, err)
	}
	return cred
}

func adaBoxSessionWithGrant(t *testing.T, r podRig) (Enrollment, uuid.UUID) {
	t.Helper()
	box := mintApprovedCredential(t, r.svc, adaPerson, nil, "ada-devbox")
	enr, err := r.svc.Create(context.Background(), box, Enrollment{
		Kind: "session", RuntimeID: "ada-devbox", Thumbprint: "tp-ada-devbox", SessionID: str(adaBoxSession),
	})
	if err != nil {
		t.Fatalf("Create(ada's box session) = %v", err)
	}
	if textOf(enr.Operator) != adaPerson {
		t.Fatalf("ada's box session has operator %s, want %s", textOf(enr.Operator), adaPerson)
	}
	grant := insertLiveGrant(t, r.svc, enr.ID)
	requireLiveGrant(t, r, "ada's box session before any attempt on it", enr.ID, grant)
	return enr, grant
}

func requireLiveGrant(t *testing.T, r podRig, when string, holder, grant uuid.UUID) {
	t.Helper()
	var on uuid.UUID
	var live bool
	if err := r.svc.Store.Pool.QueryRow(context.Background(),
		`select enrollment_id, revoked_at is null and (expires_at is null or expires_at > now()) from grants where id=$1`, grant).Scan(&on, &live); err != nil {
		t.Fatalf("read grant %s: %v", grant, err)
	}
	if ended := r.revoked(t, holder.String()); on != holder || !live || ended {
		t.Fatalf("%s: grant %s hangs off %s and is live %v, and enrollment %s ended %v; want a live grant on the live enrollment %s",
			when, grant, on, live, holder, ended, holder)
	}
}

func ownLiveCredentialIDs(t *testing.T, svc *Service, person string) []uuid.UUID {
	t.Helper()
	creds, err := svc.OwnLiveCredentials(context.Background(), person)
	if err != nil {
		t.Fatalf("OwnLiveCredentials(%s): %v", person, err)
	}
	ids := make([]uuid.UUID, len(creds))
	for i, c := range creds {
		ids[i] = c.ID
	}
	return ids
}

func textOf(p *string) string {
	if p == nil {
		return "<none>"
	}
	return *p
}

// If this test fails because it is brittle, delete it.
func TestAPersonPodLoginEnrolsItsOwnPodAsItsPerson(t *testing.T) {
	r := newPersonPodRig(t)
	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	if !r.svc.PersonPodLogin(cred) || !r.svc.livePersonPodLogin(cred, nil) || textOf(cred.Operator) != adaPerson || cred.PodUID != "pod-uid-ada" {
		t.Fatalf("ada's pod login = %+v with operator %s; want a live person's pod login of %s bound to pod-uid-ada", cred, textOf(cred.Operator), adaPerson)
	}

	enr, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada")
	if err != nil {
		t.Fatalf("Create(ada's own pod) = %v; want it enrolled", err)
	}
	if textOf(enr.Operator) != adaPerson || textOf(enr.Subject) != adaPodAccount {
		t.Fatalf("Create(ada's own pod) = operator %s, subject %s; want %s and %s", textOf(enr.Operator), textOf(enr.Subject), adaPerson, adaPodAccount)
	}
	var kind string
	var operator, subject, session, owner *string
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select kind, operator, subject, session_id, owner from enrollments where id=$1`, enr.ID).
		Scan(&kind, &operator, &subject, &session, &owner); err != nil {
		t.Fatalf("read enrollment %s: %v", enr.ID, err)
	}
	if kind != "pod" || textOf(operator) != adaPerson || textOf(subject) != adaPodAccount || session != nil {
		t.Fatalf("the enrollment row = kind %s, operator %s, subject %s, session %s; want a pod of %s with subject %s and no session",
			kind, textOf(operator), textOf(subject), textOf(session), adaPerson, adaPodAccount)
	}
	if want := exchange.PersonPrincipal(adaPerson); textOf(owner) != want {
		t.Fatalf("the enrollment row records owner %s; want %s, the owner of ada's box, so that the pod's requests are ada's", textOf(owner), want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonPodLoginIsRefusedEveryEnrollmentButItsOwnPod(t *testing.T) {
	const adaWorkerAccount = "system:serviceaccount:people:ada-worker"
	r := newPersonPodRig(t)
	ctx := context.Background()
	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	r.svc.ServicesByAccount[adaWorkerAccount] = adaLoginService
	if !r.svc.launches(cred.Service, adaWorkerAccount) {
		t.Fatalf("BROKER_SERVICES does not bind %s to %s; the row of that account needs the binding to show that the rule never reads it", adaWorkerAccount, adaLoginService)
	}

	for _, tc := range []struct {
		name, account, podUID, session string
		want                           error
		names                          []string
	}{
		{"another pod of its account", adaPodAccount, "pod-uid-ada-sibling", "", ErrPodSelfEnrollOnly, []string{"pod-uid-ada", "pod-uid-ada-sibling"}},
		{"a pod of another account", strangerPodAccount, "pod-uid-stranger", "", ErrPodSelfEnrollOnly, []string{adaPodAccount, strangerPodAccount}},
		{"a pod of an account BROKER_SERVICES binds to its login service", adaWorkerAccount, "pod-uid-ada-worker", "", ErrPodSelfEnrollOnly, []string{adaPodAccount, adaWorkerAccount}},
		{"its own pod under a session name", adaPodAccount, "pod-uid-ada", "ada-pod-session", ErrPodSelfEnrollNoSession, nil},
		{"another pod of its account under a session name", adaPodAccount, "pod-uid-ada-sibling", "ada-pod-session", ErrPodSelfEnrollOnly, nil},
		{"a pod of another account under a session name", strangerPodAccount, "pod-uid-stranger", "ada-pod-session", ErrPodSelfEnrollOnly, nil},
	} {
		var enr Enrollment
		var err error
		if tc.session == "" {
			enr, err = r.enroll(t, cred, tc.account, tc.podUID)
		} else {
			enr, err = r.enrollSession(t, cred, tc.account, tc.podUID, tc.session)
		}
		if !errors.Is(err, tc.want) {
			t.Errorf("Create(%s) = enrollment %s, %v; want %v", tc.name, enr.ID, err, tc.want)
			continue
		}
		for _, name := range tc.names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("Create(%s) = %q; want the refusal to name %s", tc.name, err, name)
			}
		}
		if got := r.rows(t, tc.podUID); got != 0 {
			t.Errorf("enrollments naming %s after Create(%s) = %d, want none", tc.podUID, tc.name, got)
		}
	}

	box, grant := adaBoxSessionWithGrant(t, r)
	enr, err := r.svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "pod-uid-ada", Thumbprint: "tp-ada-pod-as-session", SessionID: str(adaBoxSession)})
	if !errors.Is(err, ErrOperatorMismatch) {
		t.Errorf("Create(kind session under ada's box session %q) = enrollment %s, %v; want ErrOperatorMismatch: it would adopt grant %s off the box session %s",
			adaBoxSession, enr.ID, err, grant, box.ID)
	}
	requireLiveGrant(t, r, "after the session enrollment under ada's box session name", box.ID, grant)
	if got := r.rows(t, "pod-uid-ada"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-ada after the refusals = %d, want none", got)
	}

	if _, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada"); err != nil {
		t.Fatalf("Create(ada's own pod, no session name) = %v; want it enrolled", err)
	}
}

func TestAPersonPodRuleLeavesAMachineLoginAndASignInRefusedAPod(t *testing.T) {
	r := newPersonPodRig(t)
	box := mintApprovedCredential(t, r.svc, adaPerson, nil, "ada-devbox")
	if box.Subject != nil || textOf(box.Operator) != adaPerson {
		t.Fatalf("ada's machine login = subject %s, operator %s; want no subject and operator %s", textOf(box.Subject), textOf(box.Operator), adaPerson)
	}
	signIn := personsSignIn(t, r.svc, adaPerson)
	if signIn.Subject == nil || r.svc.Subjects.ReadSubject(*signIn.Subject).Kind != identity.SubjectSignIn || textOf(signIn.Operator) != adaPerson {
		t.Fatalf("ada's sign-in = subject %s, operator %s; want a sign-in's subject and operator %s", textOf(signIn.Subject), textOf(signIn.Operator), adaPerson)
	}
	for _, tc := range []struct {
		name string
		cred Credential
	}{{"ada's machine login", box}, {"ada's sign-in on a machine", signIn}} {
		if r.svc.PersonPodLogin(tc.cred) {
			t.Errorf("PersonPodLogin(%s) = true, want false", tc.name)
		}
		if enr, err := r.enroll(t, tc.cred, adaPodAccount, "pod-uid-ada"); !errors.Is(err, ErrOperatorMismatch) {
			t.Errorf("Create(ada's pod) under %s = enrollment %s, %v; want ErrOperatorMismatch", tc.name, enr.ID, err)
		}
	}
	if got := r.rows(t, "pod-uid-ada"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-ada = %d, want none", got)
	}

	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	if _, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada"); err != nil {
		t.Fatalf("Create(ada's pod) under ada's pod login = %v; want it enrolled", err)
	}
}

func TestAPersonPodLoginEndsItsOwnPodAlone(t *testing.T) {
	r := newPersonPodRig(t)
	ctx := context.Background()
	r.svc.ServiceLogins[adaBatchAccount] = ServiceLogin{Service: adaBatchLoginService}
	r.svc.PodOperators[adaBatchAccount] = adaPerson

	first := personLogin(t, r, adaPodAccount, "pod-uid-ada-one", adaPerson)
	mine, err := r.enroll(t, first, adaPodAccount, "pod-uid-ada-one")
	if err != nil {
		t.Fatalf("Create(the first pod's own enrollment) = %v", err)
	}
	second := personLogin(t, r, adaPodAccount, "pod-uid-ada-two", adaPerson)
	sibling, err := r.enroll(t, second, adaPodAccount, "pod-uid-ada-two")
	if err != nil {
		t.Fatalf("Create(the sibling pod's own enrollment) = %v", err)
	}
	again := personLogin(t, r, adaPodAccount, "pod-uid-ada-one", adaPerson)
	if again.ID != first.ID || again.PodUID != "pod-uid-ada-one" {
		t.Fatalf("the first pod's next login = %+v, want credential %s on pod-uid-ada-one", again, first.ID)
	}
	if second.ID == first.ID {
		t.Fatalf("the sibling pod took credential %s over, want one credential per pod", first.ID)
	}

	batch := personLogin(t, r, adaBatchAccount, "pod-uid-ada-batch", adaPerson)
	batchPod, err := r.enroll(t, batch, adaBatchAccount, "pod-uid-ada-batch")
	if err != nil {
		t.Fatalf("Create(the pod of ada's second mapped account) = %v", err)
	}
	if textOf(batchPod.Operator) != textOf(again.Operator) {
		t.Fatalf("the second account's pod has operator %s, want the login's %s, so that the operator test admits the revoke below and the enrolling credential decides it",
			textOf(batchPod.Operator), textOf(again.Operator))
	}
	box, grant := adaBoxSessionWithGrant(t, r)

	by := record.LauncherActor(again.ID.String())
	for _, tc := range []struct {
		name string
		id   uuid.UUID
		want error
	}{
		{"a sibling pod's enrollment", sibling.ID, ErrNotEnrollingCredential},
		{"the pod of ada's second mapped account", batchPod.ID, ErrNotEnrollingCredential},
		{"ada's box session", box.ID, ErrOperatorMismatch},
	} {
		if err := r.svc.Revoke(ctx, again, tc.id.String(), by); !errors.Is(err, tc.want) {
			t.Errorf("Revoke(%s, enrollment %s) = %v; want %v", tc.name, tc.id, err, tc.want)
		}
		if r.revoked(t, tc.id.String()) {
			t.Errorf("Revoke(%s) ended enrollment %s; want it untouched", tc.name, tc.id)
		}
	}
	requireLiveGrant(t, r, "after the revoke of ada's box session", box.ID, grant)

	if err := r.svc.Revoke(ctx, again, mine.ID.String(), by); err != nil {
		t.Fatalf("Revoke(its own pod's enrollment) = %v; want it ended", err)
	}
	if !r.revoked(t, mine.ID.String()) {
		t.Fatalf("enrollment %s is still live, want it ended by its own pod", mine.ID)
	}
}

func TestAStalePersonPodLoginActsOnNothing(t *testing.T) {
	for _, change := range []struct {
		name  string
		apply func(r podRig)
	}{
		{"the setting drops the account", func(r podRig) { delete(r.svc.PodOperators, adaPodAccount) }},
		{"the setting moves the account to another person", func(r podRig) { r.svc.PodOperators[adaPodAccount] = gracePerson }},
	} {
		t.Run(change.name, func(t *testing.T) {
			r := newPersonPodRig(t)
			ctx := context.Background()
			cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
			own, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada")
			if err != nil {
				t.Fatalf("Create(its own pod) while the setting maps the account to ada = %v", err)
			}
			box, grant := adaBoxSessionWithGrant(t, r)

			change.apply(r)
			var stored *string
			if err := r.svc.Store.Pool.QueryRow(ctx, `select operator from launcher_credentials where id=$1`, cred.ID).Scan(&stored); err != nil {
				t.Fatalf("read credential %s: %v", cred.ID, err)
			}
			if textOf(stored) != adaPerson || !r.svc.PersonPodLogin(cred) || r.svc.livePersonPodLogin(cred, nil) {
				t.Fatalf("after %s, the login's row names %s, PersonPodLogin %v, live %v; want ada's stale pod login, which the setting no longer admits",
					change.name, textOf(stored), r.svc.PersonPodLogin(cred), r.svc.livePersonPodLogin(cred, nil))
			}

			if enr, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada"); !errors.Is(err, ErrOperatorMismatch) {
				t.Errorf("Create(its own pod) under the stale login = enrollment %s (existing %v), %v; want ErrOperatorMismatch", enr.ID, enr.Existing, err)
			}
			enr, err := r.svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "pod-uid-ada", Thumbprint: "tp-ada-pod-as-session", SessionID: str(adaBoxSession)})
			if !errors.Is(err, ErrOperatorMismatch) {
				t.Errorf("Create(kind session under ada's box session %q) under the stale login = enrollment %s, %v; want ErrOperatorMismatch: it would adopt grant %s off the box session %s",
					adaBoxSession, enr.ID, err, grant, box.ID)
			}
			requireLiveGrant(t, r, "after the stale login's session enrollment", box.ID, grant)

			by := record.LauncherActor(cred.ID.String())
			for _, tc := range []struct {
				name string
				id   uuid.UUID
			}{{"ada's box session", box.ID}, {"its own pod's enrollment", own.ID}} {
				if err := r.svc.Revoke(ctx, cred, tc.id.String(), by); !errors.Is(err, ErrOperatorMismatch) {
					t.Errorf("Revoke(%s, enrollment %s) under the stale login = %v; want ErrOperatorMismatch", tc.name, tc.id, err)
				}
				if r.revoked(t, tc.id.String()) {
					t.Errorf("the stale login's Revoke(%s) ended enrollment %s; want it untouched", tc.name, tc.id)
				}
			}
			requireLiveGrant(t, r, "after the stale login's revoke of ada's box session", box.ID, grant)
		})
	}
}

func TestAPersonPodLoginIsListedAndRevokedAsItsPersonsOwn(t *testing.T) {
	r := newPersonPodRig(t)
	ctx := context.Background()
	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	pod, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada")
	if err != nil {
		t.Fatalf("Create(ada's own pod) = %v", err)
	}
	daemon := r.login(t, launcherAccount, "pod-uid-daemon")

	listed := func(when string, ids ...uuid.UUID) {
		t.Helper()
		adaAll, adaOwn := liveCredentialIDs(t, r.svc, adaPerson), ownLiveCredentialIDs(t, r.svc, adaPerson)
		graceAll, graceOwn := liveCredentialIDs(t, r.svc, gracePerson), ownLiveCredentialIDs(t, r.svc, gracePerson)
		if !slices.Contains(graceAll, daemon.ID) || slices.Contains(adaOwn, daemon.ID) {
			t.Fatalf("%s: LiveCredentials(grace) = %v and OwnLiveCredentials(ada) = %v; want the daemon's login %s in the first and not in the second, as for any service's login",
				when, graceAll, adaOwn, daemon.ID)
		}
		for _, id := range ids {
			if !slices.Contains(adaAll, id) || !slices.Contains(adaOwn, id) {
				t.Errorf("%s: LiveCredentials(ada) = %v and OwnLiveCredentials(ada) = %v; want ada's pod login %s in both", when, adaAll, adaOwn, id)
			}
			if slices.Contains(graceAll, id) || slices.Contains(graceOwn, id) {
				t.Errorf("%s: LiveCredentials(grace) = %v and OwnLiveCredentials(grace) = %v; want ada's pod login %s in neither", when, graceAll, graceOwn, id)
			}
		}
	}
	listed("ada's pod login", cred.ID)

	podless := r.login(t, adaPodAccount, "")
	if podless.Operator != nil || podless.PodUID != "" {
		t.Fatalf("the login from a token bound to no pod = operator %s, pod %q; want no operator and no pod, as machine.Service.TokenLogin issues it", textOf(podless.Operator), podless.PodUID)
	}
	if podless.ID == cred.ID {
		t.Fatalf("the login from a token bound to no pod moved the pod's credential %s, want a row of its own", cred.ID)
	}
	listed("after a login of the account from a token bound to no pod", cred.ID, podless.ID)

	for _, revoke := range []struct {
		name string
		fn   func(ctx context.Context, id, person, actor string) error
	}{{"RevokeCredential", r.svc.RevokeCredential}, {"RevokeOwnCredential", r.svc.RevokeOwnCredential}} {
		if err := revoke.fn(ctx, cred.ID.String(), gracePerson, record.HumanActor(gracePerson)); !errors.Is(err, ErrNotApprover) {
			t.Errorf("%s(ada's pod login %s) by grace = %v; want ErrNotApprover", revoke.name, cred.ID, err)
		}
	}
	if r.revoked(t, pod.ID.String()) {
		t.Fatalf("grace's refused revokes ended ada's pod enrollment %s", pod.ID)
	}

	if err := r.svc.RevokeCredential(ctx, cred.ID.String(), adaPerson, record.HumanActor(adaPerson)); err != nil {
		t.Fatalf("RevokeCredential(ada's pod login) by ada = %v; want it ended", err)
	}
	if !r.revoked(t, pod.ID.String()) {
		t.Fatalf("enrollment %s is still live, want it ended with ada's pod login", pod.ID)
	}

	next := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	if next.ID == cred.ID {
		t.Fatalf("the pod's next login = credential %s, want a new one: the revoke ended %s", next.ID, cred.ID)
	}
	nextPod, err := r.enroll(t, next, adaPodAccount, "pod-uid-ada")
	if err != nil {
		t.Fatalf("Create(ada's own pod) under the next login = %v", err)
	}
	if err := r.svc.RevokeOwnCredential(ctx, next.ID.String(), adaPerson, record.HumanActor(adaPerson)); err != nil {
		t.Fatalf("RevokeOwnCredential(ada's next pod login) by ada = %v; want it ended", err)
	}
	if !r.revoked(t, nextPod.ID.String()) {
		t.Fatalf("enrollment %s is still live, want it ended with ada's next pod login", nextPod.ID)
	}
}

func newPersonPodProjectsRig(t *testing.T) (podRig, *projectaccesstest.Server) {
	t.Helper()
	r := newPersonPodRig(t)
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: gracePerson, Listed: []string{adaPerson}},
		"ELSE": {Visibility: "private", Owner: gracePerson},
		"PUB":  {Visibility: "public", Owner: gracePerson},
	}, map[string]string{adaPerson: projectaccess.MemberFull})
	r.svc.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	return r, dispatch
}

func (r podRig) enrollNaming(t *testing.T, cred Credential, account, podUID string, projects ...string) (Enrollment, error) {
	t.Helper()
	in := r.podEnrollment(t, cred, account, podUID)
	in.Projects = projects
	return r.svc.Create(context.Background(), cred, in)
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodNamingAProjectItsPersonCannotSeeIsRefused(t *testing.T) {
	r, _ := newPersonPodProjectsRig(t)
	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	for _, c := range []struct {
		projects []string
		unseen   string
	}{
		{[]string{"ELSE"}, "ELSE"},
		{[]string{"PRIV", "ELSE"}, "ELSE"},
	} {
		_, err := r.enrollNaming(t, cred, adaPodAccount, "pod-uid-ada", c.projects...)
		if !errors.Is(err, ErrProjectNotVisible) || !strings.Contains(err.Error(), c.unseen) {
			t.Errorf("Create(ada's pod, naming %v) = %v; want ErrProjectNotVisible naming %s", c.projects, err, c.unseen)
		}
	}
	if got := r.rows(t, "pod-uid-ada"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-ada after the refusals = %d, want none", got)
	}
}

func TestAFullMembersPodEnrollsAsBefore(t *testing.T) {
	r, _ := newPersonPodProjectsRig(t)
	first := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	enr, err := r.enrollNaming(t, first, adaPodAccount, "pod-uid-ada")
	if err != nil || enr.Projects != nil {
		t.Fatalf("Create(ada's pod, naming no project) = projects %v, %v; want it enrolled naming none", enr.Projects, err)
	}

	next := personLogin(t, r, adaPodAccount, "pod-uid-ada-two", adaPerson)
	named, err := r.enrollNaming(t, next, adaPodAccount, "pod-uid-ada-two", "PUB", "PRIV")
	if err != nil || !slices.Equal(named.Projects, []string{"PRIV", "PUB"}) {
		t.Fatalf("Create(ada's next pod, naming PUB and PRIV) = projects %v, %v; want it enrolled naming [PRIV PUB]", named.Projects, err)
	}
}

func TestAPersonsPodNamingProjectsIsRefusedWhileDispatchCannotCheckThem(t *testing.T) {
	r, dispatch := newPersonPodProjectsRig(t)
	dispatch.SetDown(true)
	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	for _, projects := range [][]string{{"PRIV"}, nil} {
		_, err := r.enrollNaming(t, cred, adaPodAccount, "pod-uid-ada", projects...)
		var uncheckable *projectaccess.MemberKindUncheckable
		if !errors.As(err, &uncheckable) {
			t.Fatalf("Create(ada's pod, naming %v, Dispatch down) = %v; want *projectaccess.MemberKindUncheckable", projects, err)
		}
	}
	if got := r.rows(t, "pod-uid-ada"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-ada after the refusals = %d, want none", got)
	}

	r.svc.Projects = nil
	next := personLogin(t, r, adaPodAccount, "pod-uid-ada-two", adaPerson)
	if _, err := r.enrollNaming(t, next, adaPodAccount, "pod-uid-ada-two", "PRIV"); !errors.Is(err, ErrProjectsUnchecked) {
		t.Fatalf("Create(ada's pod, naming PRIV, no client) = %v; want ErrProjectsUnchecked", err)
	}
	if got := r.rows(t, "pod-uid-ada-two"); got != 0 {
		t.Fatalf("enrollments naming pod-uid-ada-two after the refusal = %d, want none", got)
	}
}
