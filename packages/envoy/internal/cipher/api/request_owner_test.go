package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
)

const (
	plannerClaim     = "legion-acme-acme-12-planner"
	implementerClaim = "legion-acme-acme-12-implementer"
)

type launcherLogin struct {
	id  string
	key *ecdsa.PrivateKey
}

type enrolled struct {
	id  string
	key *ecdsa.PrivateKey
}

func (ts *testServer) enrolPod(t *testing.T, launcher launcherLogin, claim, session string) enrolled {
	t.Helper()
	return ts.enrolPodWith(t, launcher, podEnrolment{account: workerAccount, podUID: uuid.NewString(), claim: claim, session: session})
}

type podEnrolment struct {
	account, podUID, slot, claim, session string
}

func (ts *testServer) enrolPodWith(t *testing.T, launcher launcherLogin, p podEnrolment) enrolled {
	t.Helper()
	status, body, e := ts.postPodEnrolment(t, launcher, p)
	if status != http.StatusCreated {
		t.Fatalf("enrol pod %s slot %q of claim %q under session %s = %d %s, want 201", p.podUID, p.slot, p.claim, p.session, status, body)
	}
	return e
}

func (ts *testServer) postPodEnrolment(t *testing.T, launcher launcherLogin, p podEnrolment) (int, []byte, enrolled) {
	t.Helper()
	key := newSigningKey(t)
	status, body := ts.launcher(t, launcher.key, launcher.id, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": p.podUID, "slot": p.slot, "thumbprint": thumbprintOf(t, key),
		"pod_token": ts.podToken(t, p.account, p.podUID), "session_id": p.session, "claim": p.claim,
	})
	e := enrolled{key: key}
	if status == http.StatusCreated {
		e.id = decode[wireEnrolled](t, body).EnrollmentID
	}
	return status, body, e
}

func (ts *testServer) enrolSession(t *testing.T, launcher launcherLogin, session string) enrolled {
	t.Helper()
	key := newSigningKey(t)
	body := map[string]any{"kind": "session", "runtime_id": uuid.NewString(), "thumbprint": thumbprintOf(t, key)}
	if session != "" {
		body["session_id"] = session
	}
	status, answer := ts.launcher(t, launcher.key, launcher.id, http.MethodPost, "/v1/enrollments", body)
	if status != http.StatusCreated {
		t.Fatalf("enrol a session under launcher %s = %d %s, want 201", launcher.id, status, answer)
	}
	return enrolled{id: decode[wireEnrolled](t, answer).EnrollmentID, key: key}
}

func (ts *testServer) askAs(t *testing.T, e enrolled, names ...string) wireCreateRequestResponse {
	t.Helper()
	status, body := ts.session(t, e.key, e.id, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, e.key, ts.URL, "checking who a request belongs to", names...), "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests as %s = %d %s", e.id, status, body)
	}
	return decode[wireCreateRequestResponse](t, body)
}

func (ts *testServer) askPending(t *testing.T, e enrolled, names ...string) wireCreateRequestResponse {
	t.Helper()
	created := ts.askAs(t, e, names...)
	if created.State != "pending" || created.RecordID == nil {
		t.Fatalf("the request = %+v, want it pending on a record", created)
	}
	return created
}

func (ts *testServer) readAs(t *testing.T, e enrolled, request string) (int, []byte) {
	t.Helper()
	return ts.session(t, e.key, e.id, http.MethodGet, "/v1/requests/"+request, nil)
}

func (ts *testServer) cancelAs(t *testing.T, e enrolled, request string) (int, []byte) {
	t.Helper()
	return ts.session(t, e.key, e.id, http.MethodPost, "/v1/requests/"+request+"/cancel", nil)
}

func (ts *testServer) wantState(t *testing.T, e enrolled, request, state string) wireRequestStatus {
	t.Helper()
	status, body := ts.readAs(t, e, request)
	read := decode[wireRequestStatus](t, body)
	if status != http.StatusOK || read.State != state {
		t.Fatalf("GET /v1/requests/%s as %s = %d %s, want 200 %s", request, e.id, status, body, state)
	}
	return read
}

