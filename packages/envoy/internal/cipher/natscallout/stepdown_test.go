//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestAStepDownServiceCanRequestLeaderStepDown(t *testing.T) {
	t.Parallel()
	const durable = "example-stepdown-durable"
	streamStepDown := "$JS.API.STREAM.LEADER.STEPDOWN." + bus.Stream
	consumerStepDown := "$JS.API.CONSUMER.LEADER.STEPDOWN." + bus.Stream + "." + durable
	listed, err := config.ParseNATSServices("jsread/-/*="+stepdownAccount+" stepdown/-/*="+stepdownAccount, boot.Settings{})
	require.NoError(t, err)
	keys := testnats.NewCalloutKeys(t)
	hub, url := testnats.StartWithCalloutServer(t, keys)
	settings := serviceSettings(t, url, keys)
	settings.Services = listed
	first := startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken}, Decide)

	option, _ := natscred.StepDown(hourLong(stepdownAccount))
	client := connectWith(t, url, option, natsgrant.StepDownInbox)
	cid, err := client.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "stepdown/"+stepdownAccount, authorizedUser(t, hub, cid))
	reader := connectService(t, url, hourLong(stepdownAccount), natsgrant.JSReadInbox)
	cid, err = reader.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "jsread/"+stepdownAccount, authorizedUser(t, hub, cid))
	reader.refused(t, streamStepDown, nil)

	for _, subject := range []string{streamStepDown, consumerStepDown} {
		t.Run(subject, func(t *testing.T) {
			var reply *nats.Msg
			client.answers(t, subject, func(ctx context.Context) (err error) {
				reply, err = client.RequestWithContext(ctx, subject, nil)
				return err
			})
			var answer server.ApiResponse
			require.NoError(t, json.Unmarshal(reply.Data, &answer))
			require.NotNil(t, answer.Error)
			require.Equal(t, uint16(server.JSClusterRequiredErr), answer.Error.ErrCode)
		})
	}
	for _, subject := range []string{
		"notifications.example.stepdown",
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable,
	} {
		client.refused(t, subject, nil)
	}

	first.Close()
	settings.Services = listed[:1]
	registry := metrics.New()
	second := startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, Metrics: NewMetrics(registry)}, Decide)
	nc, err := nats.Connect(url, option, nats.CustomInboxPrefix(natsgrant.StepDownInbox), nats.NoReconnect(), nats.Timeout(testwait.UntilGiveUp(t)))
	if nc != nil {
		nc.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization)
	second.Close()
	require.Equal(t, 1, refusedFor(t, registry, labelServiceNotListed))
}
