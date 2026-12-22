package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The interest bucket (envoy_interests) is a copied bucket: a listener that finds it missing fails
// closed and creates nothing. A registration (POST /v1/interests/subscribe) writes its session's
// interest row, so while the bucket is gone it is answered the bus-unavailable 503
// (writeStoreError), and the bucket stays missing. The control is the registration of another
// session before the bucket is deleted: 200. A listener that swallowed the failed write answers
// the registration 200, and one that created the bucket again for it leaves the bucket there,
// which the bucket check refuses.
func TestAWriteThatNeedsTheInterestBucketAnswers503WhileItIsMissing(t *testing.T) {
	t.Parallel()
	listener, js := startListenerOnItsOwnAccount(t, "interest-bucket-missing")
	register := func(sessionID string) (int, string) {
		t.Helper()
		return callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe",
			consumerRegistrationIn(t, sessionID, "epoch-1", "/work/interest-bucket-missing", "notifications.team.interest-bucket-missing"))
	}
	if code, answer := register("ses_interest_bucket_control"); code != http.StatusOK {
		t.Fatalf("control: a registration with the interest bucket there answered %d %q, want 200", code, answer)
	}

	deleteBucketUnderListener(t, js, listener, bus.InterestBucket)
	if code, answer := register("ses_interest_bucket_missing"); code != http.StatusServiceUnavailable {
		t.Fatalf("a registration that needs the missing interest bucket answered %d %q, want 503", code, answer)
	}
	requireBucketMissing(t, js, bus.InterestBucket, "after the registration that needed it")
}

// The role bucket (envoy_roles) is a copied bucket too. A claim (POST /v1/roles/set) by a session
// the listener holds registered writes the role's claim record, so while the bucket is gone it is
// answered the bus-unavailable 503, and the bucket stays missing. The claimant registers first, so
// the claim reaches its write rather than the 404 of a session that is not registered. The control
// is the same session's claim of another role before the bucket is deleted: 200. A listener that
// swallowed the failed claim write answers the claim 200, and one that created the bucket again
// for it leaves the bucket there, which the bucket check refuses.
func TestAWriteThatNeedsTheRoleBucketAnswers503WhileItIsMissing(t *testing.T) {
	t.Parallel()
	listener, js := startListenerOnItsOwnAccount(t, "role-bucket-missing")
	const sessionID = "ses_role_bucket_missing"
	postListener(t, listener.port, "/v1/interests/subscribe",
		consumerRegistrationIn(t, sessionID, "epoch-1", "/work/role-bucket-missing", "notifications.team.role-bucket-missing"))
	claim := func(role string) (int, string) {
		t.Helper()
		return callListener(t, listener.port, http.MethodPost, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"`+role+`"}`)
	}
	if code, answer := claim("role-bucket-control"); code != http.StatusOK {
		t.Fatalf("control: a claim with the role bucket there answered %d %q, want 200", code, answer)
	}

	deleteBucketUnderListener(t, js, listener, bus.RoleClaimBucket)
	if code, answer := claim("role-bucket-missing"); code != http.StatusServiceUnavailable {
		t.Fatalf("a claim that needs the missing role bucket answered %d %q, want 503", code, answer)
	}
	requireBucketMissing(t, js, bus.RoleClaimBucket, "after the claim that needed it")
}

// startListenerOnItsOwnAccount starts the listener as machine machineID on the test's own account
// of the shared NATS server (testnats.URL), provisioned with every bucket it copies
// (startListenerProcess), and waits for it to answer healthy. It returns the listener and a
// JetStream context of the test's own on that account, which deletes and reads its buckets and
// waits for the server's answer to the test's give-up (testnats.MaxWait), not nats.go's 5 s. A
// test that fails logs the listener's output. The listener holds its bounds
// (heldBoundsListenerBinary): each row's control is a write the server answers, which a loaded
// runner's server can answer past a production bound, such as the known-session record's 1 s,
// and the 503 each row reads is the missing bucket's, which waits on no bound.
func startListenerOnItsOwnAccount(t *testing.T, machineID string) (*listenerProcess, natsgo.JetStreamContext) {
	t.Helper()
	binary := heldBoundsListenerBinary(t)
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	listener := startListenerProcess(t, binary, uri, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	return listener, js
}

// deleteBucketUnderListener deletes bucket under the running listener and waits until /healthz
// names it as 200 "degraded", so the listener holds it missing before the write that needs it.
// /healthz only establishes that state: the write is each row's proof.
func deleteBucketUnderListener(t *testing.T, js natsgo.JetStreamContext, listener *listenerProcess, bucket string) {
	t.Helper()
	if err := js.DeleteKeyValue(bucket); err != nil {
		t.Fatalf("delete the %s bucket: %v", bucket, err)
	}
	testwait.Until(t, "/healthz to name the deleted "+bucket+" bucket as 200 degraded", func() (string, bool) {
		code, status, missing := healthzMissing(t, listener.port)
		return fmt.Sprintf("%d %q %v", code, status, missing), code == http.StatusOK && status == "degraded" && slices.Contains(missing, bucket)
	})
}
