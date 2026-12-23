// pod_person_test.go drives a person's pod of a role namespace (podperson): every person's pod of
// the namespace runs as its one account, and the pod's owner label names its person. The pod enrols
// as that person under a session named for its UID, its enrolment and each renewal ask the cluster
// again, each of its signed calls asks the roster again, and its person alone lists and revokes its
// login, also while the roster refuses them.
package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// podPersonIssuer is the cluster the person pods run on; podPersonAccount the one account
	// every person's pod of engineering runs as, which no setting names.
	podPersonIssuer  = "central"
	podPersonAccount = "system:serviceaccount:engineering:agent-session"
	// engineeringRoster is engineering's roster group.
	engineeringRoster = "engineering@example.com"
)

// podPersonRig is a Service that trusts one named cluster, whose engineering namespace is a role
// namespace whose roster group lists ada and grace, with no setting naming any account.
type podPersonRig struct {
	svc     *Service
	issuer  *oidctest.Issuer
	key     *oidctest.Key
	cluster *podpersontest.Cluster
	groups  *groupstest.Directory
}

func newPodPersonRig(t *testing.T) podPersonRig {
	t.Helper()
	svc := newService(t)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "central-key")
	svc.Issuers = []oidc.NamedIssuer{{Name: podPersonIssuer, URL: issuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{Issuers: svc.Issuers})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	svc.Pod = pods.PodVerifier([]string{testAudience})
	svc.ServiceLogins, svc.ServicesByAccount, svc.PodOperators = nil, nil, nil
	cluster := podpersontest.New()
	directory := groupstest.New()
	directory.Set(engineeringRoster, adaPerson, gracePerson)
	svc.Persons = &podperson.Persons{
		Issuer: podPersonIssuer, Rosters: map[string]string{"engineering": engineeringRoster}, Domain: "example.com",
		Audiences: []string{testAudience}, Cluster: cluster, Groups: directory,
	}
	return podPersonRig{svc: svc, issuer: issuer, key: key, cluster: cluster, groups: directory}
}

// pod runs the pod podName of UID podUID in engineering, as the namespace's account, labelled as
// owner's, and answers its projected token, which names the pod and its UID as a kubelet's does
// and which the cluster accepts.
func (r podPersonRig) pod(t *testing.T, podName, podUID, owner string) string {
	t.Helper()
	claims := r.issuer.Claims(podPersonAccount, testAudience)
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatal(err)
	}
	merged["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": podName, "uid": podUID}}
	token := r.issuer.Mint(t, r.key, merged)
	r.cluster.AddPod(token, podPersonAccount, "engineering", podName, podUID, podpersontest.Owned(owner), testAudience)
	return token
}

// login issues the credential of the pod podUID's token login as person, as
// machine.Service.TokenLogin issues it once the cluster names person the pod's owner: under the
// person login service, with person as its operator, recording the cluster's issuer. It reads it
// back as Create sees it.
func (r podPersonRig) login(t *testing.T, person, podName, podUID string) Credential {
	t.Helper()
	ctx := context.Background()
	key := newLoginKey(t)
	expires := time.Now().Add(10 * time.Minute)
	id, err := r.svc.IssueTokenLogin(ctx, TokenLogin{
		Subject: podPersonAccount, Service: podperson.LoginService, Host: "engineering/agent-session", PodUID: podUID,
		Operator: person, Issuer: r.issuer.URL(), TokenExpires: expires, Thumbprint: key.thumbprint, JWK: key.jwk, Expires: expires,
	})
	if err != nil {
		t.Fatalf("IssueTokenLogin(%s's pod %s): %v", person, podName, err)
	}
	cred, err := r.svc.CredentialForKey(ctx, id.String(), key.thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", id, err)
	}
	return cred
}

// enroll enrols the pod podUID under cred with token.
func (r podPersonRig) enroll(cred Credential, token, podUID string, session *string) (Enrollment, error) {
	return r.svc.Create(context.Background(), cred, Enrollment{
		Kind: "pod", RuntimeID: podUID, Thumbprint: "tp-" + podUID + "-" + cred.ID.String(), PodToken: token, SessionID: session,
	})
}

