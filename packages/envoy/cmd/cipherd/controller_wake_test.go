package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestBrokerSweepDoesNotSendControllerReceipts(t *testing.T) {
	t.Parallel()
	const (
		terminal = "1b508aba-c940-4d02-8a4f-6c30bac1c411"
		stopped  = "2a0fed39-576a-44f7-a2b8-dace3fa5089d"
		headless = "live-pod-controller"
		fallback = "fallback-reviewer"
		worker   = "ops-legion-acme-controller"
		bearer   = "wake-listener-test-account"
	)
	var sends []listenerwire.SendRequest
	var mu sync.Mutex
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			t.Errorf("unauthenticated wake listener call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			w.Header().Set("Content-Type", "application/json")
			switch id {
			case terminal:
				_ = json.NewEncoder(w).Encode(listenerwire.SessionInfo{SessionID: id, Roles: []string{"legion-acme-controller"}})
			case stopped:
				_ = json.NewEncoder(w).Encode(listenerwire.StoppedSessionInfo{SessionID: id, State: "stopped", Capabilities: []string{"no-secret-request-wake"}})
			case worker, fallback:
				_ = json.NewEncoder(w).Encode(listenerwire.SessionInfo{SessionID: id, Roles: []string{"legion-acme-acme-1-reviewer"}})
			case headless:
				w.WriteHeader(http.StatusNotFound)
			default:
				t.Errorf("wake listener lookup names unknown session %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			t.Errorf("unexpected wake listener call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var send listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
			t.Errorf("decode wake: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		sends = append(sends, send)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer listener.Close()
	file := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(file, []byte(bearer), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newApprovalFixture(t)
	f.secrets = signInOffSecrets(t)
	public := newFront(t)
	databaseURL := storetest.URL(t)
	broker := f.start(t, databaseURL, public.URL, append(f.signInEnv(),
		"BROKER_ENVOY_URL="+listener.URL, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE="+file, "BROKER_SWEEP_SECONDS=1")...)
	public.route(t, broker)
	pods := f.pods(t, public.URL)
	launcher := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	db := connectToBroker(t, databaseURL)
	ctx := testwait.Context(t)

	ask := func(runtimeID, enrolledSession, claim, target string) string {
		t.Helper()
		key := proofKey(t)
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		signed, err := proof.SignLauncher(launcher.Key, launcher.CredentialID, http.MethodPost, public.URL+"/v1/enrollments", time.Now())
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
		status, answer := accountCall(t, public.URL, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": signed}, enrollment)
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
			t.Fatalf("the broker did not create a pending request: %d %s", status, answer)
		}
		return reply.RequestID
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

	terminalRequest := ask("terminal-receipt-pod", "", "", terminal)
	stoppedRequest := ask("stopped-receipt-pod", "", "", stopped)
	headlessRequest := ask("headless-controller-pod", headless, "legion-demo-controller", "")
	explicitRequest := ask("requesting-controller-pod", "another-controller-session", "legion-acme-controller", worker)
	fallbackRequest := ask("fallback-receipt-pod", fallback, "legion-acme-acme-8-reviewer", "")
	first := []string{terminalRequest, stoppedRequest, headlessRequest, explicitRequest}
	expire(first...)
	for _, id := range first {
		awaitExpired(id)
	}
	// The same sweeper emits its receipts synchronously before its next sweep.
	// Expiring the fallback request now makes its receipt a barrier for the earlier receipts.
	expire(fallbackRequest)
	seen := testwait.UntilPolling(t, 100*time.Millisecond, "the fallback worker's receipt after its request expires", func() ([]listenerwire.SendRequest, bool) {
		mu.Lock()
		defer mu.Unlock()
		for _, send := range sends {
			if send.TargetSession == fallback {
				return append([]listenerwire.SendRequest(nil), sends...), true
			}
		}
		return nil, false
	})
	awaitExpired(fallbackRequest)
	if len(seen) != 2 {
		var targets []string
		for _, send := range seen {
			targets = append(targets, send.TargetSession)
		}
		t.Fatalf("broker sent automatic expiry receipts to %v, want only the explicit worker %s and fallback worker %s", targets, worker, fallback)
	}
	wants := map[string]string{worker: explicitRequest, fallback: fallbackRequest}
	for _, send := range seen {
		id, ok := wants[send.TargetSession]
		want := `{"type":"secret-request","request_id":"` + id + `","state":"expired"}`
		if !ok || send.Source != "envoy" || send.Message != "secret request expired" || send.Payload == nil || *send.Payload != want {
			t.Fatalf("receipt = %+v, want one Envoy expiry notice for %s's request %s", send, send.TargetSession, id)
		}
		delete(wants, send.TargetSession)
	}
}
