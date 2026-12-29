package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