// running is a pod that has logged in and enrolled as person: its token, its login and its
// enrollment.
type running struct {
	token string
	cred  Credential
	enr   Enrollment
}

// start runs, logs in and enrols the pod podName of UID podUID, labelled as owner's.
func (r podPersonRig) start(t *testing.T, owner, podName, podUID string) running {
	t.Helper()
	token := r.pod(t, podName, podUID, ownerLocal(owner))
	cred := r.login(t, owner, podName, podUID)
	enr, err := r.enroll(cred, token, podUID, nil)
	if err != nil {
		t.Fatalf("Create(%s's pod %s) = %v, want it enrolled", owner, podName, err)
	}
	return running{token: token, cred: cred, enr: enr}
}

// ownerLocal is the local part of person, the value of their pods' owner label.
func ownerLocal(person string) string {
	local, _, _ := strings.Cut(person, "@")
	return local
}

// sessionOf is the session name enrollment records, "" for none.
func (r podPersonRig) sessionOf(t *testing.T, enrollment uuid.UUID) string {
	t.Helper()
	var session *string
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select session_id from enrollments where id=$1`, enrollment).Scan(&session); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollment, err)
	}
	return textOf(session)
}

// live reports whether enrollment is live: not revoked, its lease not lapsed.
func (r podPersonRig) live(t *testing.T, enrollment uuid.UUID) bool {
	t.Helper()
	var live bool
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select revoked_at is null and enrollment_lease_live(lease_expires_at) from enrollments where id=$1`, enrollment).Scan(&live); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollment, err)
	}
	return live
}

// listed reports whether person's list (LiveCredentials, or OwnLiveCredentials when own) holds
// login id, and the Person it names.
func (r podPersonRig) listed(t *testing.T, person string, own bool, id uuid.UUID) (bool, string) {
	t.Helper()
	list := r.svc.LiveCredentials
	if own {
		list = r.svc.OwnLiveCredentials
	}
	creds, err := list(context.Background(), person)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(creds, func(c LiveCredential) bool { return c.ID == id })
	if at < 0 {
		return false, ""
	}
	return true, textOf(creds[at].Person)
}

// TestAPersonsPodEnrolsUnderASessionNamedForItsUID: a person's pod login enrols its own pod as its
// person, under the session the broker names for the pod's UID, pod/<UID>, whatever the pod is
// called, and the enrolment asks the cluster again. A session the pod states for itself is
// refused, as every pod enrolling itself is: only the broker names it.
func TestAPersonsPodEnrolsUnderASessionNamedForItsUID(t *testing.T) {
	r := newPodPersonRig(t)
	token := r.pod(t, "agent-0", "pod-uid-one", "ada")
	cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")
	if _, err := r.enroll(cred, token, "pod-uid-one", str("a-name-of-its-own")); !errors.Is(err, ErrPodSelfEnrollNoSession) {
		t.Fatalf("Create(ada's pod stating a session) = %v, want ErrPodSelfEnrollNoSession", err)
	}
	reviews, _ := r.cluster.Calls()
	enr, err := r.enroll(cred, token, "pod-uid-one", nil)
	if err != nil {
		t.Fatalf("Create(ada's pod) = %v, want it enrolled as ada", err)
	}
	if textOf(enr.Operator) != adaPerson || textOf(enr.Subject) != podPersonAccount {
		t.Fatalf("Create(ada's pod) = operator %s, subject %s; want %s and %s", textOf(enr.Operator), textOf(enr.Subject), adaPerson, podPersonAccount)
	}
	if got := r.sessionOf(t, enr.ID); got != "pod/pod-uid-one" {
		t.Fatalf("ada's pod enrolled under session %q, want pod/pod-uid-one, named for its UID", got)
	}
	if after, _ := r.cluster.Calls(); after != reviews+1 {
		t.Fatalf("the enrolment made %d TokenReviews, want 1: the enrolment asks the cluster again", after-reviews)
	}
}

