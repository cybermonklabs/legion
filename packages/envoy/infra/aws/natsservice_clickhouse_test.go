package aws_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	envoynats "github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestNatsServiceStartsAClickHouseUserWithItsGrant(t *testing.T) {
	const (
		notificationTopic = "notifications.github.example.legion.push"
		ciTopic           = "notifications.ci.example.legion.workflow_job"
		unrelatedDurable  = "fixture-unrelated"
		notificationBody  = "fixture notification"
		ciBody            = "fixture CI event"
		pullOne           = `{"batch":1,"no_wait":true}`
	)

	adminSeed, adminKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	args := exampleArgs()
	args.Authorization = &envoyaws.AuthorizationArgs{Users: []envoyaws.UserArgs{
		{
			Name:      "example-administrator",
			NKey:      adminKey,
			HasSeed:   true,
			Publish:   &envoynats.RulesArgs{Allow: []string{"$JS.API.>", "$JS.ACK.>", notificationTopic, ciTopic}},
			Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX.>"}},
		},
		{Name: "example-event-store", NKey: readerKey, ClickHouse: true, HasSeed: true},
	}}
	script := natsCommand(t, args)[0].(string)
	_, quotedConfig, found := strings.Cut(script, "printf '%s' '")
	require.True(t, found, "the ECS task command writes the NATS configuration")
	config, _, found := strings.Cut(quotedConfig, "' > "+core.ShellQuote(*args.ConfigPath))
	require.True(t, found, "the ECS task command writes to its NATS configuration path")
	config = strings.ReplaceAll(config, `'"'"'`, "'")

	_, address := testnats.StartConfig(t, config, nil, false, testnats.AwaitSeed(adminSeed))
	admin, err := testnats.AwaitConnectSeed(t, address, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.AwaitJetStream(t, admin)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)

	for _, row := range []struct{ stream, topic, body string }{
		{bus.Stream, notificationTopic, notificationBody},
		{topology.CIEventsStream, ciTopic, ciBody},
	} {
		stream := bus.StreamConfig()
		stream.Name = row.stream
		stream.Subjects = []string{row.topic}
		_, err := adminJS.AddStream(&stream)
		require.NoError(t, err, "create stream %s", row.stream)
		_, err = adminJS.Publish(row.topic, []byte(row.body))
		require.NoError(t, err, "store a message on %s", row.stream)
	}
	for _, row := range []struct{ stream, durable, topic string }{
		{bus.Stream, bus.ClickHouseDurable, notificationTopic},
		{topology.CIEventsStream, topology.ClickHouseCIDurable, ciTopic},
		{bus.Stream, unrelatedDurable, notificationTopic},
	} {
		consumer := bus.ClickHouseDurableConfig()
		consumer.Durable = row.durable
		consumer.FilterSubject = row.topic
		consumer.FilterSubjects = nil
		_, err := adminJS.AddConsumer(row.stream, &consumer)
		require.NoError(t, err, "create pull durable %s on %s", row.durable, row.stream)
	}
	_, err = adminJS.Publish(notificationTopic, []byte("fixture notification still available for the refusal"))
	require.NoError(t, err)

	for _, row := range []struct {
		name, seed, stream, durable, topic, body string
	}{
		{"administrator_pulls_unrelated_durable", adminSeed, bus.Stream, unrelatedDurable, notificationTopic, notificationBody},
		{"clickhouse_pulls_and_acks_notifications", readerSeed, bus.Stream, bus.ClickHouseDurable, notificationTopic, notificationBody},
		{"clickhouse_pulls_and_acks_ci_events", readerSeed, topology.CIEventsStream, topology.ClickHouseCIDurable, ciTopic, ciBody},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testnats.Context(t), 5*time.Second)
			defer cancel()
			conn, err := testnats.AwaitConnectSeed(t, address, row.seed)
			require.NoError(t, err)
			t.Cleanup(conn.Close)

			inbox := conn.NewInbox()
			deliveries, err := conn.SubscribeSync(inbox)
			require.NoError(t, err)
			require.NoError(t, conn.FlushWithContext(ctx))
			require.NoError(t, conn.LastError(), "subscribe to the pull reply inbox")

			next := "$JS.API.CONSUMER.MSG.NEXT." + row.stream + "." + row.durable
			require.NoError(t, conn.PublishRequest(next, inbox, []byte(pullOne)))
			require.NoError(t, conn.FlushWithContext(ctx))
			require.NoError(t, conn.LastError(), "publish the pull request to %s", next)
			msg, err := deliveries.NextMsgWithContext(ctx)
			require.NoError(t, err, "receive a message from %s", row.durable)
			require.Equal(t, row.topic, msg.Subject)
			require.Equal(t, row.body, string(msg.Data))
			require.NoError(t, msg.AckSync(natsgo.Context(ctx)), "acknowledge a message from %s", row.durable)

			js, err := conn.JetStream()
			require.NoError(t, err)
			info, err := js.ConsumerInfo(row.stream, row.durable)
			require.NoError(t, err, "read consumer info for %s", row.durable)
			require.EqualValues(t, 1, info.AckFloor.Consumer, "the server accepted the acknowledgement")
			require.Zero(t, info.NumAckPending)
		})
	}

	refusePublish := func(t *testing.T, subject string, body []byte) {
		t.Helper()
		ctx, cancel := context.WithTimeout(testnats.Context(t), 5*time.Second)
		defer cancel()
		conn, err := testnats.AwaitConnectSeed(t, address, readerSeed)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		inbox := conn.NewInbox()
		_, err = conn.SubscribeSync(inbox)
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(ctx))
		require.NoError(t, conn.LastError(), "subscribe to the request reply inbox")
		require.NoError(t, conn.PublishRequest(subject, inbox, body))
		require.NoError(t, conn.FlushWithContext(ctx))
		refusal := conn.LastError()
		require.ErrorContains(t, refusal, fmt.Sprintf("Permissions Violation for Publish to %q", subject))
		require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation)
	}

	t.Run("clickhouse_cannot_pull_unrelated_durable", func(t *testing.T) {
		before, err := adminJS.ConsumerInfo(bus.Stream, unrelatedDurable)
		require.NoError(t, err)
		require.Positive(t, before.NumPending, "the unrelated durable has a message to deliver")
		refusePublish(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+unrelatedDurable, []byte(pullOne))
		after, err := adminJS.ConsumerInfo(bus.Stream, unrelatedDurable)
		require.NoError(t, err)
		require.Equal(t, before.NumPending, after.NumPending)
	})

	t.Run("clickhouse_cannot_delete_unrelated_durable", func(t *testing.T) {
		refusePublish(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+unrelatedDurable, nil)
		_, err := adminJS.ConsumerInfo(bus.Stream, unrelatedDurable)
		require.NoError(t, err, "the unrelated durable still exists")
		require.NoError(t, adminJS.DeleteConsumer(bus.Stream, unrelatedDurable), "the administrator can delete the same durable")
		_, err = adminJS.ConsumerInfo(bus.Stream, unrelatedDurable)
		require.ErrorIs(t, err, natsgo.ErrConsumerNotFound)
	})

	t.Run("clickhouse_cannot_purge_notifications", func(t *testing.T) {
		before, err := adminJS.StreamInfo(bus.Stream)
		require.NoError(t, err)
		require.Positive(t, before.State.Msgs, "the stream contains messages")
		refusePublish(t, "$JS.API.STREAM.PURGE."+bus.Stream, nil)
		after, err := adminJS.StreamInfo(bus.Stream)
		require.NoError(t, err)
		require.Equal(t, before.State.Msgs, after.State.Msgs, "the stream still has its messages")
		require.NoError(t, adminJS.PurgeStream(bus.Stream), "the administrator can purge the same stream")
		after, err = adminJS.StreamInfo(bus.Stream)
		require.NoError(t, err)
		require.Zero(t, after.State.Msgs)
	})
}
