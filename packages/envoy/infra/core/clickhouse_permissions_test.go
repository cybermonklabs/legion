package core_test

import (
	"encoding/json"
	"os"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
	"github.com/sjawhar/envoy/topology"
)

// The event store's reader's static set is natsgrant's ClickHouse grant entry for entry, the
// golden in testdata, and the allow lists the hub renders from it, so a change to the grant fails
// here until its golden changes with it.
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

// On a server whose authorization is the one this module renders, a user holding
// ClickHousePermissions does what the event store's reader does with each of its durables, which
// an operator made first: it reads the durable's info, binds it, pulls the one message stored
// under it and acknowledges it, and the durable's info then shows the message acknowledged. The
// same user is refused, by name, a publish on Dispatch's lane, a subject the notification stream
// captures, and the stream stores nothing of it.
func TestClickHousePermissionsReadTheirDurablesOnARealServer(t *testing.T) {
	t.Parallel()
	adminSeed, adminKey := testnkeys.User(t)
	readerSeed, readerKey := testnkeys.User(t)
	everything := core.Rules{Allow: []string{">"}}
	grant := core.ClickHousePermissions()
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything, HasSeed: true},
		{Name: "clickhouse", NKey: readerKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
	}}.Render(nil)
	require.NoError(t, err)
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)

	// Each request waits as long as testnats measures for the test: the test proves a grant, not
	// how fast the server answers.
	_, js, _ := connectGrantedWith(t, uri, adminSeed, testnats.MaxWait(t))
	// The notification stream takes ClickHouse's filters alone as its subjects, so it shares none
	// with the CI events stream, which captures notifications.ci.>.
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
		info, err := readerJS.ConsumerInfo(d.stream, d.durable)
		require.NoError(t, err, "%s: read the info of %s", d.stream, d.durable)
		require.Equal(t, uint64(1), info.NumPending, "%s: %s has the stored message pending", d.stream, d.durable)
		// nats.go refuses a bind whose subject is not the durable's one filter subject; the
		// notification durable has several (FilterSubjects), so its FilterSubject is empty.
		sub, err := readerJS.PullSubscribe(info.Config.FilterSubject, d.durable, natsgo.Bind(d.stream, d.durable))
		require.NoError(t, err, "%s: bind %s", d.stream, d.durable)
		// A fetch with no wait of its own expires at the JetStream context's (testnats.MaxWait).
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
}

// declaredConsumer is the configuration of the durable topology.Declared() declares on stream.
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