// TestAPersonsPodEnrolmentAsksTheCluster: a pod whose login was made is refused its enrolment when
// the cluster no longer accepts its token (its pod deleted), when its owner label now names
// another person or none, when its person's roster drops them, and while the cluster does not
// answer; each with the error that says which, and nothing is enrolled.
func TestAPersonsPodEnrolmentAsksTheCluster(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(r podPersonRig)
		want   error
	}{
		{"its pod deleted", func(r podPersonRig) { r.cluster.DeletePod("engineering", "agent-0") }, podperson.ErrPodGone},
		{"its owner label now naming grace", func(r podPersonRig) {
			r.cluster.Label("engineering", "agent-0", podperson.OwnerLabel, "grace")
		}, ErrOperatorMismatch},
		{"its owner label taken off", func(r podPersonRig) { r.cluster.Label("engineering", "agent-0", podperson.OwnerLabel, "") }, podperson.ErrPodUnowned},
		{"a cluster that does not answer", func(r podPersonRig) { r.cluster.Down(errors.New("connection refused")) }, podperson.ErrClusterUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPodPersonRig(t)
			token := r.pod(t, "agent-0", "pod-uid-one", "ada")
			cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")
			row.change(r)
			if enr, err := r.enroll(cred, token, "pod-uid-one", nil); !errors.Is(err, row.want) || enr.ID != uuid.Nil {
				t.Fatalf("Create(ada's pod) with %s = %+v, %v; want %v and nothing enrolled", row.name, enr, err, row.want)
			}
		})
	}
}

