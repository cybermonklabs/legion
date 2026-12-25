package streams_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	contextStream   = "KV_" + native.ContextRecordsBucket
	contextConsumer = "envoy_context_heads_1"
	contextInfo     = "$JS.API.CONSUMER.INFO." + contextStream + "." + contextConsumer
)

// drainGrant is barrierGrant with the two calls of a drain that the held grant does not hold yet: the
// sync record's put and the info of the source's epoch consumer.
func drainGrant() natsgrant.Permissions {
	held := barrierGrant()
	held.Publish = append(held.Publish, native.ContextSyncKeySubject, contextInfo)
	return held
}

func headTransforms() []jetstream.SubjectTransformConfig {
	return []jetstream.SubjectTransformConfig{
		{Source: "$KV." + native.ContextRecordsBucket + ".h.*.*", Destination: "notifications.envoy.context.{{wildcard(1)}}.{{wildcard(2)}}"},
		{Source: native.ContextSyncKeySubject, Destination: native.ContextSyncSubject},
	}
}

func contextSource() *jetstream.StreamSource {
	return &jetstream.StreamSource{
		Name: contextStream, SubjectTransforms: headTransforms(),
		Consumer: &jetstream.StreamConsumerSource{Name: contextConsumer, DeliverSubject: "envoy.context.heads.1"},
	}
}

// sourcedHub is a lowerHub whose notification stream takes the context source, through the admin's
// js.
type sourcedHub struct {
	*lowerHub
	js jetstream.JetStream
}

func startSourcedHub(t *testing.T, grant natsgrant.Permissions, sources ...*jetstream.StreamSource) *sourcedHub {
	t.Helper()
	l := startLowerHub(t, grant)
	js, err := jetstream.New(l.admin)
	require.NoError(t, err)
	_, err = js.CreateKeyValue(l.ctx, jetstream.KeyValueConfig{Bucket: native.ContextRecordsBucket, Storage: jetstream.FileStorage})
	require.NoError(t, err)
	filters := []string{headTransforms()[0].Source, headTransforms()[1].Source}
	_, err = js.CreatePushConsumer(l.ctx, contextStream, jetstream.ConsumerConfig{
		Durable: contextConsumer, DeliverSubject: "envoy.context.heads.1", FilterSubjects: filters,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: 1,
		AckPolicy: jetstream.AckFlowControlPolicy, FlowControl: true, IdleHeartbeat: time.Second, MaxAckPending: 1024, MaxDeliver: -1,
	})
	require.NoError(t, err)
	s := &sourcedHub{lowerHub: l, js: js}
	if len(sources) == 0 {
		sources = []*jetstream.StreamSource{contextSource()}
	}
	s.setSources(t, sources...)
	return s
}

func (s *sourcedHub) setSources(t *testing.T, sources ...*jetstream.StreamSource) {
	t.Helper()
	stream, err := s.js.Stream(s.ctx, bus.Stream)
	require.NoError(t, err)
	config := stream.CachedInfo().Config
	config.Sources = sources
	_, err = s.js.UpdateStream(s.ctx, config)
	require.NoError(t, err)
	s.writes.Take(t)
}

func (s *sourcedHub) sources(t *testing.T) []*jetstream.StreamSource {
	t.Helper()
	stream, err := s.js.Stream(s.ctx, bus.Stream)
	require.NoError(t, err)
	return stream.CachedInfo().Config.Sources
}

// queueHeads stops the source's consumer, as a source that is behind leaves its heads waiting, and
// puts n heads of size bytes in the bucket.
func (s *sourcedHub) queueHeads(t *testing.T, n, size int) {
	t.Helper()
	paused, err := s.js.PauseConsumer(s.ctx, contextStream, contextConsumer, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.True(t, paused.Paused)
	for i := range n {
		_, err := s.js.Publish(s.ctx, fmt.Sprintf("$KV.%s.h.session.context%d", native.ContextRecordsBucket, i), make([]byte, size))
		require.NoError(t, err)
	}
}

// onSync runs act on each sync record a run puts, before its copy can land.
func (s *sourcedHub) onSync(t *testing.T, act func(record *natsgo.Msg)) {
	t.Helper()
	_, err := s.admin.Subscribe(native.ContextSyncKeySubject, act)
	require.NoError(t, err)
	require.NoError(t, s.admin.Flush())
}

func (s *sourcedHub) resumeOnSync(t *testing.T) {
	t.Helper()
	s.onSync(t, func(*natsgo.Msg) {
		if _, err := s.js.ResumeConsumer(s.ctx, contextStream, contextConsumer); err != nil {
			t.Errorf("resume the source's consumer: %v", err)
		}
	})
}

func (s *sourcedHub) heads(t *testing.T) uint64 {
	t.Helper()
	info, err := s.lowerHub.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: native.ContextPrefix + "*.*"})
	require.NoError(t, err)
	var heads uint64
	for _, count := range info.State.Subjects {
		heads += count
	}
	return heads
}

