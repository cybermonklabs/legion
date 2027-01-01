package streams_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

// census is a hub set for a census: the declared streams made, a listener's durable and its
// convert form, a session consumer the records name, and the barrier stream standing.
type census struct {
	*hub
	barrierAt, recordsAt, freshAt atomic.Int64
	calls                         atomic.Int64
	// listenerFresh is the listener's durable in its fresh form, which the selection records name.
	listenerFresh string
}

// listenerShape is the durable a listener of machineID creates (cmd/listener, durable.go).
func listenerConsumer(name string) *natsgo.ConsumerConfig {
	return &natsgo.ConsumerConfig{
		Durable: name, DeliverSubject: natsgo.NewInbox(), FilterSubject: bus.ListenerDurableFilter,
		AckPolicy: natsgo.AckExplicitPolicy,
	}
}

const sessionConsumer = "s-ses_a"

func startCensus(t *testing.T, grant natsgrant.Permissions) *census {
	t.Helper()
	c := &census{hub: startHub(t, 1, grant), listenerFresh: bus.ListenerDurable("hub") + "~" + nuid.Next()}
	c.makeDeclared(t, streamset.Settings{})
	for _, name := range []string{bus.ListenerDurable("hub"), c.listenerFresh} {
		_, err := c.js.AddConsumer(bus.Stream, listenerConsumer(name))
		require.NoError(t, err)
	}
	_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: sessionConsumer, FilterSubjects: []string{"notifications.envoy.agent.ses_a"}, AckPolicy: natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)
	_, err = c.js.AddStream(&natsgo.StreamConfig{Name: natsgrant.HoldBarrierStream, Subjects: []string{"_ENVOY_HOLD_BARRIER.x"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	return c
}

// input is the census's input on c: held, by a hold that every stream made here is older than, the
// session family converted, the barrier and the records' and
// fresh names' reads each counted in the order they came, a meta barrier that runs the listing and
// answers one meta leader, the listener machine ids hub and x, and the listener's fresh durable
// recorded.
func (c *census) input() streams.CensusInput {
	return streams.CensusInput{
		Phase:    phase(natsgrant.OperatorPhaseHeld),
		Cutovers: cutoverRows(map[string]string{"session": streams.CutoverDone}),
		Barrier: func(_ context.Context, bucket string) error {
			if bucket == bus.SessionConsumersBucket {
				c.barrierAt.Store(c.calls.Add(1))
			}
			return nil
		},
		HeldSince:   time.Now().Add(time.Hour),
		MetaBarrier: oneMetaLeader,
		Consumers:   streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub", "x"}}),
		RecordedFreshNames: func(context.Context) ([]string, error) {
			c.freshAt.Store(c.calls.Add(1))
			return []string{c.listenerFresh}, nil
		},
		RecordedSessionConsumers: func(context.Context) ([]streams.ConsumerShape, error) {
			c.recordsAt.Store(c.calls.Add(1))
			return []streams.ConsumerShape{{
				Stream: bus.Stream, Name: sessionConsumer, FilterSubjects: []string{"notifications.envoy.agent.ses_a"},
				AckPolicy: natsgo.AckExplicitPolicy,
			}}, nil
		},
	}
}

// cutoverRows is a CensusInput's Cutovers that answers rows, family to state.
func cutoverRows(rows map[string]string) func(context.Context) (map[string]string, error) {
	return func(context.Context) (map[string]string, error) { return rows, nil }
}

func (c *census) consumers(t *testing.T, stream string) []string {
	t.Helper()
	var names []string
	for name := range c.js.ConsumerNames(stream) {
		names = append(names, name)
	}
	return names
}

// requireConsumerKept fails unless before, a consumer of stream read before the census, is there
// as it was: not made again, with its configuration and its delivery state.
func (c *census) requireConsumerKept(t *testing.T, stream string, before *natsgo.ConsumerInfo) {
	t.Helper()
	after, err := c.js.ConsumerInfo(stream, before.Name)
	require.NoError(t, err, "the census removed %s", before.Name)
	require.Equal(t, before.Created, after.Created, "the census made %s again", before.Name)
	require.Equal(t, before.Config, after.Config)
	require.Equal(t, before.Delivered, after.Delivered)
	require.Equal(t, before.AckFloor, after.AckFloor)
	require.Equal(t, before.NumPending, after.NumPending)
	require.Equal(t, before.NumAckPending, after.NumAckPending)
}

// oneMetaLeader is a census's meta barrier that runs the listing and answers that one meta leader
// answered the barrier and the listing.
func oneMetaLeader(ctx context.Context, listing func(context.Context) error) error {
	return listing(ctx)
}

// The census fails naming each declared stream that the server writes by a setting its declaration
// does not have, and sends no stream write: a republish on the interest bucket, which the hold's
// preflight reads, and on ENVOY_MEASURE and the Legion task bucket, which it does not. Each republish
// is still there after the census. Control: against a declaration of ENVOY_MEASURE that has the same
// republish, the census names the other two alone.
func TestStreamsCensusFailsOnAServerWriteItsDeclarationLacks(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	declared := streamset.Declared(streamset.Settings{})
	republishes := map[string]*natsgo.RePublish{
		"KV_" + bus.InterestBucket: {Source: ">", Destination: "_INBOX.plant.>"},
		streamset.MeasureStream:    {Source: ">", Destination: "plant.measure.>"},
		"KV_" + legiontasks.Bucket: {Source: "$KV." + legiontasks.Bucket + ".k", Destination: "plant.tasks"},
	}
	measure, ok := streamset.Find(declared, streamset.MeasureStream)
	require.True(t, ok)
	measure.Config.RePublish = republishes[streamset.MeasureStream]
	_, err := c.js.AddStream(&measure.Config)
	require.NoError(t, err)
	for _, stream := range []string{"KV_" + bus.InterestBucket, "KV_" + legiontasks.Bucket} {
		info, err := c.js.StreamInfo(stream)
		require.NoError(t, err)
		info.Config.RePublish = republishes[stream]
		_, err = c.js.UpdateStream(&info.Config)
		require.NoError(t, err)
	}
	conn := c.connect(t, operatorInbox, nil)
	c.writes.Take(t)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Len(t, report.Failures, len(republishes), "%v", report.Lines())
	for stream, republish := range republishes {
		requireFinding(t, report.Failures, stream, "", `republish "`+republish.Source+" -> "+republish.Destination+`", which its declaration does not have`)
	}
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")
	for stream, republish := range republishes {
		info, err := c.js.StreamInfo(stream)
		require.NoError(t, err)
		require.Equal(t, republish, info.Config.RePublish, "the census changed %s's republish", stream)
	}

	for index := range declared {
		if declared[index].Name == streamset.MeasureStream {
			declared[index] = measure
		}
	}
	report, err = streams.CensusWithDeclared(t.Context(), conn, c.input(), declared)
	require.NoError(t, err)
	require.Len(t, report.Failures, len(republishes)-1, "%v", report.Lines())
	for _, failure := range report.Failures {
		require.NotEqual(t, streamset.MeasureStream, failure.Stream, "the census failed on a setting that the declaration has")
	}
}

// The census takes the intake's stores (stores.Declared) as declared, rows of the topology table that
// the declared set holds and the census hub makes with it: the delivery stream with its two route
// durables, and the body store with a reader's ordered consumer. Two censuses are clean and change
// nothing, and every store, durable and body stays.
func TestTheCensusKeepsTheIntakeStores(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	durables := map[string][]string{}
	var bodiesStream string
	var body natsgo.ObjectStore
	for _, store := range stores.Declared(1) {
		switch {
		case store.Stream != nil:
			name := store.Stream.Name
			for _, durable := range store.Consumers {
				_, err := c.js.AddConsumer(name, &durable, natsgo.Context(ctx))
				require.NoError(t, err)
				durables[name] = append(durables[name], durable.Durable)
			}
		case store.Object != nil:
			var err error
			body, err = c.js.ObjectStore(store.Object.Bucket)
			require.NoError(t, err, "the census hub did not make the declared body store")
			_, err = body.PutBytes("body", []byte("a stored body"))
			require.NoError(t, err)
			bodiesStream = "OBJ_" + store.Object.Bucket
		}
	}
	require.Len(t, durables, 1, "stores.Declared names no delivery stream with durables")
	require.NotEmpty(t, bodiesStream, "stores.Declared names no body store")
	watcher, err := body.Watch()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, watcher.Stop()) })
	readers := c.consumers(t, bodiesStream)
	require.NotEmpty(t, readers, "the body store's watcher made no ordered consumer")

	conn := c.connect(t, operatorInbox, nil)
	for range 2 {
		report, err := streams.Census(ctx, conn, c.input())
		require.NoError(t, err)
		require.Equal(t, []string{"CLEAN"}, report.Lines())
	}
	for stream, names := range durables {
		left := c.consumers(t, stream)
		for _, name := range names {
			require.Contains(t, left, name, "the census removed the intake's durable %s", name)
		}
	}
	require.ElementsMatch(t, readers, c.consumers(t, bodiesStream), "the census removed the body store's reader")
	got, err := body.GetBytes("body")
	require.NoError(t, err, "the census removed the intake's body store")
	require.Equal(t, "a stored body", string(got))
}