// TestAReplacementPersonsPodIsANewSession: a replacement pod of the same name, with a new UID,
// enrols under a session of its own UID and takes none of the grants the pod before it held. The
// control: the first pod, under its own UID, enrolling again names the same session and takes
// them back.
func TestAReplacementPersonsPodIsANewSession(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	first := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	grant := insertLiveGrant(t, r.svc, first.enr.ID)
	if _, err := r.svc.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 hour' where id=$1`, first.enr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.EndLapsed(ctx); err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
	holder := func() uuid.UUID {
		t.Helper()
		var on uuid.UUID
		if err := r.svc.Store.Pool.QueryRow(ctx, `select enrollment_id from grants where id=$1`, grant).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	r.cluster.DeletePod("engineering", "agent-0")
	replacement := r.start(t, adaPerson, "agent-0", "pod-uid-two")
	if got := r.sessionOf(t, replacement.enr.ID); got != "pod/pod-uid-two" {
		t.Fatalf("the replacement pod enrolled under session %q, want pod/pod-uid-two", got)
	}
	if on := holder(); on != first.enr.ID {
		t.Fatalf("grant %s hangs off %s after the replacement pod enrolled, want the first pod's enrollment %s: a pod of a new UID is a new session", grant, on, first.enr.ID)
	}

	again := r.start(t, adaPerson, "agent-0-again", "pod-uid-one")
	if got := r.sessionOf(t, again.enr.ID); got != "pod/pod-uid-one" {
		t.Fatalf("the first pod's UID enrolled again under session %q, want pod/pod-uid-one", got)
	}
	if on := holder(); on != again.enr.ID {
		t.Fatalf("grant %s hangs off %s after the first pod's UID enrolled again, want its new enrollment %s", grant, on, again.enr.ID)
	}
}

// TestARelabelledPersonsPodTakesNothingOfItsEarlierPerson: ada's pod holds a live grant and a
// pending request; its enrollment lapses and ends; the pod is relabelled for grace and, under the
// same UID and so the same session name, logs in and enrols again as grace. Grace's enrollment
// takes neither: a person's pod's grants follow its account, its UID and its person
// (exchange.BoundToPod). The control is TestAReplacementPersonsPodIsANewSession's last step: the
// same UID enrolled again as ada takes them back.
func TestARelabelledPersonsPodTakesNothingOfItsEarlierPerson(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	ada := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	grant := insertLiveGrant(t, r.svc, ada.enr.ID)
	request := insertPendingRequest(t, r.svc, ada.enr.ID)
	if _, err := r.svc.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 hour' where id=$1`, ada.enr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.EndLapsed(ctx); err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
	r.cluster.DeletePod("engineering", "agent-0")
	grace := r.start(t, gracePerson, "agent-0", "pod-uid-one")
	if got := r.sessionOf(t, grace.enr.ID); got != "pod/pod-uid-one" {
		t.Fatalf("the relabelled pod enrolled under session %q, want pod/pod-uid-one", got)
	}
	var grantOn, requestOn uuid.UUID
	if err := r.svc.Store.Pool.QueryRow(ctx, `select enrollment_id from grants where id=$1`, grant).Scan(&grantOn); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Pool.QueryRow(ctx, `select enrollment_id from requests where id=$1`, request).Scan(&requestOn); err != nil {
		t.Fatal(err)
	}
	if grantOn != ada.enr.ID || requestOn != ada.enr.ID {
		t.Fatalf("after the pod enrolled as grace, ada's grant hangs off %s and her request off %s; want both on ada's enrollment %s", grantOn, requestOn, ada.enr.ID)
	}
}

// TestNoCallerStatesAPersonsPodsSessionName: the session names that open pod/ are the broker's
// names for its person's pods (podperson.SessionName), given only to the pod whose own token
// names that UID. Ada's box states pod/pod-uid-one for itself and is refused ErrSessionReserved,
// binding nothing; the pod of that UID then enrols under it. The control: the same box states
// another name and enrols.
func TestNoCallerStatesAPersonsPodsSessionName(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	box := mintCredential(t, r.svc, str(adaPerson), nil, "devbox")
	if _, err := r.svc.Create(ctx, box, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box-1", SessionID: str("pod/pod-uid-one")}); !errors.Is(err, ErrSessionReserved) {
		t.Fatalf("Create(ada's box, stating pod/pod-uid-one) = %v, want ErrSessionReserved", err)
	}
	pod := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	if got := r.sessionOf(t, pod.enr.ID); got != "pod/pod-uid-one" {
		t.Fatalf("the pod enrolled under session %q, want pod/pod-uid-one", got)
	}
	if _, err := r.svc.Create(ctx, box, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box-1", SessionID: str("ada-devbox")}); err != nil {
		t.Fatalf("Create(ada's box, stating ada-devbox) = %v, want it enrolled", err)
	}
}

// TestAnEnrolmentStatingAnUnusableSessionNameIsRefused: an enrolment refuses, ErrSessionInvalid,
// a session name the token exchange refuses (exchange.ValidSession): one holding U+202E, a format
// character that writes nothing visible, one holding whitespace and one holding a wildcard. The
// control: the same box states a usable name and enrols.
func TestAnEnrolmentStatingAnUnusableSessionNameIsRefused(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	box := mintCredential(t, r.svc, str(adaPerson), nil, "devbox")
	for _, name := range []string{"session\u202eb", "ada devbox", "ada-*"} {
		if _, err := r.svc.Create(ctx, box, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box-1", SessionID: str(name)}); !errors.Is(err, ErrSessionInvalid) {
			t.Errorf("Create(ada's box, stating %q) = %v, want ErrSessionInvalid", name, err)
		}
	}
	if _, err := r.svc.Create(ctx, box, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box-1", SessionID: str("ada-devbox")}); err != nil {
		t.Fatalf("Create(ada's box, stating ada-devbox) = %v, want it enrolled", err)
	}
}

// TestPeoplesPodsOfOneAccountAreSessionsOfTheirUIDs: every person's pod of the namespace runs as
// one account, and anyone who may run a pod there may give it any name. ada's pod shared-0 enrols,
// and grace's pod shared-0 enrols beside it under a session of its own UID, as grace's: no name
// one of them used holds the other out.
func TestPeoplesPodsOfOneAccountAreSessionsOfTheirUIDs(t *testing.T) {
	r := newPodPersonRig(t)
	ada := r.start(t, adaPerson, "shared-0", "pod-uid-ada")
	r.cluster.DeletePod("engineering", "shared-0")
	grace := r.start(t, gracePerson, "shared-0", "pod-uid-grace")
	for _, pod := range []struct {
		running
		person, session string
	}{{ada, adaPerson, "pod/pod-uid-ada"}, {grace, gracePerson, "pod/pod-uid-grace"}} {
		if got := r.sessionOf(t, pod.enr.ID); got != pod.session || textOf(pod.enr.Operator) != pod.person {
			t.Fatalf("%s's pod shared-0 enrolled as %s under session %q, want %s under %s", pod.person, textOf(pod.enr.Operator), got, pod.person, pod.session)
		}
	}
}

// TestAPersonsPodSeesNoneOfAnotherPersonsPodsCarriedRows: every person's pod of the namespace
// runs as one account, and Carried answers a login of an account about the rows its account's
// pods carry for a session (exchange.LaunchedBy). A person's pod's rows carry under its account
// bound to its pod's UID (exchange.BoundToPod), so ada's pod, asking about grace's pod's session
// by its name, is answered none of grace's pod's rows, though grace's pod holds a live grant there.
func TestAPersonsPodSeesNoneOfAnotherPersonsPodsCarriedRows(t *testing.T) {
	r := newPodPersonRig(t)
	ada := r.start(t, adaPerson, "ada-0", "pod-uid-ada")
	grace := r.start(t, gracePerson, "grace-0", "pod-uid-grace")
	insertLiveGrant(t, r.svc, grace.enr.ID)
	carried, err := r.svc.Carried(context.Background(), ada.cred, []string{"pod/pod-uid-grace"})
	if err != nil {
		t.Fatalf("Carried(ada's pod's login, grace's pod's session) = %v", err)
	}
	if len(carried) != 0 {
		t.Fatalf("Carried(ada's pod's login, grace's pod's session) = %+v, want none of grace's pod's rows", carried)
	}
}

// TestPeoplesPodsOfOneAccountHoldLoginsOfTheirOwn: two people's pods of the one account log in at
// once, each with a login of its own: each is listed to its own person alone, and revoking ada's
// ends ada's pod's enrollment and leaves grace's pod's running.
func TestPeoplesPodsOfOneAccountHoldLoginsOfTheirOwn(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	ada := r.start(t, adaPerson, "ada-0", "pod-uid-ada")
	grace := r.start(t, gracePerson, "grace-0", "pod-uid-grace")
	if ada.cred.ID == grace.cred.ID {
		t.Fatalf("ada's and grace's pods share the login %s, want a login of each pod's own", ada.cred.ID)
	}
	for _, pod := range []struct {
		running
		person, other string
	}{{ada, adaPerson, gracePerson}, {grace, gracePerson, adaPerson}} {
		if listed, person := r.listed(t, pod.person, true, pod.cred.ID); !listed || person != pod.person {
			t.Errorf("%s's list holds their pod's login %s: %v, as %q; want it, as %s's", pod.person, pod.cred.ID, listed, person, pod.person)
		}
		if listed, _ := r.listed(t, pod.other, false, pod.cred.ID); listed {
			t.Errorf("%s's list holds %s's pod's login %s, want it on %s's alone", pod.other, pod.person, pod.cred.ID, pod.person)
		}
	}
	if err := r.svc.RevokeCredential(ctx, ada.cred.ID.String(), adaPerson, "human:"+adaPerson); err != nil {
		t.Fatalf("RevokeCredential(ada's pod's login, by ada) = %v", err)
	}
	if r.live(t, ada.enr.ID) || !r.live(t, grace.enr.ID) {
		t.Fatalf("after ada revoked her pod's login: ada's enrollment live %v, grace's %v; want ada's ended and grace's running", r.live(t, ada.enr.ID), r.live(t, grace.enr.ID))
	}
}

// TestAPersonsPodLoginIsItsPersonsAlone: a person's pod login is its owner's own machine login,
// listed to them and to nobody else, with them as its person, and revoked by them alone. Once its
// namespace is no role namespace, it is no person's: it is listed as a service's login is.
func TestAPersonsPodLoginIsItsPersonsAlone(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")
	if listed, person := r.listed(t, adaPerson, true, cred.ID); !listed || person != adaPerson {
		t.Fatalf("ada's own list holds her pod's login %s: %v, as %q; want it, as hers", cred.ID, listed, person)
	}
	for _, own := range []bool{true, false} {
		if listed, _ := r.listed(t, gracePerson, own, cred.ID); listed {
			t.Fatalf("grace's list (own %v) holds ada's pod login %s", own, cred.ID)
		}
	}
	if err := r.svc.RevokeCredential(ctx, cred.ID.String(), gracePerson, "human:"+gracePerson); !errors.Is(err, ErrNotApprover) {
		t.Fatalf("RevokeCredential(ada's pod login, by grace) = %v, want ErrNotApprover", err)
	}
	if err := r.svc.RevokeCredential(ctx, cred.ID.String(), adaPerson, "human:"+adaPerson); err != nil {
		t.Fatalf("RevokeCredential(ada's pod login, by ada) = %v, want it revoked", err)
	}

	other := r.login(t, adaPerson, "agent-1", "pod-uid-two")
	r.svc.Persons.Rosters = nil
	if listed, person := r.listed(t, gracePerson, false, other.ID); !listed || person != "<none>" {
		t.Fatalf("grace's list with engineering no role namespace holds login %s: %v, as %q; want it with no person, as any service's login is", other.ID, listed, person)
	}
}

// TestAPersonsPodLoginOfAPersonTheRosterRefusesStaysTheirs: while engineering's roster does not
// list ada, or has no fresh read, her pod's login lets nothing in, authenticating no call and
// enrolling no pod, and it is still hers alone: listed to her with her as its person, absent from
// grace's lists, and revoked by nobody else. A fresh read that drops ada is final: the login is not
// live and the enrolment ErrOperatorMismatch. A read that is not fresh is unavailable: both answer
// podperson.ErrRosterUnavailable, which the routes answer 503 and the pod sends again. The
// control: once the roster lists ada again, the same login authenticates.
func TestAPersonsPodLoginOfAPersonTheRosterRefusesStaysTheirs(t *testing.T) {
	for _, row := range []struct {
		name     string
		refuse   func(r podPersonRig)
		authErr  error
		enrolErr error
	}{
		{"the roster dropping ada", func(r podPersonRig) { r.groups.Drop(engineeringRoster, adaPerson) }, nil, ErrOperatorMismatch},
		{"the roster's read going stale", func(r podPersonRig) { r.groups.MarkStale(engineeringRoster) }, podperson.ErrRosterUnavailable, podperson.ErrRosterUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPodPersonRig(t)
			ctx := context.Background()
			token := r.pod(t, "agent-0", "pod-uid-one", "ada")
			cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")
			row.refuse(r)
			if _, live, err := r.svc.AuthenticateLauncher(ctx, cred.ID.String()); live || !errors.Is(err, row.authErr) || (row.authErr == nil && err != nil) {
				t.Fatalf("AuthenticateLauncher(ada's pod login, %s) = %v, %v; want it not live and %v", row.name, live, err, row.authErr)
			}
			if _, err := r.enroll(cred, token, "pod-uid-one", nil); !errors.Is(err, row.enrolErr) {
				t.Fatalf("Create(ada's pod, %s) = %v, want %v", row.name, err, row.enrolErr)
			}
			if listed, person := r.listed(t, adaPerson, true, cred.ID); !listed || person != adaPerson {
				t.Fatalf("ada's own list, ada refused, holds her pod's login %s: %v, as %q; want it, as hers", cred.ID, listed, person)
			}
			for _, own := range []bool{true, false} {
				if listed, _ := r.listed(t, gracePerson, own, cred.ID); listed {
					t.Fatalf("grace's list (own %v), ada refused, holds ada's pod login %s", own, cred.ID)
				}
			}
			if err := r.svc.RevokeCredential(ctx, cred.ID.String(), gracePerson, "human:"+gracePerson); !errors.Is(err, ErrNotApprover) {
				t.Fatalf("RevokeCredential(ada's pod login, by grace, ada refused) = %v, want ErrNotApprover", err)
			}
			r.groups.Set(engineeringRoster, adaPerson, gracePerson)
			if _, live, err := r.svc.AuthenticateLauncher(ctx, cred.ID.String()); err != nil || !live {
				t.Fatalf("AuthenticateLauncher(ada's pod login, ada listed again) = %v, %v; want it live", live, err)
			}
		})
	}
}

