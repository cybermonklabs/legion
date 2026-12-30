package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type receiptListener struct {
	env   []string
	mu    sync.Mutex
	sends []listenerwire.SendRequest
}

func newReceiptListener(t *testing.T) *receiptListener {
	t.Helper()
	const bearer = "wake-listener-test-account"
	r := &receiptListener{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+bearer {
			t.Errorf("unauthenticated wake listener call: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" {
			t.Errorf("unexpected wake listener call: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var send listenerwire.SendRequest
		if err := json.NewDecoder(req.Body).Decode(&send); err != nil {
			t.Errorf("decode wake: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		r.sends = append(r.sends, send)
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(listenerwire.SendResponse{EventID: "wake-" + send.IdempotencyKey}); err != nil {
			t.Errorf("write wake response: %v", err)
		}
	}))
	t.Cleanup(listener.Close)
	file := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(file, []byte(bearer), 0o600); err != nil {
		t.Fatal(err)
	}
	r.env = []string{"BROKER_ENVOY_URL=" + listener.URL, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE=" + file}
	return r
}

func (r *receiptListener) received() []listenerwire.SendRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sends)
}

func askAsPod(t *testing.T, pods podclient.Pods, launcher podclient.Launcher, base, runtimeID, enrolledSession, claim, target string) (podclient.Pod, string) {
	t.Helper()
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := proof.SignLauncher(launcher.Key, launcher.CredentialID, http.MethodPost, base+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	enrollment := map[string]any{
		"kind": "pod", "runtime_id": runtimeID, "thumbprint": thumbprint,
		"pod_token": pods.Token(approvalPodAccount, runtimeID), "claim": claim,
	}
	if enrolledSession != "" {
		enrollment["session_id"] = enrolledSession
	}
	status, answer := accountCall(t, base, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": signed}, enrollment)
	var enrolled struct {
		ID string `json:"enrollment_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &enrolled) != nil || enrolled.ID == "" {
		t.Fatalf("enroll %s: %d %s", runtimeID, status, answer)
	}
	pod := podclient.Pod{RuntimeID: runtimeID, EnrollmentID: enrolled.ID, Key: key}
	body := pods.Body(pod, podclient.Request{Names: []string{signInOffHumanSecret}})
	if target != "" {
		body["session_id"] = target
	}
	status, answer = pods.Signed(pod, http.MethodPost, "/v1/requests", body)
	var reply podclient.RequestReply
	if status != http.StatusOK || json.Unmarshal(answer, &reply) != nil || reply.State != "pending" || reply.RequestID == "" {
		t.Fatalf("the broker did not create a pending request for %s: %d %s", runtimeID, status, answer)
	}
	return pod, reply.RequestID
}

func TestBrokerSweepSendsEachExpiryReceiptToTheSessionThatMadeTheRequest(t *testing.T) {
	t.Parallel()
	const (
		controller       = "live-pod-controller"
		otherController  = "another-controller-session"
		planner          = "planner-session"
		namedWorker      = "ops-worker-session"
		sessionlessNamed = "tester-session"
		fallback         = "fallback-reviewer"
		revoked          = "revoked-reviewer"
	)
	receipts := newReceiptListener(t)
	f := newApprovalFixture(t)
	f.secrets = signInOffSecrets(t)
	public := newFront(t)
	databaseURL := storetest.URL(t)
	broker := f.start(t, databaseURL, public.URL, append(append(f.signInEnv(), receipts.env...), "BROKER_SWEEP_SECONDS=1")...)
	public.route(t, broker)
	pods := f.pods(t, public.URL)
	launcher := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	db := connectToBroker(t, databaseURL)
	ctx := testwait.Context(t)
	ask := func(runtimeID, enrolledSession, claim, target string) string {
		t.Helper()
		_, id := askAsPod(t, pods, launcher, public.URL, runtimeID, enrolledSession, claim, target)
		return id
	}
	expire := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if tag, err := db.Exec(ctx, `update requests set pending_expires_at=now()-interval '1 second' where id=$1 and state='pending'`, id); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("cannot expire pending request %s: %v (%d rows)", id, err, tag.RowsAffected())
			}
		}
	}
	awaitExpired := func(id string) {
		t.Helper()
		testwait.UntilPolling(t, 100*time.Millisecond, "the broker to commit expiry for "+id, func() (string, bool) {
			var state string
			if err := db.QueryRow(ctx, `select state from requests where id=$1`, id).Scan(&state); err != nil {
				t.Fatal(err)
			}
			return state, state == "expired"
		})
	}

	controllersOwn := ask("headless-controller-pod", controller, "legion-demo-controller", "")
	controllerNamesWorker := ask("requesting-controller-pod", otherController, "legion-acme-controller", namedWorker)
	workerNamesController := ask("controller-naming-pod", planner, "legion-demo-demo-7-planner", controller)
	sessionless := ask("sessionless-pod", "", "legion-acme-acme-5-tester", sessionlessNamed)
	revokedRequest := ask("revoked-receipt-pod", revoked, "legion-acme-acme-9-reviewer", "")
	fallbackRequest := ask("fallback-receipt-pod", fallback, "legion-acme-acme-8-reviewer", "")
	if tag, err := db.Exec(ctx, `update enrollments set revoked_at=now() where id=(select enrollment_id from requests where id=$1)`, revokedRequest); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("cannot revoke the enrollment of request %s: %v (%d rows)", revokedRequest, err, tag.RowsAffected())
	}
	first := []string{controllersOwn, controllerNamesWorker, workerNamesController, sessionless, revokedRequest}
	expire(first...)
	for _, id := range first {
		awaitExpired(id)
	}
	expire(fallbackRequest)
	seen := testwait.UntilPolling(t, 100*time.Millisecond, "the fallback worker's receipt after its request expires", func() ([]listenerwire.SendRequest, bool) {
		sends := receipts.received()
		return sends, slices.ContainsFunc(sends, func(send listenerwire.SendRequest) bool { return send.TargetSession == fallback })
	})
	awaitExpired(fallbackRequest)

	wants := map[string]string{
		controller:      controllersOwn,
		otherController: controllerNamesWorker,
		planner:         workerNamesController,
		fallback:        fallbackRequest,
	}
	var targets []string
	for _, send := range seen {
		targets = append(targets, send.TargetSession)
	}
	if len(seen) != len(wants) {
		t.Fatalf("broker sent automatic expiry receipts to %v, want one to each session a requesting enrollment records: %s (its own), %s (not %s, which its request named), %s (not %s, which its request named) and %s; none for the request of the enrollment that records no session, which named %s, and none for the revoked enrollment's %s",
			targets, controller, otherController, namedWorker, planner, controller, fallback, sessionlessNamed, revoked)
	}
	for _, send := range seen {
		id, ok := wants[send.TargetSession]
		want := `{"type":"secret-request","request_id":"` + id + `","state":"expired"}`
		if !ok || send.Source != "envoy" || send.Message != "secret request expired" || send.Payload == nil || *send.Payload != want {
			t.Fatalf("receipt = %+v among %v, want one Envoy expiry notice for %s's request %s", send, targets, send.TargetSession, id)
		}
		delete(wants, send.TargetSession)
	}
}

func TestASignInOffBrokerDeniesAControllersOwnRequestAndTellsTheController(t *testing.T) {
	t.Parallel()
	const controller = "denied-pod-controller"
	receipts := newReceiptListener(t)
	f := newApprovalFixture(t)
	f.secrets = signInOffSecrets(t)
	public := newFront(t)
	databaseURL := storetest.URL(t)
	on := f.start(t, databaseURL, public.URL, append(f.signInEnv(), receipts.env...)...)
	public.route(t, on)
	pods := f.pods(t, public.URL)
	launcher := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod, requestID := askAsPod(t, pods, launcher, public.URL, "denied-controller-pod", controller, "legion-demo-controller", "")
	on.Terminate(t)
	if err := on.AwaitExit(t); err != nil {
		t.Fatalf("the sign-in-on broker exited with %v, want 0:\n%s", err, on.Log())
	}

	off := f.start(t, databaseURL, public.URL, append(append(signInOffEnv(), emptyProfilesAt(t, 1)), receipts.env...)...)
	public.route(t, off)
	reply := testwait.UntilPolling(t, 100*time.Millisecond, "the sign-in-off sweep to deny the controller's request", func() (podclient.RequestReply, bool) {
		reply := pods.State(pod, requestID)
		return reply, reply.State != "pending"
	})
	if reply.State != "denied" {
		t.Fatalf("the controller's request after the sign-in-off sweep = %+v, want denied", reply)
	}
	want := `{"type":"secret-request","request_id":"` + requestID + `","state":"denied"}`
	sends := testwait.UntilPolling(t, 100*time.Millisecond, "the controller's denial receipt", func() ([]listenerwire.SendRequest, bool) {
		sends := receipts.received()
		return sends, len(sends) > 0
	})
	if len(sends) != 1 || sends[0].TargetSession != controller || sends[0].Message != "secret request denied" || sends[0].Payload == nil || *sends[0].Payload != want {
		t.Fatalf("receipts = %+v, want one Envoy denial notice to the controller %s for its own request %s", sends, controller, requestID)
	}
}

func TestAnEnrollmentWithNoSessionReadsTheOutcomeOfItsOwnRequest(t *testing.T) {
	t.Parallel()
	receipts := newReceiptListener(t)
	f := newApprovalFixture(t)
	f.secrets = signInOffSecrets(t)
	public := newFront(t)
	databaseURL := storetest.URL(t)
	broker := f.start(t, databaseURL, public.URL, append(append(f.signInEnv(), receipts.env...), "BROKER_SWEEP_SECONDS=1")...)
	public.route(t, broker)
	pods := f.pods(t, public.URL)
	launcher := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	db := connectToBroker(t, databaseURL)
	ctx := testwait.Context(t)
	pod, requestID := askAsPod(t, pods, launcher, public.URL, "sessionless-reader-pod", "", "legion-acme-acme-5-tester", "named-controller-session")
	if tag, err := db.Exec(ctx, `update requests set pending_expires_at=now()-interval '1 second' where id=$1 and state='pending'`, requestID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("cannot expire pending request %s: %v (%d rows)", requestID, err, tag.RowsAffected())
	}
	reply := testwait.UntilPolling(t, 100*time.Millisecond, "the pod to read the outcome of its own request", func() (podclient.RequestReply, bool) {
		reply := pods.State(pod, requestID)
		return reply, reply.State != "pending"
	})
	if reply.State != "expired" {
		t.Fatalf("the pod reads its own request as %+v, want expired: an enrollment that records no session gets no receipt, so this read is how it learns the outcome", reply)
	}
	if sends := receipts.received(); len(sends) != 0 {
		t.Fatalf("the broker sent %+v, want no receipt for a request whose enrollment records no session", sends)
	}
}
