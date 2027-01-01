package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/backlog"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/queue/queuetest"
	"github.com/sjawhar/envoy/internal/intake/reader"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestDuplicatePublishAndAcknowledgementsKeepBacklogCountBalanced(t *testing.T) {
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
	publishRecords := receiverBacklogRecords(t, process.Output.String())

	_, work := fixture.Queue(t, "ci")
	_, subscription := fixture.Addresses(t, "ci")
	handled, settled := make(chan string, 2), make(chan struct{}, 2)
	var readerLog bytes.Buffer
	records := backlog.ForQueues(&readerLog, backlog.Listener, subscription, "")
	consumer := reader.New(reader.Config{
		CI: reader.Lane{Queue: work, InHand: 1}, GitHubSecret: intaketest.GitHubSecret,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handled <- r.Header.Get("X-GitHub-Delivery")
			w.WriteHeader(http.StatusNoContent)
		}),
		Backlog: func(op backlog.Operation, lane delivery.Lane, at time.Time) error {
			if err := records.Record(op, lane, at); err != nil {
				return err
			}
			if op == backlog.Acknowledged {
				settled <- struct{}{}
			}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		consumer.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	for range 2 {
		require.Equal(t, "same-delivery", testwait.Receive(t, "provider copy", handled))
		testwait.Receive(t, "confirmed acknowledgement", settled)
	}
	cancel()
	testwait.Receive(t, "reader stopped", stopped)
	require.EqualValues(t, 2, acknowledgements.Load())
	ackRecords := receiverBacklogRecords(t, readerLog.String())
	require.Len(t, ackRecords, 2)

	count := 0
	for _, record := range append(publishRecords, ackRecords...) {
		switch record["operation"] {
		case "store_started":
			count++
		case "not_stored", "acknowledged":
			count--
		default:
			t.Fatalf("unexpected backlog operation: %v", record)
		}
		require.GreaterOrEqual(t, count, 0, "the count went below the two stored copies as they were acknowledged")
	}
	require.Zero(t, count, "both provider copies have been acknowledged")
}

func TestReceiverCountsAndCorrectsEachPublishAttempt(t *testing.T) {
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
			before := time.Now().UTC()
			request := intaketest.GitHubRequest(t, public+"/webhook/github", "status", "private-delivery", []byte(`{"marker":"private-body"}`), nil)
			answered, _ := startWebhook(http.DefaultClient, request)
			testwait.Receive(t, "first Pub/Sub attempt", first)
			require.Eventually(t, func() bool {
				return strings.Contains(process.Output.String(), `"operation":"store_started"`)
			}, 400*time.Millisecond, 5*time.Millisecond, "start must be visible with the first publish still waiting")
			inFlight := receiverBacklogRecords(t, process.Output.String())
			require.Len(t, inFlight, 1)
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
			lines := receiverBacklogRecords(t, process.Output.String())
			next := 0
			for attempt := int32(1); attempt <= attempts.Load(); attempt++ {
				require.Less(t, next, len(lines), "missing start for publish attempt %d", attempt)
				start := lines[next]
				require.Equal(t, "store_started", start["operation"])
				next++
				if attempt == row.storeOn || attempt == 1 && row.first == codes.Unavailable {
					continue
				}
				require.Less(t, next, len(lines), "missing correction for publish attempt %d", attempt)
				require.Equal(t, "not_stored", lines[next]["operation"])
				require.Equal(t, start["time"], lines[next]["time"])
				next++
			}
			require.Len(t, lines, next, "a successful or uncertain attempt has no correction")
			for _, line := range lines {
				require.Equal(t, "receiver", line["producer"])
				require.Equal(t, "ci", line["lane"])
				require.Len(t, line, 5, "the count line has no delivery fields")
				at, err := time.Parse(time.RFC3339Nano, line["time"])
				require.NoError(t, err)
				require.True(t, strings.HasSuffix(line["time"], "Z") && !at.Before(before) && !at.After(time.Now()), "store timestamp %s is outside the request", at)
			}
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

func TestReceiverCorrectsAPermissionRefusalNearItsDeadline(t *testing.T) {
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
	require.Eventually(t, func() bool {
		return strings.Contains(process.Output.String(), `"operation":"not_stored"`)
	}, time.Second, 5*time.Millisecond, "a last retry with too little time lost the definite denial's correction")
	lines := receiverBacklogRecords(t, process.Output.String())
	require.Len(t, lines, 2)
	require.Equal(t, "store_started", lines[0]["operation"])
	require.Equal(t, "not_stored", lines[1]["operation"])
	require.Equal(t, lines[0]["time"], lines[1]["time"])
	require.Equal(t, int32(1), attempts.Load(), "a second publish has too little time to receive its answer")
	require.Eventually(t, func() bool {
		for _, line := range strings.Split(process.Output.String(), "\n") {
			if strings.Contains(line, `"msg":"intake refused"`) && strings.Contains(line, "publish denied") {
				return true
			}
		}
		return false
	}, time.Second, 5*time.Millisecond, "the refusal log lost the provider's answer")
}

func TestReceiverTiesUnconfirmedPublishToCountStart(t *testing.T) {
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
	counts := receiverBacklogRecords(t, process.Output.String())
	require.Len(t, counts, 1, "an unanswered publish must leave its start counted")
	start := counts[0]
	require.Equal(t, "store_started", start["operation"])
	startID := start["lane"] + "/" + start["time"]
	require.Equal(t, startID, refusal["start_id"], "the refusal must identify the observed physical start")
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
	require.Equal(t, startID, unknown["start_id"])
	require.Equal(t, "other", unknown["lane"])
	if rpcStatus, received := unknown["grpc_status"]; received {
		require.Equal(t, "DeadlineExceeded", rpcStatus)
		require.Contains(t, unknown["error"], "code = DeadlineExceeded")
	} else {
		require.Equal(t, context.DeadlineExceeded.Error(), unknown["error"])
	}
}

func receiverBacklogRecords(t *testing.T, output string) []map[string]string {
	t.Helper()
	var lines []map[string]string
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, `"msg":"intake backlog count"`) {
			continue
		}
		var record map[string]string
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		lines = append(lines, record)
	}
	return lines
}