// TestAPersonsPodRenewsOnlyWhileTheClusterAcceptsIt: an enrolled person's pod renews with its token
// while the cluster accepts that token for its pod; a renewal with no token is refused, as is one
// once its owner label names another person, and once its pod is deleted, with nothing extended.
func TestAPersonsPodRenewsOnlyWhileTheClusterAcceptsIt(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	pod := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), pod.token); err != nil {
		t.Fatalf("Renew(ada's pod, with its token) = %v, want it renewed", err)
	}
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), ""); !errors.Is(err, ErrPodTokenRequired) {
		t.Fatalf("Renew(ada's pod, with no token) = %v, want ErrPodTokenRequired", err)
	}
	r.cluster.Label("engineering", "agent-0", podperson.OwnerLabel, "grace")
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), pod.token); !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("Renew(ada's pod, labelled grace's now) = %v, want ErrOperatorMismatch", err)
	}
	r.cluster.Label("engineering", "agent-0", podperson.OwnerLabel, "ada")
	r.cluster.DeletePod("engineering", "agent-0")
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), pod.token); !errors.Is(err, podperson.ErrPodGone) {
		t.Fatalf("Renew(ada's deleted pod) = %v, want podperson.ErrPodGone", err)
	}
}

// TestAStaleRosterThenARecoveryKeepsTheSamePod: while engineering's roster group has had no good
// read for over two hours (MarkStale), ada's enrolled pod is refused at every signed call and at
// its renewal with podperson.ErrRosterUnavailable, answered 503, and its lease is not extended.
// Once a fresh read lists ada again, the same enrollment is live and renews with no new login. A
// fresh read that drops ada is final instead: the renewal is podperson.ErrNotEntitled and never
// podperson.ErrRosterUnavailable.
func TestAStaleRosterThenARecoveryKeepsTheSamePod(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	pod := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	lease := func() time.Time {
		t.Helper()
		var at time.Time
		if err := r.svc.Store.Pool.QueryRow(ctx, `select lease_expires_at from enrollments where id=$1`, pod.enr.ID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	r.groups.MarkStale(engineeringRoster)
	before := lease()
	if _, live, err := r.svc.Lookup(ctx, pod.enr.ID.String()); live || !errors.Is(err, podperson.ErrRosterUnavailable) {
		t.Fatalf("Lookup(ada's pod, the roster stale) = %v, %v; want podperson.ErrRosterUnavailable", live, err)
	}
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), pod.token); !errors.Is(err, podperson.ErrRosterUnavailable) {
		t.Fatalf("Renew(ada's pod, the roster stale) = %v, want podperson.ErrRosterUnavailable", err)
	}
	if after := lease(); !after.Equal(before) {
		t.Fatalf("the lease moved from %s to %s while the roster was stale; want it unchanged", before, after)
	}
	r.groups.Set(engineeringRoster, adaPerson, gracePerson)
	if _, live, err := r.svc.Lookup(ctx, pod.enr.ID.String()); !live || err != nil {
		t.Fatalf("Lookup(ada's pod, the roster fresh again) = %v, %v; want the same enrollment live", live, err)
	}
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), pod.token); err != nil {
		t.Fatalf("Renew(ada's pod, the roster fresh again) = %v, want it renewed with no new login", err)
	}
	r.groups.Drop(engineeringRoster, adaPerson)
	if _, err := r.svc.Renew(ctx, pod.enr.ID.String(), pod.token); !errors.Is(err, podperson.ErrNotEntitled) || errors.Is(err, podperson.ErrRosterUnavailable) {
		t.Fatalf("Renew(ada's pod, a fresh read that drops ada) = %v, want podperson.ErrNotEntitled and not ErrRosterUnavailable", err)
	}
}