func (ts *testServer) wantNotYours(t *testing.T, e enrolled, request string) {
	t.Helper()
	for route, call := range map[string]func(*testing.T, enrolled, string) (int, []byte){
		"GET /v1/requests/{id}":         ts.readAs,
		"POST /v1/requests/{id}/cancel": ts.cancelAs,
	} {
		if status, body := call(t, e, request); status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_YOURS" {
			t.Fatalf("%s for request %s as %s = %d %s, want 403 NOT_YOURS", route, request, e.id, status, body)
		}
	}
}

func (ts *testServer) wantCancelled(t *testing.T, e enrolled, request string) {
	t.Helper()
	status, body := ts.cancelAs(t, e, request)
	if status != http.StatusOK || decode[struct {
		State string `json:"state"`
	}](t, body).State != "cancelled" {
		t.Fatalf("POST /v1/requests/%s/cancel as %s = %d %s, want 200 cancelled", request, e.id, status, body)
	}
}

func (ts *testServer) serviceLogin(t *testing.T) launcherLogin {
	t.Helper()
	id, key := ts.mintServiceLauncherCredential(t)
	return launcherLogin{id: id, key: key}
}

func TestALaterEnrollmentOfTheSameClaimReadsAndCancels(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	first := ts.enrolPod(t, daemon, plannerClaim, "planner-session-1")
	created := ts.askPending(t, first, "DEEL_API_KEY")

	next := ts.enrolPod(t, daemon, plannerClaim, "planner-session-2")
	ts.wantState(t, next, created.RequestID, "pending")
	ts.wantCancelled(t, next, created.RequestID)
	ts.wantState(t, first, created.RequestID, "cancelled")
}

func TestAnotherClaimOfTheSameServiceCannotCancel(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	planner := ts.enrolPod(t, daemon, plannerClaim, "planner-session-1")
	created := ts.askPending(t, planner, "DEEL_API_KEY")

	implementer := ts.enrolPod(t, daemon, implementerClaim, "implementer-session-1")
	ts.wantNotYours(t, implementer, created.RequestID)
	ts.wantState(t, planner, created.RequestID, "pending")
}

func TestAPersonReadsAndCancelsTheirRequestFromAnotherBox(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	boxOne, keyOne := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	boxTwo, keyTwo := ts.mintLauncherCredential(t, testApprover, "example-host-two")
	elsewhere, keyElsewhere := ts.mintLauncherCredential(t, "bob@example.com", "example-host-bob")
	asker := ts.enrolSession(t, launcherLogin{id: boxOne, key: keyOne}, "person-session-1")
	created := ts.askPending(t, asker, "DEEL_API_KEY")

	ts.wantNotYours(t, ts.enrolSession(t, launcherLogin{id: elsewhere, key: keyElsewhere}, "bob-session-1"), created.RequestID)
	other := ts.enrolSession(t, launcherLogin{id: boxTwo, key: keyTwo}, "person-session-2")
	ts.wantState(t, other, created.RequestID, "pending")
	ts.wantCancelled(t, other, created.RequestID)
	ts.wantState(t, asker, created.RequestID, "cancelled")
}

const (
	vmAccount = "example-fleet@example-project.iam.gserviceaccount.com"
	vmFleet   = "example-fleet"
)

func TestAnotherVMOfTheSameServiceCannotReadTheRequest(t *testing.T) {
	t.Parallel()
	var enrollments *enroll.Service
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Policy = fleetPolicy(t, map[string]string{vmAccount: vmFleet})
		enrollments = d.Enroll
	})
	machine := func(instance string) launcherLogin {
		t.Helper()
		key := newSigningKey(t)
		thumbprint := thumbprintOf(t, key)
		expires := time.Now().Add(time.Hour)
		id, err := enrollments.IssueTokenLogin(context.Background(), enroll.TokenLogin{
			Subject: google.MachineSubject(google.Identity{Account: vmAccount, Compute: google.ComputeEngine{
				Project: "example-project", Zone: "example-zone-a", Instance: instance, InstanceID: instance,
			}}, thumbprint),

			Service: vmFleet, Host: "example-project/example-zone-a/" + instance,
			TokenExpires: expires, Thumbprint: thumbprint, JWK: json.RawMessage(`{"kty":"EC"}`), Expires: expires,
		})
		if err != nil {
			t.Fatalf("IssueTokenLogin(%s): %v", instance, err)
		}
		return launcherLogin{id: id.String(), key: key}
	}
	first, second := machine("example-vm-1"), machine("example-vm-2")
	asker := ts.enrolSession(t, first, "")
	created := ts.askPending(t, asker, "DEEL_API_KEY")

	ts.wantNotYours(t, ts.enrolSession(t, second, ""), created.RequestID)
	ts.wantState(t, ts.enrolSession(t, first, ""), created.RequestID, "pending")
}