func byteRow(t *testing.T, limit int64) func(row *topology.Store) {
	t.Helper()
	return func(row *topology.Store) { row.Stream.MaxBytes = limit }
}

// The context source stores into the notification stream with no client, so a hold stops none of its
// copies: lower first puts a sync record in the source's bucket and waits for its copy, so the heads
// that were waiting have landed before it reads what the stream stores. A limit that holds all but
// those heads is refused, and one that holds them too is set, with the source as it was. The drain is
// before the hold's barrier, whose sequence is the reading's floor.
//
// Controls: a lower with no drain, whose reading misses the heads; one that puts its barrier before
// the drain; one that sends the row's sources.
func TestStreamsLowerDrainsTheContextSourceBeforeItReads(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	before := s.info(t, bus.Stream).State
	const heads, size = 3, 8 << 10
	s.queueHeads(t, heads, size)
	s.resumeOnSync(t)
	reserve, _ := streams.BarrierReserve(bus.Stream, 1)
	// Room for the sync record's copy, the run's barrier and the reserve, and for no head.
	short := int64(before.Bytes + reserve + size)

	result, err := streams.Lower(s.ctx, s.conn, s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, short))))
	require.ErrorIs(t, err, streams.ErrLowerRefused, "a limit below the heads that were waiting")
	require.ErrorContains(t, err, bus.Stream+": max_bytes")
	require.Empty(t, s.writes.Take(t))
	require.EqualValues(t, heads, s.heads(t))
	reading := result.Readings[0]
	require.Equal(t, before.Msgs+heads+2, reading.Msgs, "the reading holds the heads, the sync record's copy and the barrier")
	require.Equal(t, contextConsumer, result.Drain.Consumer)
	require.Greater(t, reading.Floor, result.Drain.CopySeq)
	require.Greater(t, result.Drain.CopySeq, before.LastSeq+heads-1)
	consumer, err := s.js.PushConsumer(s.ctx, contextStream, contextConsumer)
	require.NoError(t, err)
	require.GreaterOrEqual(t, consumer.CachedInfo().AckFloor.Stream, result.Drain.SyncSeq)

	sources := s.sources(t)
	fits := int64(s.info(t, bus.Stream).State.Bytes+reserve) + size
	result, err = streams.Lower(s.ctx, s.conn, s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, fits))))
	require.NoError(t, err)
	require.Equal(t, []string{"max_bytes"}, result.Readings[0].Lowered)
	require.EqualValues(t, fits, s.info(t, bus.Stream).Config.MaxBytes)
	require.Equal(t, sources, s.sources(t))
	require.EqualValues(t, heads, s.heads(t))
}

// A message size limit takes no reading, and is drained for all the same: a head above it that waits
// in the source would never land once the limit stands.
//
// Control: a drain only where a reading is taken.
func TestStreamsLowerDrainsBeforeAMessageSizeLimit(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	s.queueHeads(t, 2, 8<<10)
	s.resumeOnSync(t)
	sized := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxMsgSize = 4 << 10 })
	result, err := streams.Lower(s.ctx, s.conn, s.input(t, &memoryLedger{}, sized))
	require.NoError(t, err)
	require.Equal(t, []string{"max_msg_size"}, result.Readings[0].Lowered)
	require.Empty(t, s.barriers)
	require.EqualValues(t, 2, s.heads(t), "a waiting head did not land before the limit")
}