// The census names each undeclared stream older than the hold with its creation time and its
// subjects, neither a change nor a failure, and leaves it: the Legion task bucket under declarations
// that no longer have it, and a stream no build declares. Each keeps its configuration, its creation
// time, its state and its stored message, and the census sends no stream write. It names the consumer
// of the undeclared stream too, with its configuration and its position, and leaves it.
func TestStreamsCensusLeavesStreamsOlderThanTheHold(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const taskStream = "KV_" + legiontasks.Bucket
	active := slices.DeleteFunc(streamset.Declared(streamset.Settings{}), func(stream streamset.Stream) bool {
		return stream.Name == taskStream
	})
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	_, err = c.js.AddConsumer("PLANT", &natsgo.ConsumerConfig{Durable: "reader", FilterSubject: "plant.sentinel", AckPolicy: natsgo.AckExplicitPolicy})
	require.NoError(t, err)
	type kept struct {
		info    *natsgo.StreamInfo
		message *natsgo.RawStreamMsg
	}
	before := map[string]kept{}
	for stream, subject := range map[string]string{taskStream: "$KV." + legiontasks.Bucket + ".sentinel", "PLANT": "plant.sentinel"} {
		ack, err := c.js.Publish(subject, []byte("keep these exact bytes\n"))
		require.NoError(t, err)
		info, err := c.js.StreamInfo(stream)
		require.NoError(t, err)
		message, err := c.js.GetMsg(stream, ack.Sequence)
		require.NoError(t, err)
		before[stream] = kept{info, message}
	}
	reader := testwait.Until(t, "the undeclared stream's consumer to count its message", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo("PLANT", "reader")
		require.NoError(t, err)
		return info, info.NumPending == 1
	})
	writes := testnats.WatchStreamWrites(t, c.url, "PURGE")

	report, err := streams.CensusWithDeclared(t.Context(), c.connect(t, operatorInbox, nil), c.input(), active)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Len(t, report.Left, len(before)+1, "%v", report.Lines())
	require.Empty(t, writes.Take(t), "the census wrote a stream")
	requireFinding(t, report.Left, "PLANT", "reader", "a consumer of an undeclared stream")
	for _, finding := range report.Left {
		if finding.Consumer == "reader" {
			require.Equal(t, "plant.sentinel", finding.Info.Config.FilterSubject)
			require.Equal(t, uint64(1), finding.Info.NumPending)
		}
	}
	c.requireConsumerKept(t, "PLANT", reader)
	for stream, was := range before {
		requireFinding(t, report.Left, stream, "", "undeclared, made at "+was.info.Created.UTC().Format(time.RFC3339)+", before the hold began at ")
		requireFinding(t, report.Left, stream, "", "; 1 messages, ")
		require.Contains(t, strings.Join(report.Lines(), "\n"), fmt.Sprintf("; its subjects: %q", was.info.Config.Subjects))
		after, err := c.js.StreamInfo(stream)
		require.NoError(t, err, "the census removed %s", stream)
		require.Equal(t, was.info.Config, after.Config)
		require.Equal(t, was.info.Created, after.Created, "the census made %s again", stream)
		require.Equal(t, was.info.State, after.State)
		message, err := c.js.GetMsg(stream, was.message.Sequence)
		require.NoError(t, err)
		require.Equal(t, was.message, message)
	}
}

// A declared stream's source is compared by its filter too: with the declared one wider than the
// declaration's, the census names it, and with the same filter it names nothing.
func TestTheCensusComparesADeclaredSourcesFilter(t *testing.T) {
	t.Parallel()
	sourced := func(filter string) natsgo.StreamConfig {
		return natsgo.StreamConfig{Name: "COPY", Sources: []*natsgo.StreamSource{{Name: "ORIGIN", FilterSubject: filter}}}
	}
	declared := streamset.Stream{Name: "COPY", Config: sourced("origin.a.>")}
	info := func(filter string) streamset.Info {
		return streamset.Info{StreamInfo: natsgo.StreamInfo{Config: sourced(filter)}}
	}
	require.Empty(t, streams.UndeclaredWrites(declared, info("origin.a.>")))
	require.Equal(t, []string{`sources from "ORIGIN" (in full "ORIGIN (filter origin.>)")`}, streams.UndeclaredWrites(declared, info("origin.>")))
}

