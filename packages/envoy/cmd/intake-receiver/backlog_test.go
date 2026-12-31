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

func TestReceiverReportsOneBacklogStartAcrossPublishAttempts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		first      codes.Code
		recover    bool
		correct    bool
		wantStatus int
	}{
		{"refused then stored", codes.PermissionDenied, true, false, http.StatusOK},
		{"all attempts refused", codes.PermissionDenied, false, true, http.StatusServiceUnavailable},
		{"uncertain then refused", codes.Unavailable, false, false, http.StatusServiceUnavailable},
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
				case row.recover:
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
			started := time.Now().UTC()
			inFlight := receiverBacklogRecords(t, process.Output.String())
			require.Len(t, inFlight, 1)
			close(release)
			answer := testwait.Receive(t, "receiver answer", answered)
			require.NoError(t, answer.err)
			require.Equal(t, row.wantStatus, answer.status, answer.body)
			require.GreaterOrEqual(t, attempts.Load(), int32(2))
			if row.correct {
				process.WaitForOutput(t, `"operation":"not_stored"`)
			}
			if row.recover {
				_, take := fixture.Queue(t, "ci")
				require.Equal(t, "private-delivery", readQueued(t, take).ID())
			}
			lines := receiverBacklogRecords(t, process.Output.String())
			if row.correct {
				require.Len(t, lines, 2)
				require.Equal(t, "not_stored", lines[1]["operation"])
				require.Equal(t, lines[0]["time"], lines[1]["time"])
			} else {
				require.Len(t, lines, 1)
			}
			require.Equal(t, "store_started", lines[0]["operation"])
			for _, line := range lines {
				require.Equal(t, "receiver", line["producer"])
				require.Equal(t, "ci", line["lane"])
				require.Len(t, line, 5, "the count line has no delivery fields")
				at, err := time.Parse(time.RFC3339Nano, line["time"])
				require.NoError(t, err)
				require.True(t, strings.HasSuffix(line["time"], "Z") && !at.Before(before) && !at.After(started), "store timestamp %s outside the first attempt", at)
			}
		})
	}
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
				return status.Error(codes.Internal, "test needs the provider deadline")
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
