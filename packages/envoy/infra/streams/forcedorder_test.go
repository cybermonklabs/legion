//go:build odatrace

package streams_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The census's barrier on the session consumers' records, forced on the hooked nats-server
// (packages/envoy/scripts/forced-order.sh, which alone builds this file): the row holds the records
// stream's leader at the apply of a session consumer's record (internal/testnats/hooks.go's
// StreamApply) and shows the census's barrier orders its read of the records after that apply. Its
// control is the same schedule with a census that takes no barrier, which reproduces the danger.

const (
	// heldFor is how long the row watches for a read the barrier keeps from happening.
	heldFor = 500 * time.Millisecond
	// reachWithin bounds each step the row waits for once nothing holds it.
	reachWithin = 30 * time.Second
	// recordsStream is the session consumers' records bucket's stream.
	recordsStream = "KV_" + bus.SessionConsumersBucket
	// barrierHoldID is the hold whose id the census's barrier key carries.
	barrierHoldID = "hold1"
	// controlConsumer is the session consumer whose record the control's census misses.
	controlConsumer = "s-ses_control"
)

// forcedCensus is a three-member hub for the census's forced order: the declared streams made, the
// session consumers' records bucket at three copies with its row's configuration, the hook
// installed, and the operator's connection under exactly the held grant, on which the census runs
// and takes its barrier.
type forcedCensus struct {
	*hub
	hooks    *testnats.Hooks
	operator *natsgo.Conn
	records  natsgo.KeyValue
}

func startForcedCensus(t *testing.T) *forcedCensus {
	t.Helper()
	f := &forcedCensus{hub: startHub(t, 3, natsgrant.Operator(natsgrant.OperatorPhaseHeld))}
	f.makeDeclared(t, streamset.Settings{})
	// makeDeclared made the records bucket at one copy; the census's forced order needs three.
	require.NoError(t, f.js.DeleteStream(recordsStream))
	var err error
	f.records, err = f.js.CreateKeyValue(streamset.BucketConfig(bus.SessionConsumersBucket, streamset.Settings{Replicas: 3}))
	require.NoError(t, err)
	f.hooks = testnats.Hook(t)
	f.operator = f.connect(t, operatorInbox, nil)
	return f
}

// sessionShape is the shape of the session consumer name, s-<session id>: a pull consumer of its
// session's notifications, acknowledged one at a time, as census_test.go's sessionConsumer is made.
func sessionShape(name string) streams.ConsumerShape {
	return streams.ConsumerShape{
		Stream: bus.Stream, Name: name, FilterSubjects: []string{"notifications.envoy.agent." + strings.TrimPrefix(name, "s-")},
		AckPolicy: natsgo.AckExplicitPolicy,
	}
}

// addSessionConsumer makes the session consumer name on the notification stream, in its shape.
func (f *forcedCensus) addSessionConsumer(t *testing.T, name string) {
	t.Helper()
	shape := sessionShape(name)
	_, err := f.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, FilterSubjects: shape.FilterSubjects, AckPolicy: shape.AckPolicy})
	require.NoError(t, err)
}

// holdApply arms a hold at the apply of name's record on the member that leads the records stream
// now, before the record is written.
func (f *forcedCensus) holdApply(t *testing.T, name string) *testnats.Hold {
	t.Helper()
	f.awaitLeader(t, recordsStream, "")
	info, err := f.js.StreamInfo(recordsStream)
	require.NoError(t, err)
	require.NotNil(t, info.Cluster, "stream %s has no cluster info", recordsStream)
	leader := f.cluster.Member(info.Cluster.Leader)
	require.GreaterOrEqual(t, leader, 0, "stream %s's leader %q", recordsStream, info.Cluster.Leader)
	return f.hooks.Hold(testnats.StreamApply, testnats.OnServer(f.cluster.Servers[leader]),
		testnats.Stream(recordsStream), testnats.Subject("$KV."+bus.SessionConsumersBucket+"."+name))
}

// record writes name's record, its shape, into the records bucket as the admin, on a goroutine of
// its own, and hands back the write's acknowledgement, which the row does not wait for.
func (f *forcedCensus) record(t *testing.T, name string) <-chan error {
	t.Helper()
	value := mustJSON(t, sessionShape(name))
	written := make(chan error, 1)
	go func() {
		_, err := f.records.Put(name, value)
		written <- err
	}()
	return written
}

// stillHeld fails t when written, the write of a record whose apply the row holds, was answered:
// the stream's leader acknowledges a write only once it has applied it, so an answer means the
// held member is not the stream's leader.
func stillHeld(t *testing.T, written <-chan error, what string) {
	t.Helper()
	select {
	case err := <-written:
		t.Fatalf("%s: the record's write was answered (%v) while its apply was held, so the held member does not lead %s", what, err, recordsStream)
	default:
	}
}