// The finding of an undeclared stream prints every subject of the stream, and the finding that a
// hold's stop records holds the first five and the count of the others.
func TestAStopsFindingHoldsFewSubjects(t *testing.T) {
	t.Parallel()
	finding := streams.Finding{Stream: "PLANT", What: "undeclared", Subjects: []string{"p.1", "p.2", "p.3", "p.4", "p.5", "p.6", "p.7"}}
	require.Equal(t, `PLANT: undeclared; its subjects: ["p.1" "p.2" "p.3" "p.4" "p.5" "p.6" "p.7"]`, finding.String())
	require.Equal(t, `PLANT: undeclared; its subjects: ["p.1" "p.2" "p.3" "p.4" "p.5"] and 2 more`, finding.Brief())
	finding.Subjects = finding.Subjects[:5]
	require.Equal(t, finding.String(), finding.Brief())
}

// slowHub is a connection to a hub whose clock reads slow behind this machine's: each stream's info
// in STREAM.LIST's answers carries its creation time and its ts that much earlier.
type slowHub struct {
	*natsgo.Conn
	slow time.Duration
}

func (h slowHub) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	msg, err := h.Conn.RequestWithContext(ctx, subject, data)
	if err != nil || subject != "$JS.API.STREAM.LIST" {
		return msg, err
	}
	var answer map[string]any
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return nil, err
	}
	listed, _ := answer["streams"].([]any)
	for _, entry := range listed {
		info, _ := entry.(map[string]any)
		for _, field := range []string{"created", "ts"} {
			text, _ := info[field].(string)
			at, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				return nil, fmt.Errorf("%s of a listed stream: %w", field, err)
			}
			info[field] = at.Add(-h.slow).Format(time.RFC3339Nano)
		}
	}
	msg.Data, err = json.Marshal(answer)
	return msg, err
}

// The census fails naming an undeclared stream made since the hold began, and one whose age against
// the hold it cannot tell, each with why, and leaves the stream: made after the hold's time; made
// within the clock margin before it; made in the hold where the machine that set the hold is 3 minutes
// fast and the hub 3 minutes slow, so that the two times stand further apart than either clock may be
// wrong; and made well before it, on a hub whose server answers for the stream with a clock further
// behind this machine's than one clock may be. The stream's consumer is named beside it, and is no
// failure.
func TestStreamsCensusFailsOnAStreamMadeSinceTheHold(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	info, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	_, err = c.js.AddConsumer("PLANT", &natsgo.ConsumerConfig{Durable: "reader", AckPolicy: natsgo.AckExplicitPolicy})
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)
	c.writes.Take(t)
	for _, row := range []struct {
		name string
		conn streams.Requester
		held time.Time
		why  string
	}{
		{"since the hold", conn, info.Created.Add(-time.Hour), "a program that the hold should have stopped still makes streams"},
		{"within the margin", conn, info.Created.Add(time.Minute), "less than 10m0s before the hold began"},
		{"by two clocks", slowHub{conn, 3 * time.Minute}, info.Created.Add(3*time.Minute - 20*time.Second), "less than 10m0s before the hold began"},
		{"by a slow clock", slowHub{conn, time.Hour}, info.Created.Add(time.Minute), "but the hub server that answers for the stream now reads"},
	} {
		in := c.input()
		in.HeldSince = row.held
		report, err := streams.Census(t.Context(), row.conn, in)
		require.NoError(t, err, row.name)
		require.Equal(t, 1, report.ExitCode(), "%s: %v", row.name, report.Lines())
		require.Len(t, report.Failures, 1, "%s: %v", row.name, report.Lines())
		requireFinding(t, report.Failures, "PLANT", "", row.why)
		require.Len(t, report.Left, 1, "%s: %v", row.name, report.Lines())
		requireFinding(t, report.Left, "PLANT", "reader", "a consumer of an undeclared stream")
	}
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")
	after, err := c.js.StreamInfo("PLANT")
	require.NoError(t, err, "the census removed PLANT")
	require.Equal(t, info.Created, after.Created)
}

// consumerDeletes watches the hub's CONSUMER.DELETE requests from now on, and answers those sent
// since.
func (c *census) consumerDeletes(t *testing.T) func() []string {
	t.Helper()
	conn := testnats.Connect(t, c.url)
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync("$JS.API.CONSUMER.DELETE.>")
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	return func() []string {
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		var subjects []string
		for {
			msg, err := sub.NextMsg(50 * time.Millisecond)
			if err != nil {
				return subjects
			}
			subjects = append(subjects, msg.Subject)
		}
	}
}

// The census names each consumer that differs from the declared set with who puts it right and with
// its configuration and position as the hub answers them, neither a change nor a failure, sends no
// consumer delete, and leaves its position: an undeclared consumer of the notification stream, one
// of the intake's delivery stream, whose interest retention keeps a message for it alone, and a
// declared listener's durable with another filter.
func TestStreamsCensusLeavesEachConsumerAtItsPosition(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	stray := c.pullWithAFloor(t, "stray", "notifications.github.example.>", "notifications.github.example.push")
	declared := listenerConsumer(bus.ListenerDurable("x"))
	declared.FilterSubject = "notifications.dispatch.issue.PRIV.>"
	_, err := c.js.AddConsumer(bus.Stream, declared)
	require.NoError(t, err)
	_, err = c.js.AddConsumer(topology.IntakeDeliveriesStream, &natsgo.ConsumerConfig{
		Durable: "stray", FilterSubject: topology.IntakeGitHubSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)
	_, err = c.js.Publish(strings.TrimSuffix(topology.IntakeGitHubSubjects, ">")+"sentinel", []byte("delivery"))
	require.NoError(t, err)
	pending := testwait.Until(t, "the intake's stray consumer to count its message", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo(topology.IntakeDeliveriesStream, "stray")
		require.NoError(t, err)
		return info, info.NumPending == 1
	})
	differs, err := c.js.ConsumerInfo(bus.Stream, declared.Durable)
	require.NoError(t, err)
	const nobody = "matches no declared consumer; no owner is known: an administrator deletes it only once the declaration names it as retired"
	deletes := c.consumerDeletes(t)

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, deletes(), "the census deleted a consumer")
	require.Len(t, report.Left, 3, "%v", report.Lines())
	for _, row := range []struct {
		stream string
		before *natsgo.ConsumerInfo
		what   string
	}{
		{bus.Stream, stray, nobody},
		{topology.IntakeDeliveriesStream, pending, nobody},
		{bus.Stream, differs, "its owner puts it right: the listener of machine x, at its start"},
	} {
		requireFinding(t, report.Left, row.stream, row.before.Name, row.what)
		for _, finding := range report.Left {
			if finding.Stream == row.stream && finding.Consumer == row.before.Name {
				// CONSUMER.INFO adds the server's version and API level to the metadata, and CONSUMER.LIST
				// does not.
				want, got := row.before.Config, finding.Info.Config
				want.Metadata, got.Metadata = nil, nil
				require.Equal(t, want, got)
				require.Equal(t, row.before.AckFloor, finding.Info.AckFloor)
				require.Equal(t, row.before.NumPending, finding.Info.NumPending)
				require.Contains(t, finding.String(), `"ack_floor":`)
			}
		}
		c.requireConsumerKept(t, row.stream, row.before)
	}
	info, err := c.js.StreamInfo(topology.IntakeDeliveriesStream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), info.State.Msgs, "the delivery stream dropped the message its consumer keeps")
}

