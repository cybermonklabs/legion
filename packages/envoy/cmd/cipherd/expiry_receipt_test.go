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
		_, _ = w.Write([]byte(`{"event_id":"event-of-the-listener"}`))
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
		revokedNamed     = "revoked-target-session"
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
	revokedRequest := ask("revoked-receipt-pod", revoked, "legion-acme-acme-9-reviewer", revokedNamed)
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
	testwait.UntilPolling(t, 100*time.Millisecond, "the fallback worker's receipt after its request expires", func() ([]listenerwire.SendRequest, bool) {
		sends := receipts.received()
		return sends, slices.ContainsFunc(sends, func(send listenerwire.SendRequest) bool { return send.TargetSession == fallback })
	})
	awaitExpired(fallbackRequest)
	// Each wake stays queued until the listener's answer is read, so a queue with none left means
	// every send has been answered, and no send can still arrive after the snapshot below.
	testwait.UntilPolling(t, 100*time.Millisecond, "the broker to owe no wake", func() (int, bool) {
		var owed int
		if err := db.QueryRow(ctx, `select count(*) from session_wakes`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed, owed == 0
	})
	seen := receipts.received()

	wants := map[string]string{
		controller:       controllersOwn,
		otherController:  controllerNamesWorker,
		planner:          workerNamesController,
		sessionlessNamed: sessionless,
		fallback:         fallbackRequest,
	}
	var targets []string
	for _, send := range seen {
		targets = append(targets, send.TargetSession)
	}
	if len(seen) != len(wants) {
		t.Fatalf("broker sent automatic expiry receipts to %v, want one to each session a requesting enrollment records: %s (its own), %s (not %s, which its request named), %s (not %s, which its request named) and %s; one to %s, which the request of the enrollment that records no session named; and none for the revoked enrollment's %s or the %s its request named",
			targets, controller, otherController, namedWorker, planner, controller, fallback, sessionlessNamed, revoked, revokedNamed)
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