// TestAPersonsPodsSignedCallsFollowTheRoster: every signed call of an enrolled person's pod reads
// its enrollment alone (Lookup), so Lookup asks the roster: the enrollment is live while a fresh
// read of engineering's roster lists its person. Once a fresh read drops them, Lookup answers a
// RosterRefusal that is proof.ErrNotLive, final, naming the group, the namespace and the person. A
// read that is not fresh is no answer about the person: the refusal is
// podperson.ErrRosterUnavailable, which the routes answer 503, so a renewer tries again rather
// than stopping, and access stays refused while the read is stale. Each refusal comes beside the
// enrolled thumbprint, so the proof's key is compared before it (proof.Verifier). Once the roster
// lists the person again in a fresh read, the same enrollment is live again.
func TestAPersonsPodsSignedCallsFollowTheRoster(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	pod := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	var enrolled string
	lookup := func() (bool, error) {
		t.Helper()
		enrollment, live, err := r.svc.Lookup(ctx, pod.enr.ID.String())
		if enrolled == "" {
			enrolled = enrollment.Thumbprint
		}
		if err != nil && enrollment.Thumbprint != enrolled {
			t.Fatalf("Lookup's refusal came with the thumbprint %q, want the enrolled %q", enrollment.Thumbprint, enrolled)
		}
		return live, err
	}
	if live, err := lookup(); err != nil || !live {
		t.Fatalf("Lookup(ada's pod, ada listed) = %v, %v; want live", live, err)
	}
	r.groups.Drop(engineeringRoster, adaPerson)
	var dropped *RosterRefusal
	if live, err := lookup(); !errors.As(err, &dropped) || !errors.Is(err, proof.ErrNotLive) || errors.Is(err, podperson.ErrRosterUnavailable) || live {
		t.Fatalf("Lookup(ada's pod, a fresh read that drops ada) = %v, %v; want not live, proof.ErrNotLive and not podperson.ErrRosterUnavailable", live, err)
	}
	if dropped.Person != adaPerson || dropped.Namespace != "engineering" || !strings.Contains(dropped.Reason, engineeringRoster) {
		t.Fatalf("the refusal = %+v, want ada, engineering and a reason naming %s", dropped, engineeringRoster)
	}
	r.groups.Set(engineeringRoster, adaPerson)
	r.groups.MarkStale(engineeringRoster)
	if live, err := lookup(); !errors.Is(err, podperson.ErrRosterUnavailable) || live || !strings.Contains(err.Error(), engineeringRoster) {
		t.Fatalf("Lookup(ada's pod, the roster's read stale) = %v, %v; want podperson.ErrRosterUnavailable naming %s and not live", live, err, engineeringRoster)
	}
	r.groups.Set(engineeringRoster, adaPerson)
	if live, err := lookup(); err != nil || !live {
		t.Fatalf("Lookup(ada's pod, ada listed again) = %v, %v; want live", live, err)
	}
}