// censusRun is one census on a goroutine of its own: what its read of the records answered, sent
// when the read ends, and its report.
type censusRun struct {
	read chan []streams.ConsumerShape
	done chan censusResult
}

type censusResult struct {
	report streams.Report
	err    error
}

// census starts the census on the operator's connection, held, every family converted, with the
// declared consumers and the session consumers the records bucket holds (recordedSessionConsumers).
// With barrier it takes holdrecord.Barrier on the records' bucket before it reads, as the writer
// hold's census does; without it, the control, it takes none.
func (f *forcedCensus) census(t *testing.T, barrier bool) censusRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*reachWithin)
	t.Cleanup(cancel)
	js, err := jetstream.New(f.operator)
	require.NoError(t, err)
	run := censusRun{read: make(chan []streams.ConsumerShape, 1), done: make(chan censusResult, 1)}
	in := streams.CensusInput{
		Phase:    phase(natsgrant.OperatorPhaseHeld),
		Families: []string{"session", "dispatch"},
		Cutovers: func(context.Context) (map[string]string, error) {
			return map[string]string{"session": streams.CutoverDone, "dispatch": streams.CutoverDone}, nil
		},
		Barrier: func(ctx context.Context, bucket string) error {
			if !barrier {
				return nil
			}
			return holdrecord.Barrier(ctx, js, bucket, barrierHoldID)
		},
		MetaBarrier: func(ctx context.Context, listing func(context.Context) error) error { return listing(ctx) },
		Consumers:   streams.DeclaredConsumers(streams.ConsumerSet{}),
		RecordedSessionConsumers: func(ctx context.Context) ([]streams.ConsumerShape, error) {
			shapes, err := recordedSessionConsumers(ctx, f.operator)
			run.read <- shapes
			return shapes, err
		},
		RecordedFreshNames: func(context.Context) (map[string][]string, map[string]string, error) {
			return nil, nil, nil
		},
	}
	go func() {
		report, err := streams.Census(ctx, f.operator, in)
		run.done <- censusResult{report, err}
	}()
	return run
}

// ended waits for the census to end, within reachWithin, and returns its report and the names its
// read of the records answered. A census that ended without reading them fails t.
func (run censusRun) ended(t *testing.T, what string) (streams.Report, []string) {
	t.Helper()
	var result censusResult
	select {
	case result = <-run.done:
	case <-time.After(reachWithin):
		t.Fatalf("%s did not end within %s", what, reachWithin)
	}
	require.NoError(t, result.err, what)
	select {
	case shapes := <-run.read:
		return result.report, recordedNames(shapes)
	default:
		t.Fatalf("%s ended without reading the records: %v", what, result.report.Lines())
		return streams.Report{}, nil
	}
}

// unread fails t when the census reads the records, or ends, within within: the row's census,
// whose record's apply the leader holds, does neither until the hold is released.
func (run censusRun) unread(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case shapes := <-run.read:
		t.Fatalf("the census read the records (%v) while the leader's apply of %s's record was held", recordedNames(shapes), sessionConsumer)
	case result := <-run.done:
		t.Fatalf("the census ended while the leader's apply of %s's record was held: %v, %v", sessionConsumer, result.report.Lines(), result.err)
	case <-time.After(within):
	}
}

// consumers are the notification stream's consumer names, as the admin lists them.
func (f *forcedCensus) consumers() []string {
	var names []string
	for name := range f.js.ConsumerNames(bus.Stream) {
		names = append(names, name)
	}
	return names
}

// recordedSessionConsumers reads the session consumers KV_envoy_session_consumers records on conn:
// every stored message of the bucket's keys, one by one with STREAM.MSG.GET, which only the stream's
// leader answers (nats-server jetstream_api.go), the last record of each key decoded as its
// consumer's shape, the bucket's system keys (a key holding a '.', as hold.barrier) skipped.
func recordedSessionConsumers(ctx context.Context, conn *natsgo.Conn) ([]streams.ConsumerShape, error) {
	prefix := "$KV." + bus.SessionConsumersBucket + "."
	last := map[string]streams.ConsumerShape{}
	for seq := uint64(1); ; seq++ {
		request, err := json.Marshal(map[string]any{"seq": seq, "next_by_subj": prefix + ">"})
		if err != nil {
			return nil, err
		}
		reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+recordsStream, request)
		if err != nil {
			return nil, fmt.Errorf("STREAM.MSG.GET from sequence %d: %w", seq, err)
		}
		var answer struct {
			Message *struct {
				Subject string `json:"subject"`
				Seq     uint64 `json:"seq"`
				Data    []byte `json:"data"`
			} `json:"message"`
			Error *struct {
				Code        int    `json:"code"`
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			return nil, fmt.Errorf("decode the STREAM.MSG.GET answer %q: %w", reply.Data, err)
		}
		switch {
		case answer.Error != nil && answer.Error.Code == 404:
			shapes := make([]streams.ConsumerShape, 0, len(last))
			for _, key := range slices.Sorted(maps.Keys(last)) {
				shapes = append(shapes, last[key])
			}
			return shapes, nil
		case answer.Error != nil:
			return nil, fmt.Errorf("STREAM.MSG.GET from sequence %d: %d %s", seq, answer.Error.Code, answer.Error.Description)
		case answer.Message == nil:
			return nil, fmt.Errorf("STREAM.MSG.GET from sequence %d answered no message and no error", seq)
		}
		seq = answer.Message.Seq
		key := strings.TrimPrefix(answer.Message.Subject, prefix)
		if strings.Contains(key, ".") {
			continue
		}
		var shape streams.ConsumerShape
		if err := json.Unmarshal(answer.Message.Data, &shape); err != nil {
			return nil, fmt.Errorf("the record of %s: %w", key, err)
		}
		last[key] = shape
	}
}