// The census names who puts a consumer right: the owner in natsgrant's inventory, for a consumer in
// its fresh form too; the reader or the webhook listener for the event store's CI durable; the
// session listener for a session's; and no one for a name it does not know.
func TestTheCensusNamesEachConsumersOwner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ stream, consumer, owner string }{
		{bus.Stream, bus.ListenerDurable("x") + "~" + nuid.Next(), "the listener of machine x, at its start"},
		{topology.CICopiesStream, bus.DispatchCIDurable, "the topology Job, by its next run"},
		{bus.Stream, "catchup-retirements", "catch-up, by its recovery procedure and never by a delete"},
		{topology.CIEventsStream, topology.ClickHouseCIDurable, "its reader, or the webhook listener that makes it"},
		{topology.IntakeDeliveriesStream, topology.IntakeGitHubDurable, "the topology Job, by its next run"},
		{bus.Stream, sessionConsumer, "the session listener, when the session registers again"},
		{bus.Stream, natsgrant.ConsumerDrillDurable, "the consumer drill's job, which manages it"},
		{bus.Stream, "stray", "no owner is known"},
		{topology.CICopiesStream, sessionConsumer, "no owner is known"},
	} {
		require.Contains(t, streams.ConsumerOwner(row.stream, row.consumer), row.owner, "%s on %s", row.consumer, row.stream)
	}
}

// Every declared consumer that has a name has an owner, so the census never says of one that nobody
// is known to put it right: each named shape of DeclaredConsumers, with a listener's and every
// durable of a daemon, and a member of the proof-frontier family, the one shape that names a family.
// An ordered consumer has no fixed name, and its reader makes it again.
func TestEveryDeclaredConsumerHasAnOwner(t *testing.T) {
	t.Parallel()
	set := streams.ConsumerSet{ListenerMachineIDs: []string{"x"}}
	for _, durable := range consumernames.DaemonDurables("INFRA") {
		set.Daemons = append(set.Daemons, streams.ConsumerShape{Stream: bus.Stream, Name: durable})
	}
	for _, shape := range streams.DeclaredConsumers(set) {
		name := shape.Name
		switch {
		case shape.Ordered:
			continue
		case shape.Family != nil:
			name = natsgrant.ProofFrontierDurablePrefix + "INFRA"
			_, member := shape.Family(name)
			require.True(t, member, "a family of %s that this test names no member of", shape.Stream)
		}
		require.NotEmpty(t, name, "a shape on %s with neither a name nor a family", shape.Stream)
		require.Contains(t, streams.ConsumerOwner(shape.Stream, name), "its owner puts it right: ", "%s on %s", name, shape.Stream)
	}
}

// A declared stream that is sealed, which the server cannot turn off, fails the census, which goes
// on past it: it names PLANT, an undeclared stream listed after it, too.
func TestStreamsCensusFailsOnASealedStream(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const taskStream = "KV_" + legiontasks.Bucket
	info, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	info.Config.Sealed = true
	_, err = c.js.UpdateStream(&info.Config)
	require.NoError(t, err)
	_, err = c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	c.writes.Take(t)

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, taskStream, "", "sealed, which nats-server cannot turn off")
	requireFinding(t, report.Left, "PLANT", "", "undeclared")
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")
}

// The census takes its listings inside the meta barrier, and reports nothing they found until the
// barrier answers that one meta leader answered it and the listings: with a barrier that runs the
// listings and then answers that the meta group moved to another term, the census is UNKNOWN,
// naming that and not PLANT, an undeclared stream. A census given no meta barrier is UNKNOWN too.
// Then a barrier that answers one meta leader makes an undeclared stream
// BEFORE and an undeclared consumer before on the notification stream just before it runs the
// listing, and another pair, AFTER and after, just after the listing returns: the census names
// PLANT and the first pair, which only a listing inside the barrier sees, and neither of
// the second, which a listing after the barrier would see. It fails when the census lists streams
// or consumers outside the barrier, before it or after it.
func TestStreamsCensusListsInsideTheMetaBarrier(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	in := c.input()
	listed := false
	in.MetaBarrier = func(ctx context.Context, listing func(context.Context) error) error {
		if err := listing(ctx); err != nil {
			return err
		}
		listed = true
		return errors.New("the meta group was at term 4, leader n1, before the barrier, and at term 5, leader n2, after the listing")
	}
	report, err := streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.True(t, listed, "the census gave its barrier no listing: %v", report.Lines())
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, strings.Join(report.Unknown, "\n"), "term 5, leader n2")
	require.Empty(t, report.Left, "a census whose barrier answered another term reported its listing")

	in.MetaBarrier = nil
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Left, "a census with no meta barrier reported a listing")

	plant := func(stream, consumer string) {
		_, err := c.js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{consumer + ".>"}, Storage: natsgo.MemoryStorage})
		require.NoError(t, err, "make %s", stream)
		_, err = c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy})
		require.NoError(t, err, "make consumer %s", consumer)
	}
	in = c.input()
	in.MetaBarrier = func(ctx context.Context, listing func(context.Context) error) error {
		plant("BEFORE", "before")
		if err := listing(ctx); err != nil {
			return err
		}
		plant("AFTER", "after")
		return nil
	}
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	requireFinding(t, report.Left, "PLANT", "", "undeclared")
	requireFinding(t, report.Left, "BEFORE", "", "undeclared")
	requireFinding(t, report.Left, bus.Stream, "before", "matches no declared consumer")
	for _, finding := range slices.Concat(report.Failures, report.Left) {
		require.False(t, finding.Stream == "AFTER" || finding.Consumer == "after", "the census named %v, made after its barrier's listing: %v", finding, report.Lines())
	}
}

