package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/queue/queuetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestLostPubSubPublishReplyLeavesTwoReadableCopies(t *testing.T) {
	t.Parallel()
	var publishes, acknowledgements atomic.Int32
	fixture := queuetest.NewPubSubLosingFirstPublishReply(t, func(_ context.Context, operation, _ string) error {
		switch operation {
		case "Publish":
			publishes.Add(1)
		case "Acknowledge":
			acknowledgements.Add(1)
		}
		return nil
	})
	process, public, observations := shortBoundsProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "status", "same-delivery", []byte(`{}`), nil)
	require.Equal(t, http.StatusOK, intaketest.Send(t, request))
	process.WaitForOutput(t, `"msg":"intake stored"`)
	require.EqualValues(t, 2, publishes.Load(), "the stored publish with a lost reply must be retried once")
	_, work := fixture.Queue(t, "ci")
	for range 2 {
		require.Equal(t, "same-delivery", readQueued(t, work).ID())
	}
	require.EqualValues(t, 2, acknowledgements.Load())
}

func TestReceiverRetriesPubSubPublishAndReportsTheResult(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		first      codes.Code
		storeOn    int32
		wantStatus int
	}{
		{"refused then stored", codes.PermissionDenied, 2, http.StatusOK},
		{"all attempts refused", codes.PermissionDenied, 0, http.StatusServiceUnavailable},
		{"uncertain then refused then stored", codes.Unavailable, 3, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, release := make(chan struct{}), make(chan struct{})
			var attempts atomic.Int32
			fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, _ string) error {
				if operation != "Publish" {
					return nil
				}
				switch n := attempts.Add(1); {
				case n == 1:
					close(first)
					select {
					case <-release:
						return status.Error(row.first, "first publish refused")
					case <-ctx.Done():
						return ctx.Err()
					}
				case n == row.storeOn:
					return nil
				default:
					return status.Error(codes.PermissionDenied, "publish denied")
				}
			})
			process, public, observations := shortBoundsProcess(t, fixture)
			awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
			request := intaketest.GitHubRequest(t, public+"/webhook/github", "status", "private-delivery", []byte(`{"marker":"private-body"}`), nil)
			answered, _ := startWebhook(http.DefaultClient, request)
			testwait.Receive(t, "first Pub/Sub attempt", first)
			close(release)
			answer := testwait.Receive(t, "receiver answer", answered)
			require.NoError(t, answer.err)
			require.Equal(t, row.wantStatus, answer.status, answer.body)
			require.GreaterOrEqual(t, attempts.Load(), int32(2))
			if row.storeOn != 0 {
				require.Equal(t, row.storeOn, attempts.Load())
				process.WaitForOutput(t, `"msg":"intake stored"`)
				_, take := fixture.Queue(t, "ci")
				require.Equal(t, "private-delivery", readQueued(t, take).ID())
			} else {
				process.WaitForOutput(t, `"msg":"intake refused"`)
			}
			require.NotContains(t, process.Output.String(), "private-body")
		})
	}
}

func TestReceiverRetriesAfterASlowDefinitePubSubRefusal(t *testing.T) {
	t.Parallel()
	var publishes atomic.Int32
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, _ string) error {
		if operation != "Publish" || publishes.Add(1) != 1 {
			return nil
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			return status.Error(codes.FailedPrecondition, "test needs the provider deadline")
		}
		timer := time.NewTimer(time.Until(deadline) - 245*time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return status.Error(codes.PermissionDenied, "the first attempt stored nothing")
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	process, public, observations := shortBoundsProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "retry-after-slow-denial", []byte(`{}`), nil)
	require.Equal(t, http.StatusOK, intaketest.Send(t, request), "the second publish can confirm before the request deadline")
	require.EqualValues(t, 2, publishes.Load())
}