// recordedNames are the names of shapes.
func recordedNames(shapes []streams.ConsumerShape) []string {
	names := make([]string, len(shapes))
	for i, shape := range shapes {
		names[i] = shape.Name
	}
	return names
}

// TestForcedOrderCensusBarrier shows the census takes holdrecord.Barrier on the session consumers'
// records bucket before it reads it: a session consumer's record committed in
// KV_envoy_session_consumers, whose apply the stream's leader holds (stream.apply) within one term,
// is read, and its consumer survives. The barrier's acknowledgement comes only after the leader has
// applied every earlier entry, the held one included, and the read, STREAM.MSG.GET, only the leader
// answers. The order: (1) the record is written without waiting for its acknowledgement; (2) the
// hold is reached at the leader; (3) the census starts on a goroutine of its own, since its barrier
// queues behind the held apply; (4) the census has sent its barrier and has not read the bucket;
// (5) the hold is released; (6) the census ends clean, and the consumer survives. Control, run
// first: a census that takes no barrier, run between (2) and (5), reads the bucket while the apply
// is held, misses the record and removes the recorded consumer, naming it. It fails when the census
// reads the records before its barrier on their bucket is acknowledged, or takes none.
func TestForcedOrderCensusBarrier(t *testing.T) {
	f := startForcedCensus(t)

	f.addSessionConsumer(t, controlConsumer)
	hold := f.holdApply(t, controlConsumer)
	written := f.record(t, controlConsumer)
	t.Logf("control: held %s", hold.Reached(t))
	report, recorded := f.census(t, false).ended(t, "control: the census with no barrier")
	t.Logf("control: the census with no barrier, the leader's apply of %s's record held, read %v and reported %v",
		controlConsumer, recorded, report.Lines())
	stillHeld(t, written, "control")
	require.NotContains(t, recorded, controlConsumer, "control: the census with no barrier read the record whose apply the leader held")
	requireConsumerFailure(t, report, bus.Stream, controlConsumer, "matches no declared consumer")
	require.NotContains(t, f.consumers(), controlConsumer, "control: the census with no barrier kept the recorded consumer")
	hold.Release()
	acknowledged(t, written, "control: the record's write")

	f.addSessionConsumer(t, sessionConsumer)
	hold = f.holdApply(t, sessionConsumer)
	written = f.record(t, sessionConsumer)
	t.Logf("held %s", hold.Reached(t))
	run := f.census(t, true)
	barrier := []testnats.Match{testnats.Subject("$KV." + bus.SessionConsumersBucket + ".hold.barrier")}
	sentBy := time.Now().Add(reachWithin)
	for len(f.hooks.Events(testnats.ClientPublish, barrier...)) == 0 {
		require.True(t, time.Now().Before(sentBy), "the census sent no barrier within %s", reachWithin)
		run.unread(t, 10*time.Millisecond)
	}
	t.Logf("the census sent its barrier: %s", f.hooks.Events(testnats.ClientPublish, barrier...)[0])
	run.unread(t, heldFor)
	stillHeld(t, written, "the row")
	hold.Release()
	report, recorded = run.ended(t, "the census behind its barrier")
	t.Logf("the census behind its barrier read %v and reported %v", recorded, report.Lines())
	require.Contains(t, recorded, sessionConsumer, "the census's read after its barrier missed the record")
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, f.consumers(), sessionConsumer, "the census removed the recorded consumer")
	acknowledged(t, written, "the record's write")
}

// acknowledged fails t unless written, a record's write, answers nil within reachWithin.
func acknowledged(t *testing.T, written <-chan error, what string) {
	t.Helper()
	select {
	case err := <-written:
		require.NoError(t, err, what)
	case <-time.After(reachWithin):
		t.Fatalf("%s was not answered within %s", what, reachWithin)
	}
}