// With nothing planted the census is clean and writes no stream, and it reads the records and the
// fresh names only after its barrier on their bucket.
func TestStreamsCensusOfNothingPlantedIsClean(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	c.writes.Take(t)
	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")
	require.Less(t, c.barrierAt.Load(), c.recordsAt.Load(), "the census read the records before its barrier")
	require.Less(t, c.barrierAt.Load(), c.freshAt.Load(), "the census read the fresh names before its barrier")
}

// A notification stream that allows per-message TTL, which nats-server cannot turn off, passes the
// census when the deployment allows it (ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL), and the census changes
// nothing. Control: under settings that leave it off, the same stream fails the census, naming
// allow_msg_ttl; and with the setting on, a bucket's stream that allows TTL fails it too, since
// only the notification stream may carry it.
func TestStreamsCensusKeepsTheNotificationStreamsTTLOnlyUnderTheSetting(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	allowTTL := func(stream string) {
		t.Helper()
		info, err := c.js.StreamInfo(stream)
		require.NoError(t, err)
		config := info.Config
		config.AllowMsgTTL = true
		_, err = c.js.UpdateStream(&config)
		require.NoError(t, err)
	}
	allowTTL(bus.Stream)
	conn := c.connect(t, operatorInbox, nil)
	on := c.input()
	on.Settings.NotificationsAllowMsgTTL = true
	c.writes.Take(t)

	report, err := streams.Census(t.Context(), conn, on)
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")

	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, bus.Stream, "", "allow_msg_ttl, which nats-server cannot turn off")
	require.Empty(t, report.Changes)

	allowTTL("KV_" + bus.LegionAgentBucket)
	c.writes.Take(t)
	report, err = streams.Census(t.Context(), conn, on)
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, "KV_"+bus.LegionAgentBucket, "", "allow_msg_ttl, which nats-server cannot turn off")
	require.Empty(t, report.Changes)
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")
}

// Dispatch's Legion state intake's durable, made as the intake makes it (its shape,
// bus.DispatchLegionStateConsumer, with a reply inbox of its own), is declared, so the census is
// clean over it. Control: a census whose declared consumers leave that shape out names the durable.
// It fails when the declared set lacks the shape, or when the intake builds its durable on another.
func TestStreamsCensusKeepsDispatchsLegionStateDurable(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	state := bus.DispatchLegionStateConsumer()
	state.DeliverSubject = natsgo.NewInbox()
	_, err := c.js.AddConsumer(bus.Stream, &state)
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())

	in := c.input()
	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool { return shape.Name == bus.DispatchLegionStateDurable })
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Left, bus.Stream, bus.DispatchLegionStateDurable, "matches no declared consumer")
}

// Dispatch's delivery durable in the fallback form its intake creates while its grant refuses the
// shape's several filters (bus.DispatchDeliveryConsumer with the one filter
// bus.DispatchDeliveryFallbackFilter, and a reply inbox of its own) is declared, so the census is
// clean over it. Control: a census whose declared consumers leave that form out names the durable's
// filter subjects. It fails when the declared set lacks the fallback form, or when the intake's fallback
// takes another filter.
func TestStreamsCensusKeepsTheDeliveryDurablesFallbackForm(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	fallback := bus.DispatchDeliveryConsumer()
	fallback.FilterSubject, fallback.FilterSubjects = bus.DispatchDeliveryFallbackFilter, nil
	fallback.DeliverSubject = natsgo.NewInbox()
	_, err := c.js.AddConsumer(bus.Stream, &fallback)
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())

	in := c.input()
	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool {
		return shape.Name == bus.DispatchDeliveryDurable && slices.Equal(shape.FilterSubjects, []string{bus.DispatchDeliveryFallbackFilter})
	})
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Left, bus.Stream, bus.DispatchDeliveryDurable, "its filter subjects are")
}

// The session listener's retention durable, made as a listener's start makes it
// (bus.RetentionDurableConfig, named bus.RetentionDurable), is declared, so the census is clean over
// it, on a notification stream that runs interest retention, with the events only it keeps: two
// events stored on a subject no other consumer covers are still stored, and still pending on the
// durable, after the census. Control: a census whose declared consumers leave that shape out names
// the durable, and the events stay. It fails when the declared set lacks the shape, or when a listener's start builds the durable on another.
func TestStreamsCensusKeepsTheRetentionDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	for _, name := range []string{bus.ListenerDurable("hub"), c.listenerFresh, sessionConsumer} {
		require.NoError(t, c.js.DeleteConsumer(bus.Stream, name))
	}
	retention := bus.RetentionDurableConfig()
	_, err := c.js.AddConsumer(bus.Stream, &retention)
	require.NoError(t, err)
	info, err := c.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	interest := info.Config
	interest.Retention = natsgo.InterestPolicy
	_, err = c.js.UpdateStream(&interest)
	require.NoError(t, err)
	for range 2 {
		_, err := c.js.Publish("notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.updated", []byte("event"))
		require.NoError(t, err)
	}
	before := testwait.Until(t, "the retention durable to count both events", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo(bus.Stream, bus.RetentionDurable)
		require.NoError(t, err)
		return info, info.NumPending >= 2
	})
	require.Equal(t, uint64(2), before.NumPending, "the retention durable keeps neither event")
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	c.requireConsumerKept(t, bus.Stream, before)
	after, err := c.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, natsgo.InterestPolicy, after.Config.Retention)
	require.Equal(t, uint64(2), after.State.Msgs, "the stream dropped the events the retention durable keeps")

	in := c.input()
	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool { return shape.Name == bus.RetentionDurable })
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Left, bus.Stream, bus.RetentionDurable, "matches no declared consumer")
	c.requireConsumerKept(t, bus.Stream, before)
}

