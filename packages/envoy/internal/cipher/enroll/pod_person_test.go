package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	podPersonIssuer   = "central"
	podPersonAccount  = "system:serviceaccount:engineering:agent-session"
	engineeringRoster = "engineering@example.com"
)

type podPersonRig struct {
	svc     *Service
	issuer  *oidctest.Issuer
	key     *oidctest.Key
	cluster *podpersontest.Cluster
	groups  *groupstest.Directory
}

var podPersonTestKey issuerTestKey

func newPodPersonRig(t *testing.T) podPersonRig {
	t.Helper()
	svc := newService(t)
	issuer := oidctest.New(t)
	key := podPersonTestKey.publish(t, issuer, "central-key")
	svc.Issuers = []oidc.NamedIssuer{{Name: podPersonIssuer, URL: issuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{Issuers: svc.Issuers, WaitArm: testwait.BoundArm(t)})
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

func (r podPersonRig) enroll(cred Credential, token, podUID string, session *string) (Enrollment, error) {
	return r.svc.Create(context.Background(), cred, Enrollment{
		Kind: "pod", RuntimeID: podUID, Thumbprint: "tp-" + podUID + "-" + cred.ID.String(), PodToken: token, SessionID: session,
	})
}

type running struct {
	token string
	cred  Credential
	enr   Enrollment
}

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

func ownerLocal(person string) string {
	local, _, _ := strings.Cut(person, "@")
	return local
}

func (r podPersonRig) sessionOf(t *testing.T, enrollment uuid.UUID) string {
	t.Helper()
	var session *string
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select session_id from enrollments where id=$1`, enrollment).Scan(&session); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollment, err)
	}
	return textOf(session)
}

func (r podPersonRig) live(t *testing.T, enrollment uuid.UUID) bool {
	t.Helper()
	var live bool
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select revoked_at is null and enrollment_lease_live(lease_expires_at) from enrollments where id=$1`, enrollment).Scan(&live); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollment, err)
	}
	return live
}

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

// If this test fails because it is brittle, delete it.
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

// An enrolment stating a session name the broker would send no receipt to is refused, and the
// refusal states the rule (exchange.ReceiptSession): a name the token exchange refuses, and a name
// Envoy's listener refuses as the target of a message that is not an agent's, one holding a '.',
// the takeover copies' name or a task subagent address. A name the listener sends to, a Legion
// daemon's included, still enrolls under that name.
func TestAnEnrolmentStatingAnUnusableSessionNameIsRefused(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	box := mintCredential(t, r.svc, str(adaPerson), nil, "devbox")
	for _, name := range []string{"session\u202eb", "ada devbox", "ada-*", "a.b", "ada.devbox", "ada-devbox.", "takeover", "subagent~YQ~worker"} {
		enr, err := r.svc.Create(ctx, box, Enrollment{Kind: "session", RuntimeID: "box-1", Thumbprint: "tp-box-1", SessionID: str(name)})
		if !errors.Is(err, ErrSessionInvalid) || !strings.Contains(err.Error(), "is not takeover") {
			t.Errorf("Create(ada's box, stating %q) = enrollment %s, %v; want ErrSessionInvalid stating the rule", name, enr.ID, err)
		}
	}
	for i, name := range []string{"ada-devbox", "legion-daemon:ada"} {
		runtime := fmt.Sprintf("box-%d", i+1)
		enr, err := r.svc.Create(ctx, box, Enrollment{Kind: "session", RuntimeID: runtime, Thumbprint: "tp-" + runtime, SessionID: str(name)})
		if err != nil {
			t.Fatalf("Create(ada's box, stating %s) = %v, want it enrolled", name, err)
		}
		if got := r.sessionOf(t, enr.ID); got != name {
			t.Fatalf("ada's box enrolled under session %q, want %s", got, name)
		}
	}
}

// The broker names a person's pod's session for its UID, and holds that name to the listener's
// rule as it holds a stated one: a UID that makes a name the listener refuses enrolls nothing.
func TestAPersonsPodWhoseUIDMakesANameNoReceiptReachesIsRefused(t *testing.T) {
	r := newPodPersonRig(t)
	token := r.pod(t, "agent-0", "pod.uid-one", "ada")
	cred := r.login(t, adaPerson, "agent-0", "pod.uid-one")
	if enr, err := r.enroll(cred, token, "pod.uid-one", nil); !errors.Is(err, ErrPodIdentity) || enr.ID != uuid.Nil {
		t.Fatalf("Create(ada's pod of UID pod.uid-one) = %+v, %v; want ErrPodIdentity and nothing enrolled", enr, err)
	}
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// TestAPersonsPodWhoseKeyWasLostEnrolsANewOneAndKeepsItsGrants: a person's pod whose sandbox
// restarted logs in again as the same person and enrols a new key at once. Its enrollment carries its
// session, so the grant moves to the new key's enrollment, as it would once the lost key's lease ended.
func TestAPersonsPodWhoseKeyWasLostEnrolsANewOneAndKeepsItsGrants(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	ada := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	grant := insertLiveGrant(t, r.svc, ada.enr.ID)
	again := r.login(t, adaPerson, "agent-0", "pod-uid-one")
	made, err := r.svc.Create(ctx, again, Enrollment{Kind: "pod", RuntimeID: "pod-uid-one", Thumbprint: "tp-made-after-the-restart", PodToken: ada.token})
	if err != nil || made.ID == ada.enr.ID {
		t.Fatalf("Create(a new key of ada's pod while the lost key's enrollment %s is live) = %+v, %v; want a new enrollment at once", ada.enr.ID, made, err)
	}
	if r.live(t, ada.enr.ID) {
		t.Errorf("the lost key's enrollment %s is still live, want it ended", ada.enr.ID)
	}
	if holder := grantHolder(t, r.svc, grant); holder != made.ID {
		t.Errorf("ada's grant hangs off %s, want the new key's enrollment %s", holder, made.ID)
	}
}

// TestAMovedPersonsPodFindsTheFirstPersonsSlotHeld: once a pod's owner label names a second
// person, a new key of the pod under the second person's login is refused while the first person's
// enrollment is live.
func TestAMovedPersonsPodFindsTheFirstPersonsSlotHeld(t *testing.T) {
	r := newPodPersonRig(t)
	ctx := context.Background()
	ada := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	grant := insertLiveGrant(t, r.svc, ada.enr.ID)
	r.cluster.Label("engineering", "agent-0", podperson.OwnerLabel, ownerLocal(gracePerson))
	grace := r.login(t, gracePerson, "agent-0", "pod-uid-one")
	if grace.ID != ada.cred.ID {
		t.Fatalf("the moved pod's login = credential %s, want the pod's one credential %s", grace.ID, ada.cred.ID)
	}
	made, err := r.svc.Create(ctx, grace, Enrollment{Kind: "pod", RuntimeID: "pod-uid-one", Thumbprint: "tp-grace-key", PodToken: ada.token})
	if !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("Create(a new key of the moved pod as grace) = %+v, %v; want ErrAlreadyEnrolled", made, err)
	}
	if !r.live(t, ada.enr.ID) {
		t.Errorf("ada's enrollment %s ended, want it live", ada.enr.ID)
	}
	if holder := grantHolder(t, r.svc, grant); holder != ada.enr.ID {
		t.Errorf("ada's grant hangs off %s, want %s", holder, ada.enr.ID)
	}
}