// Only the source's own flow control moves its consumer's acknowledgement floor, so a drain ends on
// that floor: a message on the sync subject, even one of the record's own value that another client
// published, ends none. A drain that does not end within its wait lowers nothing, puts no barrier and
// names the consumer, its floor and the record.
//
// Control: a drain that waits for the copy alone.
func TestStreamsLowerCountsNoCopyBelowTheSourcesFloor(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	s.queueHeads(t, 1, 1<<10)
	s.onSync(t, func(record *natsgo.Msg) {
		if err := s.admin.Publish(native.ContextSyncSubject, record.Data); err != nil {
			t.Errorf("plant a copy: %v", err)
		}
	})
	in := s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, 1<<20)))
	in.DrainWithin = 2 * time.Second
	result, err := streams.Lower(s.ctx, s.conn, in)
	require.ErrorContains(t, err, contextConsumer)
	require.ErrorContains(t, err, "acknowledges up to 0, below the sync record at 2")
	require.NotErrorIs(t, err, streams.ErrLowerRefused)
	require.Empty(t, s.barriers)
	require.Empty(t, s.writes.Take(t))
	require.True(t, result.Drain.Sent)
	require.EqualValues(t, 2, result.Drain.SyncSeq)
	planted, err := s.lowerHub.js.GetLastMsg(bus.Stream, native.ContextSyncSubject)
	require.NoError(t, err, "setup: no planted copy was stored")
	require.NotEmpty(t, planted.Data)
}

// The held grant holds neither call of a drain yet, so on a hub with the context source every lower
// of the notification stream's limits ends at the drain, naming the call, with nothing changed: no
// sync record, no barrier and no store update.
//
// Control: a lower that goes on past a drain that failed.
func TestStreamsLowerEndsAtADrainTheGrantRefuses(t *testing.T) {
	withoutSync := drainGrant()
	withoutSync.Publish = slices.DeleteFunc(withoutSync.Publish, func(subject string) bool { return subject == native.ContextSyncKeySubject })
	for _, c := range []struct {
		name, refused string
		grant         natsgrant.Permissions
	}{
		{"today's held grant", contextInfo, barrierGrant()},
		{"no put of the sync record", native.ContextSyncKeySubject, withoutSync},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := startSourcedHub(t, c.grant)
			ctx := s.untilRefused(t, c.refused)
			_, err := streams.Lower(ctx, s.conn, s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, 1<<20))))
			require.ErrorContains(t, err, contextStream)
			require.NotErrorIs(t, err, streams.ErrLowerRefused)
			require.Empty(t, s.barriers)
			require.Empty(t, s.writes.Take(t))
			require.Zero(t, s.info(t, contextStream).State.Msgs)
		})
	}
}

// lower drains nothing where there is nothing to drain, and says why: a notification stream with no
// source, and a run that lowers no limit of it. The first reads nothing of the source's bucket, which
// the hub does not hold.
//
// Control: a drain on every run.
func TestStreamsLowerSaysWhyItDrainedNothing(t *testing.T) {
	l := startLowerHub(t, barrierGrant())
	result, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, 1<<20))))
	require.NoError(t, err)
	require.Equal(t, streams.Drain{Skipped: "ENVOY_NOTIFICATIONS has no context source"}, result.Drain)

	s := startSourcedHub(t, barrierGrant())
	bucket := declaredWith(t, lowerStore, func(row *topology.Store) { row.Bucket.MaxBytes = 1 << 20 })
	held := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxBytes = s.info(t, bus.Stream).Config.MaxBytes })
	for _, declared := range [][]string{{lowerStore}, {lowerStore, bus.Stream}} {
		in := s.input(t, &memoryLedger{}, bucket)
		if slices.Contains(declared, bus.Stream) {
			in.Declared = append(in.Declared, held)
		}
		result, err := streams.Lower(s.ctx, s.conn, in)
		require.NoError(t, err, "%v", declared)
		require.Equal(t, streams.Drain{Skipped: "no byte, message or message size limit of ENVOY_NOTIFICATIONS is lowered"}, result.Drain, "%v", declared)
	}
}