// pullWithAFloor makes name a pull durable of the notification stream with explicit
// acknowledgement and the one filter, stores three events on subject, which filter admits, and
// acknowledges the first, so the durable holds an ack floor, and returns its info.
func (c *census) pullWithAFloor(t *testing.T, name, filter, subject string) *natsgo.ConsumerInfo {
	t.Helper()
	_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy})
	require.NoError(t, err)
	for range 3 {
		_, err := c.js.Publish(subject, []byte("event"))
		require.NoError(t, err)
	}
	sub, err := c.js.PullSubscribe(filter, name, natsgo.Bind(bus.Stream, name))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sub.Unsubscribe()) })
	delivered, err := sub.Fetch(1)
	require.NoError(t, err)
	require.Len(t, delivered, 1)
	require.NoError(t, delivered[0].AckSync())
	info := testwait.Until(t, name+" to count the two events that it has not delivered", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo(bus.Stream, name)
		require.NoError(t, err)
		return info, info.NumPending >= 2
	})
	require.Equal(t, uint64(1), info.AckFloor.Consumer, "%s holds no ack floor", name)
	require.Equal(t, uint64(2), info.NumPending, "%s", name)
	return info
}

// The census is clean over the durables of the notification stream that natsgrant's grants read and
// that no other row here holds, and keeps each one's ack floor, delivery and pending count: the OSS Verify
// runner's ossv-find-builder, the consumer drill's clickhouse-drill and the merge bot's
// merge-bot-runner-events, each a pull consumer with explicit acknowledgement under the filter its
// maker chose; the listener's listener-ci-repairs, under the filter its listener declares;
// proof-frontier-dispatch-EXAMPLE, a pull consumer with explicit acknowledgement and its project's
// one filter; and each of fan-out's readers of the log, as provisioning makes it. Under the
// proof-frontier prefix it names, with why, a durable of any other shape: one
// filtered to another project's events, one with two filters, a push one, and one whose suffix is no
// project key.
func TestStreamsCensusKeepsTheDurablesTheGrantsRead(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	frontier := natsgrant.ProofFrontierDurablePrefix + "EXAMPLE"
	kept := []*natsgo.ConsumerInfo{
		c.pullWithAFloor(t, natsgrant.OSSVFindDurable, "notifications.github.example.>", "notifications.github.example.push"),
		c.pullWithAFloor(t, natsgrant.ConsumerDrillDurable, "notifications.github.drill.>", "notifications.github.drill.push"),
		c.pullWithAFloor(t, bus.DispatchMergeBotRunnerDurable, "notifications.legion.EXAMPLE.mergebot.run.>", "notifications.legion.EXAMPLE.mergebot.run.started"),
		c.pullWithAFloor(t, bus.ListenerCIRepairsDurable, bus.ListenerCIRepairsDurableConfig().FilterSubject, "notifications.github.example-org.example-repo.ci.repair"),
		c.pullWithAFloor(t, frontier, natsgrant.ProofFrontierFilter("EXAMPLE"), "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.updated"),
	}
	readers := topology.FanoutLogReaders()
	_, absent, err := reconcile.ApplyReaders(testwait.Context(t), c.admin, readers)
	require.NoError(t, err)
	require.Empty(t, absent)
	for _, reader := range readers {
		info, err := c.js.ConsumerInfo(reader.Stream, reader.Consumer.Config.Durable)
		require.NoError(t, err)
		kept = append(kept, info)
	}
	differing := map[string]struct {
		config natsgo.ConsumerConfig
		why    string
	}{
		"OTHER":   {natsgo.ConsumerConfig{FilterSubject: natsgrant.ProofFrontierFilter("EXAMPLE")}, "its filter subjects are"},
		"TWO":     {natsgo.ConsumerConfig{FilterSubjects: []string{natsgrant.ProofFrontierFilter("TWO"), "notifications.github.>"}}, "its filter subjects are"},
		"PUSH":    {natsgo.ConsumerConfig{FilterSubject: natsgrant.ProofFrontierFilter("PUSH"), DeliverSubject: natsgo.NewInbox()}, "its deliver subject is"},
		"example": {natsgo.ConsumerConfig{FilterSubject: "notifications.dispatch.issue.example.>"}, "matches no declared consumer"},
	}
	conn := c.connect(t, operatorInbox, nil)
	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())

	for suffix, planted := range differing {
		config := planted.config
		config.Durable, config.AckPolicy = natsgrant.ProofFrontierDurablePrefix+suffix, natsgo.AckExplicitPolicy
		_, err := c.js.AddConsumer(bus.Stream, &config)
		require.NoError(t, err)
	}
	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Len(t, report.Left, len(differing), "%v", report.Lines())
	for suffix, planted := range differing {
		requireFinding(t, report.Left, bus.Stream, natsgrant.ProofFrontierDurablePrefix+suffix, planted.why)
	}
	for _, before := range kept {
		c.requireConsumerKept(t, bus.Stream, before)
	}
}

// The census names a push consumer under the OSS Verify runner's name, with its deliver
// subject: its creator chooses where a push consumer delivers (natsgrant.OSSVFindConsumers), and
// the runner reads a pull durable.
func TestStreamsCensusNamesAPushOSSVFindDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: natsgrant.OSSVFindDurable, FilterSubject: "notifications.github.>", DeliverSubject: natsgo.NewInbox(), AckPolicy: natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	requireFinding(t, report.Left, bus.Stream, natsgrant.OSSVFindDurable, "its deliver subject is")
}

// Behind the auth service, whose grant for the held operator refuses the delete of most protected
// consumers (natsgrant.ProtectedConsumers.Deny), the census names Dispatch's delivery durable in
// another shape and a stray consumer alike, and the hub refuses it no request.
func TestStreamsCensusAsksNothingRefusedBehindTheAuthService(t *testing.T) {
	t.Parallel()
	url, admin := serviceHub(t, "operator/-/*", "operator-token", testnatscallout.Held())
	js, err := admin.JetStream(natsgo.MaxWait(30 * time.Second))
	require.NoError(t, err)
	c := &census{hub: &hub{url: url, admin: admin, js: js}}
	c.makeDeclared(t, streamset.Settings{})
	// The server answers a refused request with an asynchronous error alone, which ends the census's
	// wait for an answer here.
	ctx, refuse := context.WithCancelCause(t.Context())
	defer refuse(nil)
	operator, err := natsgo.Connect(url, natsgo.UserInfo(natscred.ServiceUser, "operator-token"), natsgo.CustomInboxPrefix(operatorInbox), natsgo.Timeout(10*time.Second),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refuse(err) }))
	require.NoError(t, err)
	t.Cleanup(operator.Close)
	planted := []string{"stray", bus.DispatchDeliveryDurable}
	for _, name := range planted {
		_, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, FilterSubject: "notifications.github.>", AckPolicy: natsgo.AckExplicitPolicy})
		require.NoError(t, err)
	}

	report, err := streams.Census(ctx, operator, c.input())
	require.NoError(t, err)
	require.NoError(t, context.Cause(ctx), "the hub refused the census a request")
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	for _, name := range planted {
		requireFinding(t, report.Left, bus.Stream, name, "")
	}
}