func TestTmuxEnrollmentFencesClaimLaunches(t *testing.T) {
	t.Parallel()
	const service = "legion-daemon"
	var enrollments *enroll.Service
	start := func(pin string, previous *testServer) *testServer {
		t.Helper()
		return newTestServerWith(t, func(d *api.Deps) {
			d.Enroll.Policy = fleetPolicy(t, map[string]string{vmAccount: service})
			d.Enroll.TmuxLauncherThumbprint = pin
			if previous != nil {
				d.Enroll.Store = previous.Store
			}
			enrollments = d.Enroll
		})
	}
	aKey, bKey := newSigningKey(t), newSigningKey(t)
	original := start(thumbprintOf(t, aKey), nil)
	ts := original
	machine := func(key *ecdsa.PrivateKey) launcherLogin {
		t.Helper()
		const instance = "daemon-a"
		jkt := thumbprintOf(t, key)
		expiry := time.Now().Add(time.Hour)
		id, err := enrollments.IssueTokenLogin(t.Context(), enroll.TokenLogin{
			Subject: google.MachineSubject(google.Identity{Account: vmAccount, Compute: google.ComputeEngine{
				Project: "example-project", Zone: "example-zone-a", Instance: instance, InstanceID: instance,
			}}, jkt),
			Service: service, Host: instance, TokenExpires: expiry, Thumbprint: jkt, Expires: expiry,
			JWK: json.RawMessage(`{"kty":"EC"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		return launcherLogin{id: id.String(), key: key}
	}
	a, b := machine(aKey), machine(bKey)
	human, humanKey := ts.mintLauncherCredential(t, testApprover, "general-purpose-devbox")
	body := func(gen int, key *ecdsa.PrivateKey) map[string]any {
		in := map[string]any{"kind": "tmux", "runtime_id": plannerClaim, "claim": plannerClaim, "generation": gen}
		if key != nil {
			in["thumbprint"] = thumbprintOf(t, key)
		}
		return in
	}
	create := func(l launcherLogin, in map[string]any, want int) string {
		t.Helper()
		status, raw := ts.launcher(t, l.key, l.id, http.MethodPost, "/v1/enrollments", in)
		if status != want {
			t.Fatalf("tmux enrollment = %d %s, want %d", status, raw, want)
		}
		if status == http.StatusCreated {
			return decode[wireEnrolled](t, raw).EnrollmentID
		}
		return ""
	}
	oldKey, nextKey, rotatedKey := newSigningKey(t), newSigningKey(t), newSigningKey(t)
	ts = start("", original)
	create(a, body(1, oldKey), http.StatusForbidden)
	ts.enrolSession(t, a, "")
	ts = original
	t.Run("fresh key on the same machine cannot enroll a first launch", func(t *testing.T) {
		first := body(1, newSigningKey(t))
		first["claim"], first["runtime_id"] = implementerClaim, implementerClaim
		if status, raw := ts.launcher(t, b.key, b.id, http.MethodPost, "/v1/enrollments", first); status != http.StatusForbidden {
			t.Fatalf("fresh key on the same machine enrolled a first launch: got %d %s, want 403", status, raw)
		}
	})
	create(a, body(1, nil), http.StatusBadRequest)
	create(a, body(1, a.key), http.StatusBadRequest)
	create(launcherLogin{id: human, key: humanKey}, body(1, oldKey), http.StatusForbidden)
	old := create(a, body(1, oldKey), http.StatusCreated)
	create(b, body(2, nextKey), http.StatusForbidden)
	update := map[string]any{"step": "delivery-1", "role": "planner", "active": true}
	refuseControl := func(l launcherLogin, id string) {
		t.Helper()
		path := "/v1/enrollments/" + id
		for _, op := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, path + "/github-role-step", nil},
			{http.MethodPut, path + "/github-role-step", update},
			{http.MethodDelete, path, nil},
		} {
			if status, raw := ts.launcher(t, l.key, l.id, op.method, op.path, op.body); status != http.StatusForbidden {
				t.Fatalf("unpinned %s = %d %s, want 403", op.method, status, raw)
			}
		}
	}
	refuseControl(b, old)
	if status, raw := ts.launcher(t, a.key, a.id, http.MethodPut, "/v1/enrollments/"+old+"/github-role-step", update); status != http.StatusNoContent {
		t.Fatalf("own role update = %d %s, want 204", status, raw)
	}
	read := func(key *ecdsa.PrivateKey, id string, want int) {
		t.Helper()
		if status, raw := ts.session(t, key, id, http.MethodGet, "/v1/enrollments/self", nil); status != want {
			t.Fatalf("tmux launch proof = %d %s, want %d", status, raw, want)
		}
	}
	read(a.key, old, http.StatusUnauthorized)
	read(oldKey, old, http.StatusOK)
	if status, raw := ts.session(t, oldKey, old, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, oldKey, ts.URL, "test the role boundary", "WORKER_TOKEN")}); status != http.StatusForbidden {
		t.Fatalf("tmux non-GitHub request = %d %s, want 403", status, raw)
	}
	next := create(a, body(2, nextKey), http.StatusCreated)
	create(a, body(1, oldKey), http.StatusConflict)
	create(a, body(3, oldKey), http.StatusConflict)
	read(oldKey, old, http.StatusUnauthorized)
	read(nextKey, next, http.StatusOK)
	ts = start(thumbprintOf(t, bKey), original)
	create(b, body(3, rotatedKey), http.StatusForbidden)
	refuseControl(a, next)
	read(nextKey, next, http.StatusOK)
	if _, err := original.Store.Pool.Exec(t.Context(), `update enrollments set lease_expires_at=now() - interval '1 second' where id=$1`, next); err != nil {
		t.Fatal(err)
	}
	read(nextKey, next, http.StatusUnauthorized)
	create(a, body(3, rotatedKey), http.StatusForbidden)
	create(b, body(2, rotatedKey), http.StatusConflict)
	rotated := create(b, body(3, rotatedKey), http.StatusCreated)
	read(nextKey, next, http.StatusUnauthorized)
	read(rotatedKey, rotated, http.StatusOK)
	if status, raw := ts.launcher(t, b.key, b.id, http.MethodDelete, "/v1/enrollments/"+rotated, nil); status != http.StatusNoContent {
		t.Fatalf("end claim = %d %s, want 204", status, raw)
	}
	read(rotatedKey, rotated, http.StatusUnauthorized)
}

func TestAnEqualRequestFromTheNextPodOfTheClaimJoinsThePendingOne(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	first := ts.enrolPod(t, daemon, plannerClaim, "planner-session-1")
	created := ts.askPending(t, first, "DEEL_API_KEY")
	if status, body := ts.launcher(t, daemon.key, daemon.id, http.MethodDelete, "/v1/enrollments/"+first.id, nil); status != http.StatusNoContent {
		t.Fatalf("the daemon revoking pod A = %d %s, want 204", status, body)
	}

	next := ts.enrolPod(t, daemon, plannerClaim, "planner-session-2")
	again := ts.askAs(t, next, "DEEL_API_KEY")
	if !again.Coalesced || again.RequestID != created.RequestID {
		t.Fatalf("pod B asking for DEEL_API_KEY again = %+v, want it joined to pod A's pending request %s", again, created.RequestID)
	}
	if pending := ts.column(t, `select id::text from requests where state='pending'`); len(pending) != 1 {
		t.Fatalf("pending requests %v, want one", pending)
	}
	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	cards := decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending
	if status != http.StatusOK || len(cards) != 1 || cards[0].RecordID != *created.RecordID {
		t.Fatalf("GET /v1/pending = %d %s, want the one card of record %s", status, body, *created.RecordID)
	}
	ts.wantCancelled(t, next, created.RequestID)
}

func TestTheNextPodOfAClaimReceivesTheValueAPersonApprovedForTheLastOne(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	first := ts.enrolPod(t, daemon, plannerClaim, "planner-session-1")
	created := ts.askPending(t, first, "DEEL_API_KEY")
	if status, body := ts.launcher(t, daemon.key, daemon.id, http.MethodDelete, "/v1/enrollments/"+first.id, nil); status != http.StatusNoContent {
		t.Fatalf("the daemon revoking pod A = %d %s, want 204", status, body)
	}
	ts.decide(t, testApprover, *created.RecordID, true)

	next := ts.enrolPod(t, daemon, plannerClaim, "planner-session-2")
	read := ts.wantState(t, next, created.RequestID, "granted")
	if read.GrantID == nil {
		t.Fatalf("pod B reads request %s granted with no grant", created.RequestID)
	}
	status, body := ts.session(t, next.key, next.id, http.MethodPost, "/v1/grants/"+*read.GrantID+"/values", nil)
	values := decode[struct {
		Values map[string]string `json:"values"`
	}](t, body).Values
	if status != http.StatusOK || values["DEEL_API_KEY"] != "deel-v1" {
		t.Fatalf("pod B releasing grant %s = %d, %d values; want 200 and DEEL_API_KEY's value", *read.GrantID, status, len(values))
	}
}

func TestARequestOfAnEnrollmentWithNoOwnerIsItsAlone(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	ownerless := func(name string) enrolled {
		id, key := ts.newSessionEnrollment(t, "session-"+name, testApprover)
		return enrolled{id: id, key: key}
	}
	box, key := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	owned := ts.enrolSession(t, launcherLogin{id: box, key: key}, "person-session-1")
	asker, sibling := ownerless("asker"), ownerless("sibling")

	created := ts.askPending(t, asker, "DEEL_API_KEY")
	ts.wantNotYours(t, sibling, created.RequestID)
	ts.wantNotYours(t, owned, created.RequestID)
	ts.wantState(t, asker, created.RequestID, "pending")

	ownersRequest := ts.askPending(t, owned, "SHARED_KEY")
	ts.wantNotYours(t, asker, ownersRequest.RequestID)
	ts.wantCancelled(t, asker, created.RequestID)
}

func TestTwoSlotsOfAPodThatStatesNoClaimCannotReadOrCancelEachOther(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	podUID := uuid.NewString()
	slot := func(name, session string) enrolled {
		return ts.enrolPodWith(t, daemon, podEnrolment{account: workerAccount, podUID: podUID, slot: name, session: session})
	}
	planner := slot("planner-g1", "planner-session-1")
	implementer := slot("implementer-g1", "implementer-session-1")
	created := ts.askPending(t, planner, "DEEL_API_KEY")

	ts.wantNotYours(t, implementer, created.RequestID)
	ts.wantState(t, planner, created.RequestID, "pending")
	theirs := ts.askPending(t, implementer, "SHARED_KEY")
	ts.wantNotYours(t, planner, theirs.RequestID)

	if status, body := ts.launcher(t, daemon.key, daemon.id, http.MethodDelete, "/v1/enrollments/"+planner.id, nil); status != http.StatusNoContent {
		t.Fatalf("the daemon revoking the planner's slot = %d %s, want 204", status, body)
	}
	again := slot("planner-g1", "planner-session-1")
	ts.wantState(t, again, created.RequestID, "pending")
	ts.wantNotYours(t, implementer, created.RequestID)
}

// If this test fails because it is brittle, delete it.
func TestAClaimTheBrokerRefusesIsInvalidClaim(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	daemon := ts.serviceLogin(t)
	box, boxKey := ts.mintLauncherCredential(t, testApprover, "example-host-one")
	podUID := uuid.NewString()
	for _, c := range []struct {
		name       string
		credential launcherLogin
		body       map[string]any
	}{
		{"a malformed claim on a pod", daemon, map[string]any{
			"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)),
			"pod_token": ts.podToken(t, workerAccount, podUID), "session_id": "planner-session-1", "claim": "Legion/planner",
		}},
		{"a claim on a session", launcherLogin{id: box, key: boxKey}, map[string]any{
			"kind": "session", "runtime_id": uuid.NewString(), "thumbprint": thumbprintOf(t, newSigningKey(t)), "claim": plannerClaim,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := ts.column(t, `select id::text from enrollments`)
			status, body := ts.launcher(t, c.credential.key, c.credential.id, http.MethodPost, "/v1/enrollments", c.body)
			if status != http.StatusBadRequest || decode[wireError](t, body).Code != "INVALID_CLAIM" {
				t.Fatalf("POST /v1/enrollments = %d %s, want 400 INVALID_CLAIM", status, body)
			}
			if after := ts.column(t, `select id::text from enrollments`); len(after) != len(before) {
				t.Fatalf("the refusal left enrollments %v, want %v: it enrols nothing", after, before)
			}
		})
	}
}