// TestAnAccountASettingNamesIsNoPersonsPod: an account of a role namespace that a setting names is
// that setting's, at every decision: BROKER_SERVICE_LOGINS' service's, BROKER_SERVICES' service's,
// or BROKER_POD_OPERATORS' person's, never a person's pod's, so a login under the person login
// service of such an account is no pod owner's to list or revoke. Each row sets the setting as
// cmd/cipherd reads it: on the service and in podperson.Persons.Named, which newPersons builds from
// the same settings.
func TestAnAccountASettingNamesIsNoPersonsPod(t *testing.T) {
	for _, row := range []struct {
		name   string
		name_  func(s *Service)
		person string
	}{
		{"BROKER_SERVICE_LOGINS", func(s *Service) {
			s.ServiceLogins = map[string]ServiceLogin{podPersonAccount: {Service: "legion-daemon", Issuers: []string{podPersonIssuer}}}
		}, ""},
		{"BROKER_SERVICES", func(s *Service) { s.ServicesByAccount = map[string]string{podPersonAccount: "legion-daemon"} }, ""},
		{"BROKER_POD_OPERATORS", func(s *Service) { s.PodOperators = map[string]string{podPersonAccount: gracePerson} }, gracePerson},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPodPersonRig(t)
			cred := r.login(t, adaPerson, "agent-0", "pod-uid-one")
			row.name_(r.svc)
			r.svc.Persons.Named = map[string]string{podPersonAccount: row.name + " names it"}
			if r.svc.Persons.Rostered(podPersonIssuer, podPersonAccount) {
				t.Fatalf("Rostered(%s) with %s naming it = true, want false", podPersonAccount, row.name)
			}
			if got := r.svc.PersonOf(podPersonIssuer, podperson.LoginService, podPersonAccount, adaPerson); got != row.person {
				t.Fatalf("PersonOf(the person login of %s, recording ada) with %s naming it = %q, want %q", podPersonAccount, row.name, got, row.person)
			}
			if listed, person := r.listed(t, adaPerson, true, cred.ID); listed && person == adaPerson {
				t.Fatalf("ada's own list holds the login %s as hers, with %s naming its account", cred.ID, row.name)
			}
		})
	}
}