// A listener that runs an earlier build still reads its durable, which filters on that build's
// notification subjects (bus.StreamSubjects), so the census does not name such a durable: one on
// this build's whole list, and one on a list without the lanes the stream does not carry. It names a
// listener's durable on any other subject, and one on that list that delivers to no reply inbox.
func TestStreamsCensusKeepsAnEarlierListenersDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	leave := func(machineID, deliver string, filters []string) *natsgo.ConsumerInfo {
		t.Helper()
		config := listenerConsumer(bus.ListenerDurable(machineID))
		config.DeliverSubject, config.FilterSubject, config.FilterSubjects = deliver, "", filters
		_, err := c.js.AddConsumer(bus.Stream, config)
		require.NoError(t, err)
		info, err := c.js.ConsumerInfo(bus.Stream, config.Durable)
		require.NoError(t, err)
		return info
	}
	whole := leave("whole", natsgo.NewInbox(), bus.StreamSubjects())
	fewer := leave("fewer", natsgo.NewInbox(), slices.DeleteFunc(bus.StreamSubjects(), func(subject string) bool { return !slices.Contains(bus.StreamCarriedSubjects(), subject) }))
	other := leave("other", natsgo.NewInbox(), []string{"notifications.agent.>", "notifications.dispatch.issue.PRIV.>"})
	plant := leave("plant", "_INBOX.plant", bus.StreamSubjects())
	in := c.input()
	in.Consumers = streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub", "whole", "fewer", "other", "plant"}})

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Left, bus.Stream, other.Name, "its filter subjects are")
	requireFinding(t, report.Left, bus.Stream, plant.Name, "its filter subjects are")
	require.Len(t, report.Left, 2, "%v", report.Lines())
	for _, before := range []*natsgo.ConsumerInfo{whole, fewer, other, plant} {
		c.requireConsumerKept(t, bus.Stream, before)
	}
}

// Every durable of the notification stream that natsgrant's grants name
// (natsgrant.NotificationDurables) has a declared consumer shape that takes its name, a family's
// through a member, so a hold's census names no durable a grant reads as undeclared; natscallout's
// TestEveryNotificationDurableAGrantNamesIsListed holds every grant to that list.
func TestTheCensusDeclaresEveryDurableTheGrantsName(t *testing.T) {
	t.Parallel()
	members := map[string]string{
		bus.ListenerDurable(""):              bus.ListenerDurable("hub"),
		natsgrant.ProofFrontierDurablePrefix: natsgrant.ProofFrontierDurablePrefix + "EXAMPLE",
	}
	shapes := streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub"}})
	for _, durable := range natsgrant.NotificationDurables() {
		name := durable.Name
		if durable.Family {
			member, ok := members[durable.Name]
			require.True(t, ok, "no member of the family %q is named here to look for: name one", durable.Name)
			name = member
		}
		require.True(t, slices.ContainsFunc(shapes, func(shape streams.ConsumerShape) bool {
			_, takes := shape.For(name)
			return shape.Stream == bus.Stream && takes
		}), "no declared consumer shape takes the durable %s, so a hold's census names it as undeclared", name)
	}
}

// An edge listener's consumers deliver under its machine's own inbox prefix
// (natsgrant.EdgeInboxPrefix, cmd/listener in edge mode), not nats.go's _INBOX: the census names
// neither the durable of listener x, a declared machine, delivering to _INBOX_envoy_edge_x.<nuid>,
// nor a watcher's ordered consumer on a declared bucket delivering there too, and names a watcher
// that delivers under the prefix of a machine the deployment does not declare. Control: a census that
// took only _INBOX.<nuid> for a reply inbox, which names the edge listener's durable and watcher.
func TestStreamsCensusTakesAnEdgeListenersConsumersAsDeclared(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	durable := listenerConsumer(bus.ListenerDurable("x"))
	durable.DeliverSubject = natsgrant.EdgeInboxPrefix("x") + "." + nuid.Next()
	_, err := c.js.AddConsumer(bus.Stream, durable)
	require.NoError(t, err)
	interests := "KV_" + bus.InterestBucket
	watcher := func(machine string) string {
		info, err := c.js.AddConsumer(interests, &natsgo.ConsumerConfig{
			DeliverSubject: natsgrant.EdgeInboxPrefix(machine) + "." + nuid.Next(), AckPolicy: natsgo.AckNonePolicy,
			FilterSubject: "$KV." + bus.InterestBucket + ".>", InactiveThreshold: 5 * time.Minute,
		})
		require.NoError(t, err)
		return info.Name
	}
	watcher("x")
	planted := watcher("y")

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	requireFinding(t, report.Left, interests, planted, "matches no declared consumer")
	require.Len(t, report.Left, 1, "%v", report.Lines())
}

// A census that cannot list every stream is UNKNOWN, exit 2, and names none it saw: under a held
// grant without STREAM.NAMES, as the held lists were before the census needed it, the names never
// agree with the list. A census outside a hold refuses by name.
func TestStreamsCensusThatCannotListIsUnknown(t *testing.T) {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	var withoutNames natsgrant.Permissions
	withoutNames.Subscribe = held.Subscribe
	for _, entry := range held.Publish {
		if entry != "$JS.API.STREAM.NAMES" {
			withoutNames.Publish = append(withoutNames.Publish, entry)
		}
	}
	c := startCensus(t, withoutNames)
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)
	report, err := streams.Census(t.Context(), briefly{conn, 2 * time.Second}, c.input())
	require.NoError(t, err)
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, report.Unknown[0], "$JS.API.STREAM.NAMES")
	require.Empty(t, report.Left, "an UNKNOWN census reported part of its listing")

	in := c.input()
	in.Phase = phase(natsgrant.OperatorPhasePrepare)
	_, err = streams.Census(t.Context(), conn, in)
	require.ErrorIs(t, err, streams.ErrWrongPhase)
}

// The rows of the families that an older release converted, dispatch and daemon/<project key>, which
// no route deletes, are named LEFT: beside them the census reports and exits as it does without them.
func TestStreamsCensusLeavesTheRowsOfRetiredFamilies(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	conn := c.connect(t, operatorInbox, nil)
	without, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Zero(t, without.ExitCode(), "%v", without.Lines())

	in := c.input()
	in.Cutovers = cutoverRows(map[string]string{"session": streams.CutoverDone, "dispatch": streams.CutoverDone, "daemon/PUB": "rolled_back"})
	report, err := streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Len(t, report.Left, 2, "%v", report.Lines())
	require.Equal(t, "daemon/PUB", report.Left[0].Family)
	require.Equal(t, "dispatch", report.Left[1].Family)
	require.Contains(t, report.Lines()[0], "LEFT cutover row daemon/PUB: ")
	require.Contains(t, report.Lines()[1], "LEFT cutover row dispatch: ")
	require.Equal(t, without.Lines(), report.Lines()[2:], "the rows changed the rest of the report")
}