// The drain covers the context source as its contract states it and no other, so a byte limit of a
// stream with any other source is refused before a sync record is put: another origin, a source with
// no epoch consumer or with another's name, one with other transforms or through another account, and
// a second source beside it.
//
// Control: a drain of any source of the context bucket.
func TestStreamsLowerRefusesASourceItCannotDrain(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	changed := func(change func(*jetstream.StreamSource)) *jetstream.StreamSource {
		source := contextSource()
		change(source)
		return source
	}
	for _, c := range []struct {
		name    string
		sources []*jetstream.StreamSource
	}{
		{"another origin", []*jetstream.StreamSource{changed(func(s *jetstream.StreamSource) { s.Name = topology.CICopiesStream })}},
		{"no epoch consumer", []*jetstream.StreamSource{changed(func(s *jetstream.StreamSource) { s.Consumer = nil })}},
		{"a consumer of no epoch", []*jetstream.StreamSource{changed(func(s *jetstream.StreamSource) { s.Consumer.Name = "envoy_context_heads_01" })}},
		{"no sync transform", []*jetstream.StreamSource{changed(func(s *jetstream.StreamSource) { s.SubjectTransforms = s.SubjectTransforms[:1] })}},
		{"another destination", []*jetstream.StreamSource{changed(func(s *jetstream.StreamSource) {
			s.SubjectTransforms[0].Destination = "notifications.team.{{wildcard(1)}}.{{wildcard(2)}}"
		})}},
		{"another account", []*jetstream.StreamSource{changed(func(s *jetstream.StreamSource) {
			s.External = &jetstream.ExternalStream{APIPrefix: "$JS.other.API", DeliverPrefix: "other.deliver"}
		})}},
		{"a second source", []*jetstream.StreamSource{contextSource(), {Name: topology.CICopiesStream, FilterSubject: "nothing.>"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s.setSources(t, c.sources...)
			result, err := streams.Lower(s.ctx, s.conn, s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, 1<<20))))
			require.ErrorIs(t, err, streams.ErrLowerRefused)
			require.ErrorContains(t, err, "sources "+fmt.Sprintf("%q", c.sources[0].Name))
			require.False(t, result.Drain.Sent)
			require.Empty(t, s.barriers)
			require.Empty(t, s.writes.Take(t))
		})
	}
	require.Zero(t, s.info(t, contextStream).State.Msgs)
}

// A reading at the barrier that shows a context source the run did not drain, as after a first answer
// from a server behind the source's attach, counts for nothing: the run stops and lowers nothing.
//
// Control: a lower that takes that reading.
func TestStreamsLowerStopsAtASourceItDidNotDrain(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	s.setSources(t)
	in := s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, 1<<20)))
	put := in.Barrier
	in.Barrier = func(ctx context.Context, stream string) (uint64, error) {
		s.setSources(t, contextSource())
		return put(ctx, stream)
	}
	result, err := streams.Lower(s.ctx, s.conn, in)
	require.ErrorContains(t, err, bus.Stream+"'s source changed during the run")
	require.NotErrorIs(t, err, streams.ErrLowerRefused)
	require.NotEmpty(t, result.Drain.Skipped)
	require.Empty(t, s.writes.Take(t))
}

// A source whose epoch consumer the hub lacks, or that filters or acknowledges in another way, moves
// no floor that shows its heads landed, so the drain ends before it puts a sync record.
//
// Control: a drain that reads the consumer only after its put.
func TestStreamsLowerDrainsOnlyThroughTheDeclaredConsumer(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	replace := func(change func(*jetstream.ConsumerConfig)) {
		t.Helper()
		require.NoError(t, s.js.DeleteConsumer(s.ctx, contextStream, contextConsumer))
		if change == nil {
			return
		}
		config := jetstream.ConsumerConfig{
			Durable: contextConsumer, DeliverSubject: "envoy.context.heads.1", FilterSubjects: []string{headTransforms()[0].Source, headTransforms()[1].Source},
			AckPolicy: jetstream.AckFlowControlPolicy, FlowControl: true, IdleHeartbeat: time.Second, MaxAckPending: 1024, MaxDeliver: -1,
		}
		change(&config)
		_, err := s.js.CreatePushConsumer(s.ctx, contextStream, config)
		require.NoError(t, err)
	}
	for _, c := range []struct {
		name, want string
		change     func(*jetstream.ConsumerConfig)
	}{
		{"the sync records alone", "filters", func(c *jetstream.ConsumerConfig) { c.FilterSubjects = c.FilterSubjects[1:] }},
		{"an acknowledgement of each delivery", "acknowledges by", func(c *jetstream.ConsumerConfig) { c.AckPolicy = jetstream.AckExplicitPolicy }},
		{"no consumer", "no consumer " + contextConsumer, nil},
	} {
		replace(c.change)
		result, err := streams.Lower(s.ctx, s.conn, s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, 1<<20))))
		require.ErrorContains(t, err, c.want, c.name)
		require.False(t, result.Drain.Sent, c.name)
		require.Empty(t, s.writes.Take(t), c.name)
		if c.change == nil {
			break
		}
	}
	require.Zero(t, s.info(t, contextStream).State.Msgs)
}