func TestReceiverKeepsADefinitePubSubRefusalNearItsDeadline(t *testing.T) {
	t.Parallel()
	var attempts, refusals atomic.Int32
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, _ string) error {
		if operation != "Publish" {
			return nil
		}
		delay := 250 * time.Millisecond
		if attempts.Add(1) == 1 {
			deadline, ok := ctx.Deadline()
			if !ok {
				return status.Error(codes.FailedPrecondition, "test needs the provider deadline")
			}
			// A single refusal leaves enough time for the backoff, but too little
			// to observe the answer to a retry with the provider's current latency.
			delay = time.Until(deadline) - 180*time.Millisecond
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			refusals.Add(1)
			return status.Error(codes.PermissionDenied, "publish denied")
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	process, public, observations := shortBoundsProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "denied-write", []byte(`{}`), nil)
	require.Equal(t, http.StatusServiceUnavailable, intaketest.Send(t, request))
	require.Equal(t, int32(1), refusals.Load(), "the provider must send a definite denial")
	require.Equal(t, int32(1), attempts.Load(), "a second publish has too little time to receive its answer")
	require.Eventually(t, func() bool {
		for _, line := range strings.Split(process.Output.String(), "\n") {
			if strings.Contains(line, `"msg":"intake refused"`) && strings.Contains(line, "PermissionDenied") {
				return true
			}
		}
		return false
	}, time.Second, 5*time.Millisecond, "the refusal log lost the provider's status code")
	require.NotContains(t, process.Output.String(), "publish denied")
}

func TestReceiverLogsUnconfirmedPubSubPublishForTheDelivery(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, _ string) error {
		if operation != "Publish" {
			return nil
		}
		attempts.Add(1)
		<-ctx.Done()
		return ctx.Err()
	})
	process, public, observations := shortBoundsProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "silent-publish", []byte(`{}`), nil)
	require.Equal(t, http.StatusServiceUnavailable, intaketest.Send(t, request))
	refusal := waitForRefusal(t, process, 1)
	require.Equal(t, "store_timeout", refusal["reason"])
	require.EqualValues(t, 1, attempts.Load())
	var unknown map[string]any
	require.Eventually(t, func() bool {
		for line := range strings.Lines(process.Output.String()) {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "intake Pub/Sub publish unconfirmed" {
				unknown = record
				return true
			}
		}
		return false
	}, time.Second, 5*time.Millisecond, "the physical attempt's uncertain outcome must be logged")
	require.Equal(t, "silent-publish", unknown["delivery_id"])
	require.Equal(t, refusal["sender_id"], unknown["delivery_id"])
	require.Equal(t, "other", unknown["lane"])
	if rpcStatus, received := unknown["grpc_status"]; received {
		require.Equal(t, "DeadlineExceeded", rpcStatus)
	}
	require.NotContains(t, unknown, "error")
}

func TestReceiverLogsOnlyApprovedFieldsForAnUnconfirmedPublish(t *testing.T) {
	t.Parallel()
	const privateText = "fixture-only provider text copied from an Authorization header and body"
	var attempts atomic.Int32
	fixture := queuetest.NewPubSub(t, func(_ context.Context, operation, _ string) error {
		if operation == "Publish" && attempts.Add(1) == 1 {
			return status.Error(codes.Unavailable, privateText)
		}
		return nil
	})
	process, public, observations := shortBoundsProcess(t, fixture)
	awaitCLIHealth(t, process, observations, "/readyz", http.StatusOK)
	request := intaketest.GitHubRequest(t, public+"/webhook/github", "push", "safe-publish-id", []byte(`{}`), nil)
	require.Equal(t, http.StatusOK, intaketest.Send(t, request))
	var diagnostic map[string]any
	require.Eventually(t, func() bool {
		for line := range strings.Lines(process.Output.String()) {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "intake Pub/Sub publish unconfirmed" {
				diagnostic = record
				return true
			}
		}
		return false
	}, time.Second, 5*time.Millisecond, "the uncertain attempt must produce its diagnostic")
	require.NotContains(t, process.Output.String(), privateText)
	require.NotEmpty(t, diagnostic["time"])
	delete(diagnostic, "time")
	require.Equal(t, map[string]any{
		"level": "WARN", "msg": "intake Pub/Sub publish unconfirmed",
		"delivery_id": "safe-publish-id", "lane": "other", "grpc_status": "Unavailable",
	}, diagnostic)
	require.EqualValues(t, 2, attempts.Load())
}