// unreadHub is the hub of a census that must stop before it reads it: every request fails.
type unreadHub struct{}

func (unreadHub) RequestWithContext(_ context.Context, subject string, _ []byte) (*natsgo.Msg, error) {
	return nil, fmt.Errorf("the census sent a request on %s", subject)
}

// A row of a family that this build neither converts nor knows as retired can be a newer build's, for
// something this build cannot judge: the census is UNKNOWN, names the row and says to run a newer
// build, whatever the session row holds, and reads nothing of the hub.
func TestStreamsCensusOverAnUnknownFamilyIsUnknown(t *testing.T) {
	for _, family := range []string{"later", "later/PUB", "daemon", "daemon/", "daemon/pub", "daemon/PUB/v2", "dispatch/PUB"} {
		for _, session := range []string{"rolled_back", streams.CutoverDone} {
			in := pagedCensus()
			in.Cutovers = cutoverRows(map[string]string{"session": session, "dispatch": streams.CutoverDone, family: streams.CutoverDone})
			report, err := streams.Census(t.Context(), unreadHub{}, in)
			require.NoError(t, err, "a row of %q", family)
			require.Equal(t, 2, report.ExitCode(), "a row of %q: %v", family, report.Lines())
			require.Len(t, report.Unknown, 1, "a row of %q: %v", family, report.Lines())
			require.Contains(t, report.Unknown[0], fmt.Sprintf("cutover row %q", family))
			require.Contains(t, report.Unknown[0], "an envoy-infra newer than this one")
		}
	}
}

// The census runs only once the session family's row is done: with no row, or one in another state,
// it is refused, naming the family and what its row holds, whatever rows of retired families are
// done, and reads nothing of the hub. With no reader of the rows it is refused too.
func TestStreamsCensusWaitsForTheSessionFamilysConversion(t *testing.T) {
	for state, says := range map[string]string{"": "session (no row)", "rolled_back": "session (rolled_back)"} {
		rows := map[string]string{"dispatch": streams.CutoverDone, "daemon/PUB": streams.CutoverDone}
		if state != "" {
			rows["session"] = state
		}
		in := pagedCensus()
		in.Cutovers = cutoverRows(rows)
		_, err := streams.Census(t.Context(), unreadHub{}, in)
		require.ErrorIs(t, err, streams.ErrNotConverted, says)
		require.ErrorContains(t, err, says)
	}
	in := pagedCensus()
	in.Cutovers = nil
	_, err := streams.Census(t.Context(), unreadHub{}, in)
	require.ErrorIs(t, err, streams.ErrNotConverted)
	require.ErrorContains(t, err, "no reader of the cutover rows")
}

// Under a hold no creator runs, so a consumer in a declared durable's fresh form, <base>~<nuid>, that
// no selection record names is the orphan of a crashed create: of each program, a listener,
// Dispatch and a daemon, the census names the unrecorded fresh name and not the recorded one.
func TestStreamsCensusNamesAnUnrecordedFreshName(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	daemon := streams.ConsumerShape{
		Stream: bus.Stream, Name: "legion-go-PUB-github", FilterSubjects: []string{"notifications.github.>"}, AckPolicy: natsgo.AckExplicitPolicy,
	}
	create := map[string]func(name string) *natsgo.ConsumerConfig{
		bus.ListenerDurable("hub"): listenerConsumer,
		bus.DispatchDeliveryDurable: func(name string) *natsgo.ConsumerConfig {
			config := bus.DispatchDeliveryConsumer()
			config.Durable = name
			config.DeliverSubject = natsgo.NewInbox()
			return &config
		},
		daemon.Name: func(name string) *natsgo.ConsumerConfig {
			return &natsgo.ConsumerConfig{Durable: name, FilterSubjects: daemon.FilterSubjects, AckPolicy: natsgo.AckExplicitPolicy}
		},
	}
	in := c.input()
	freshNames := []string{c.listenerFresh}
	in.RecordedFreshNames = func(context.Context) ([]string, error) { return freshNames, nil }
	in.Consumers = streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub", "x"}, Daemons: []streams.ConsumerShape{daemon}})
	var unrecorded []string
	for base, config := range create {
		if base != bus.ListenerDurable("hub") {
			kept := base + "~" + nuid.Next()
			_, err := c.js.AddConsumer(bus.Stream, config(kept))
			require.NoError(t, err)
			freshNames = append(freshNames, kept)
		}
		orphan := base + "~" + nuid.Next()
		_, err := c.js.AddConsumer(bus.Stream, config(orphan))
		require.NoError(t, err)
		unrecorded = append(unrecorded, orphan)
	}

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	for _, orphan := range unrecorded {
		requireFinding(t, report.Left, bus.Stream, orphan, "no selection record names")
	}
	require.Len(t, report.Left, len(unrecorded), "the census named a recorded fresh name: %v", report.Lines())
}

// The census reads the recorded fresh names after its barrier on their bucket: a record committed
// just before the barrier, as one the leader had not yet applied after the hold's restart, is read,
// and its durable not named. The probe writes the listener's second fresh name into the records from
// the barrier callback itself, so a census that read the names before its barrier would miss it and
// name that durable as an unrecorded fresh name.
func TestStreamsCensusReadsFreshNamesAfterItsBarrier(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	late := bus.ListenerDurable("hub") + "~" + nuid.Next()
	_, err := c.js.AddConsumer(bus.Stream, listenerConsumer(late))
	require.NoError(t, err)
	records := []string{c.listenerFresh}
	in := c.input()
	barrier := in.Barrier
	in.Barrier = func(ctx context.Context, bucket string) error {
		if bucket == bus.SessionConsumersBucket {
			records = append(records, late)
		}
		return barrier(ctx, bucket)
	}
	in.RecordedFreshNames = func(context.Context) ([]string, error) {
		c.freshAt.Store(c.calls.Add(1))
		return slices.Clone(records), nil
	}

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines(), "the census missed a record written before its barrier")
	require.Less(t, c.barrierAt.Load(), c.freshAt.Load(), "the census read the fresh names before its barrier")
}
