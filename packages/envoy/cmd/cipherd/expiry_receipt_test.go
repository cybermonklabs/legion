package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wake/waketest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// storedReceipts is what the hub's stream holds on the broker's wake lane, in the order it was stored.
func storedReceipts(t *testing.T, hub *waketest.Hub) (sessions []string, receipts []listenerwire.Envelope) {
	t.Helper()
	ctx := testwait.Context(t)
	for next := uint64(1); ; {
		stored, err := hub.Client.NextStoredMessage(ctx, native.BrokerWakePrefix+">", next)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return sessions, receipts
		}
		if err != nil {
			t.Fatalf("read the broker's wake lane: %v", err)
		}
		session, ok := native.ParseBrokerWakeSubject(stored.Subject)
		if !ok {
			t.Fatalf("the lane holds a message on %s, which names no session", stored.Subject)
		}
		receipt, err := listenerwire.DecodeEnvelope(stored.Data)
		if err != nil {
			t.Fatalf("decode the wake on %s: %v", stored.Subject, err)
		}
		sessions, receipts = append(sessions, session), append(receipts, receipt)
		next = stored.Sequence + 1
	}
}

func askAsPod(t *testing.T, pods podclient.Pods, launcher podclient.Launcher, base, runtimeID, enrolledSession, claim, target string) string {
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
	return reply.RequestID
}

func TestBrokerSweepSendsEachExpiryReceiptToTheSessionThatMadeTheRequest(t *testing.T) {
	t.Parallel()
	const (
		controller       = "live-pod-controller"
		otherController  = "another-controller-session"
		namedWorker      = "ops-worker-session"
		sessionlessNamed = "tester-session"
		revoked          = "revoked-reviewer"
		revokedNamed     = "revoked-target-session"
	)
	hub := waketest.StartHub(t)
	hub.StoreLane(t)
	f := newApprovalFixture(t)
	f.secrets = signInOffSecrets(t)
	public := newFront(t)
	databaseURL := storetest.URL(t)
	broker := f.start(t, databaseURL, public.URL, append(f.signInEnv(), "BROKER_SWEEP_SECONDS=1",
		"BROKER_ENVOY_WAKE_LANE=brokerwake", "BROKER_ENVOY_WAKE_TOKEN_FILE="+hub.TokenFile, "BROKER_ENVOY_WAKE_NATS_URLS="+hub.URL)...)
	public.route(t, broker)
	pods := f.pods(t, public.URL)
	launcher := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	db := connectToBroker(t, databaseURL)
	ctx := testwait.Context(t)
	ask := func(runtimeID, enrolledSession, claim, target string) string {
		t.Helper()
		return askAsPod(t, pods, launcher, public.URL, runtimeID, enrolledSession, claim, target)
	}

	controllersOwn := ask("headless-controller-pod", controller, "legion-demo-controller", "")
	controllerNamesWorker := ask("requesting-controller-pod", otherController, "legion-acme-controller", namedWorker)
	sessionless := ask("sessionless-pod", "", "legion-acme-acme-5-tester", sessionlessNamed)
	revokedRequest := ask("revoked-receipt-pod", revoked, "legion-acme-acme-9-reviewer", revokedNamed)
	if tag, err := db.Exec(ctx, `update enrollments set revoked_at=now() where id=(select enrollment_id from requests where id=$1)`, revokedRequest); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("cannot revoke the enrollment of request %s: %v (%d rows)", revokedRequest, err, tag.RowsAffected())
	}
	all := []string{controllersOwn, controllerNamesWorker, sessionless, revokedRequest}
	for _, id := range all {
		if tag, err := db.Exec(ctx, `update requests set pending_expires_at=now()-interval '1 second' where id=$1 and state='pending'`, id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("cannot expire pending request %s: %v (%d rows)", id, err, tag.RowsAffected())
		}
	}
	for _, id := range all {
		testwait.UntilPolling(t, 100*time.Millisecond, "the broker to commit expiry for "+id, func() (string, bool) {
			var state string
			if err := db.QueryRow(ctx, `select state from requests where id=$1`, id).Scan(&state); err != nil {
				t.Fatal(err)
			}
			return state, state == "expired"
		})
	}
	testwait.UntilPolling(t, 100*time.Millisecond, "the broker to owe no wake", func() (int, bool) {
		var owed int
		if err := db.QueryRow(ctx, `select count(*) from session_wakes`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed, owed == 0
	})
	wants := map[string]string{
		controller:       controllersOwn,
		otherController:  controllerNamesWorker,
		sessionlessNamed: sessionless,
	}
	targets, receipts := storedReceipts(t, hub)
	got := map[string]string{}
	for i, receipt := range receipts {
		id, ok := wants[targets[i]]
		want := `{"type":"secret-request","request_id":"` + id + `","state":"expired"}`
		if !ok || receipt.Source != "envoy" || receipt.PayloadSummary != "secret request expired" || receipt.Payload != want {
			t.Fatalf("the receipt for %s is %+v among %v, want only Envoy expiry notices, each for a session in %v with its request", targets[i], receipt, targets, wants)
		}
		got[targets[i]] = id
	}
	if !maps.Equal(got, wants) || len(targets) != len(wants) {
		t.Fatalf("broker sent automatic expiry receipts to %v, want one to each session a requesting enrollment records: %s (its own) and %s (not %s, which its request named); one to %s, which the request of the enrollment that records no session named; and none for the revoked enrollment's %s or the %s its request named",
			targets, controller, otherController, namedWorker, sessionlessNamed, revoked, revokedNamed)
	}
}
