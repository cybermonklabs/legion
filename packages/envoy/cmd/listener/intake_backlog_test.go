package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestListenerReportsBacklogOnlyAfterWorkAcknowledgement(t *testing.T) {
	t.Parallel()
	const refused, accepted = "refused-ack-delivery", "accepted-ack-delivery"
	ciAcknowledging, otherAcknowledging := make(chan struct{}, 1), make(chan struct{}, 1)
	releaseCI, releaseOther := make(chan struct{}), make(chan struct{})
	fixture := queuetest.NewPubSub(t, func(ctx context.Context, operation, resource string) error {
		if operation != "Acknowledge" {
			return nil
		}
		switch {
		case strings.HasSuffix(resource, "/ci-pull"):
			ciAcknowledging <- struct{}{}
			select {
			case <-releaseCI:
				return status.Error(codes.PermissionDenied, "acknowledgement denied")
			case <-ctx.Done():
				return ctx.Err()
			}
		case strings.HasSuffix(resource, "/other-pull"):
			otherAcknowledging <- struct{}{}
			select {
			case <-releaseOther:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		default:
			return nil
		}
	})
	ci, _ := fixture.Queue(t, "ci")
	other, _ := fixture.Queue(t, "other")
	_, ciAddress := fixture.Addresses(t, "ci")
	_, otherAddress := fixture.Addresses(t, "other")
	failedAddress, _ := fixture.Addresses(t, "failed")
	_, failed := fixture.Queue(t, "failed")
	settings := ciLaneListenerEnv(append(fixture.Env(), intakeReadCI+"="+ciAddress, intakeReadOther+"="+otherAddress,
		intakeFailed+"="+failedAddress, intakeSetAside+"="+refused+","+accepted)...)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "queue-counts", settings...)
	listener.waitHealthy(t)
	putIntakeReplay(t, ci, intakeGitHub("check_run", refused, `{}`, time.Now()))
	putIntakeReplay(t, other, intakeGitHub("push", accepted, `{}`, time.Now()))
	testwait.Receive(t, "CI acknowledgement held by Pub/Sub", ciAcknowledging)
	testwait.Receive(t, "other acknowledgement held by Pub/Sub", otherAcknowledging)
	require.NotContains(t, listener.Output.String(), `"msg":"intake backlog count"`)
	copies, err := failed.Take(testwait.Context(t), 2)
	require.NoError(t, err)
	require.Len(t, copies, 2, "both terminal copies must already exist")
	var ids []string
	for _, copy := range copies {
		ids = append(ids, copy.Message().Attributes["id"])
	}
	require.ElementsMatch(t, []string{refused, accepted}, ids)
	confirmedAfter := time.Now().UTC()
	close(releaseCI)
	close(releaseOther)
	listener.WaitForOutput(t, `"msg":"intake confirm failed"`, refused)
	require.Eventually(t, func() bool {
		return strings.Contains(listener.Output.String(), `"msg":"intake backlog count"`)
	}, 2*time.Second, 5*time.Millisecond, "missing count for the accepted acknowledgement")
	var lines []map[string]string
	for _, line := range strings.Split(listener.Output.String(), "\n") {
		if strings.Contains(line, `"msg":"intake backlog count"`) {
			var record map[string]string
			require.NoError(t, json.Unmarshal([]byte(line), &record))
			lines = append(lines, record)
		}
	}
	require.Len(t, lines, 1)
	require.Len(t, lines[0], 5, "the count line has no delivery fields")
	require.Equal(t, "acknowledged", lines[0]["operation"])
	require.Equal(t, "other", lines[0]["lane"])
	require.Equal(t, "listener", lines[0]["producer"])
	at, err := time.Parse(time.RFC3339Nano, lines[0]["time"])
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(lines[0]["time"], "Z") && !at.Before(confirmedAfter) && !at.After(time.Now()), "acknowledgement timestamp %s outside the provider's confirmation window", at)
}
