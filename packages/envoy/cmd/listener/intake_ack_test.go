package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestListenerStoresTerminalCopiesBeforeWorkAcknowledgment(t *testing.T) {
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
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "queue-acknowledgments", settings...)
	listener.waitHealthy(t)
	putIntakeReplay(t, ci, intakeGitHub("check_run", refused, `{}`, time.Now()))
	putIntakeReplay(t, other, intakeGitHub("push", accepted, `{}`, time.Now()))
	testwait.Receive(t, "CI acknowledgement held by Pub/Sub", ciAcknowledging)
	testwait.Receive(t, "other acknowledgement held by Pub/Sub", otherAcknowledging)
	require.Zero(t, fixture.PubSubAckCount(t, refused))
	require.Zero(t, fixture.PubSubAckCount(t, accepted))
	copies, err := failed.Take(testwait.Context(t), 2)
	require.NoError(t, err)
	require.Len(t, copies, 2, "both terminal copies must already exist")
	var ids []string
	for _, copy := range copies {
		ids = append(ids, copy.Message().Attributes["id"])
	}
	require.ElementsMatch(t, []string{refused, accepted}, ids)
	close(releaseCI)
	close(releaseOther)
	listener.WaitForOutput(t, `"msg":"intake confirm failed"`, refused)
	testwait.Eventually(t, "the accepted work acknowledgment reaches Pub/Sub", func() bool {
		return fixture.PubSubAckCount(t, accepted) == 1
	})
	require.Zero(t, fixture.PubSubAckCount(t, refused))
	require.NotContains(t, listener.Output.String(), `"msg":"intake backlog count"`)
}
