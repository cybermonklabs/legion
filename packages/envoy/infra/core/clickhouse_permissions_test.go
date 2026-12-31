package core_test

import (
	"encoding/json"
	"os"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestClickHousePermissionsAreItsGrantAndGolden(t *testing.T) {
	t.Parallel()
	permissions, grant := core.ClickHousePermissions(), natsgrant.ClickHouse()
	require.Equal(t, grant.Publish, permissions.Publish.Allow)
	require.Equal(t, grant.PublishDeny, permissions.Publish.Deny)
	require.Equal(t, grant.Subscribe, permissions.Subscribe.Allow)
	require.Equal(t, grant.SubscribeDeny, permissions.Subscribe.Deny)
	data, err := os.ReadFile("testdata/clickhouse-permissions.golden.json")
	require.NoError(t, err)
	var golden core.Permissions
	require.NoError(t, json.Unmarshal(data, &golden))
	require.Equal(t, golden, permissions)
	publish, subscribe := renderedRules(t, permissions)
	require.Equal(t, golden.Publish.Allow, publish)
	require.Equal(t, golden.Subscribe.Allow, subscribe)
}

func TestClickHousePermissionsReadTheirDurablesOnARealServer(t *testing.T) {
	t.Parallel()
	adminSeed, adminKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	grant := core.ClickHousePermissions()
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything, HasSeed: true},
		{Name: "clickhouse", NKey: readerKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
	}}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

	_, js, _ := connectGrantedWith(t, uri, adminSeed, testnats.MaxWait(t))
	_, err = js.AddStream(&natsgo.StreamConfig{
		Name: bus.Stream, Subjects: bus.ClickHouseFilters(), Storage: natsgo.MemoryStorage, MaxBytes: 1 << 20,
	})
	require.NoError(t, err, "make %s", bus.Stream)
	notifications := bus.ClickHouseDurableConfig()
	_, err = js.AddConsumer(bus.Stream, &notifications)
	require.NoError(t, err, "make %s", bus.ClickHouseDurable)
	makeCIEventsStream(t, js)
	ci := declaredConsumer(t, topology.CIEventsStream, topology.ClickHouseCIDurable)
	_, err = js.AddConsumer(topology.CIEventsStream, &ci)
	require.NoError(t, err, "make %s", topology.ClickHouseCIDurable)

	durables := []struct{ stream, durable, subject, body string }{
		{bus.Stream, bus.ClickHouseDurable, bus.DispatchTopicPrefix + "example", `{"from":"dispatch"}`},
		{topology.CIEventsStream, topology.ClickHouseCIDurable, contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob), `{"from":"ci"}`},
	}
	for _, d := range durables {
		_, err := js.Publish(d.subject, []byte(d.body))
		require.NoError(t, err, "store a message on %s", d.subject)
	}

	reader, readerJS, refusals := connectGrantedWith(t, uri, readerSeed, testnats.MaxWait(t))
	for _, d := range durables {
		info := testwait.Until(t, d.durable+" to count the stored message", func() (*natsgo.ConsumerInfo, bool) {
			info, err := readerJS.ConsumerInfo(d.stream, d.durable)
			require.NoError(t, err, "%s: read the info of %s", d.stream, d.durable)
			return info, info.NumPending >= 1
		})
		require.Equal(t, uint64(1), info.NumPending, "%s: %s has the stored message pending", d.stream, d.durable)
		sub, err := readerJS.PullSubscribe(info.Config.FilterSubject, d.durable, natsgo.Bind(d.stream, d.durable))
		require.NoError(t, err, "%s: bind %s", d.stream, d.durable)
		msgs, err := sub.Fetch(1)
		require.NoError(t, err, "%s: pull %s", d.stream, d.durable)
		require.Len(t, msgs, 1)
		require.Equal(t, d.body, string(msgs[0].Data))
		require.NoError(t, msgs[0].AckSync(), "%s: acknowledge on %s", d.stream, d.durable)
		info, err = readerJS.ConsumerInfo(d.stream, d.durable)
		require.NoError(t, err)
		require.Equal(t, uint64(1), info.AckFloor.Consumer, "%s: %s holds the message acknowledged", d.stream, d.durable)
		require.Zero(t, info.NumAckPending, "%s: %s awaits no acknowledgement", d.stream, d.durable)
	}

	refused := bus.DispatchTopicPrefix + "forged"
	require.NoError(t, reader.Publish(refused, []byte(`{"from":"clickhouse"}`)))
	require.NoError(t, reader.FlushWithContext(testnats.Context(t)))
	requirePublishRefused(t, refusals, refused)
	stream, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), stream.State.Msgs, "the notification stream holds only the message stored before the reader's publish")

	stream, err = js.StreamInfo(topology.CIEventsStream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), stream.State.Msgs, "the CI events stream holds only the message stored for clickhouse-ci")
}

func declaredConsumer(t *testing.T, stream, durable string) natsgo.ConsumerConfig {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() != stream {
			continue
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == durable {
				return consumer.Config
			}
		}
	}
	t.Fatalf("topology.Declared() declares no durable %s on %s", durable, stream)
	return natsgo.ConsumerConfig{}
}
