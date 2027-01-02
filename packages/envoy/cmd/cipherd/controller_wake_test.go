package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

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
