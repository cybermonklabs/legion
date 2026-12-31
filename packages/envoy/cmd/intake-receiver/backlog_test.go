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
