package streams_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The stores the lower tests lower: a bucket the held grant holds the barrier key's put for, and
// the notification stream.
const (
	lowerBucket = bus.InterestBucket
	lowerStore  = "KV_" + lowerBucket
)

// barrierGrant is the held operator's grant with the put of the hold's barrier on ENVOY_NOTIFICATIONS,
// which the held grant does not hold yet.
func barrierGrant() natsgrant.Permissions {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	held.Publish = append(slices.Clone(held.Publish), topology.NotificationsBarrier)
	return held
}

// memoryLedger is a limit ledger in memory: a run's own hold's.
type memoryLedger struct {
	limits map[string]holdrecord.StoreLimits
	// intends is called with each intent before it is recorded.
	intends func(map[string]holdrecord.Limits)
}

func (l *memoryLedger) Limits(context.Context) (map[string]holdrecord.StoreLimits, error) {
	return l.limits, nil
}

func (l *memoryLedger) Intend(_ context.Context, limits map[string]holdrecord.Limits) error {
	if l.intends != nil {
		l.intends(limits)
	}
	for store, intended := range limits {
		l.set(store, holdrecord.StoreLimits{Applied: l.limits[store].Applied, Intended: &intended})
	}
	return nil
}

func (l *memoryLedger) Applied(_ context.Context, limits map[string]holdrecord.Limits) error {
	for store, applied := range limits {
		l.set(store, holdrecord.StoreLimits{Applied: &applied})
	}
	return nil
}

func (l *memoryLedger) set(store string, limits holdrecord.StoreLimits) {
	if l.limits == nil {
		l.limits = map[string]holdrecord.StoreLimits{}
	}
	l.limits[store] = limits
}

// asDeclared is a ledger whose hold confirmed each stream of declared at its declared limits, so an
// update to them lowers nothing.
func asDeclared(declared []streamset.Stream) *memoryLedger {
	ledger := &memoryLedger{}
	for _, stream := range declared {
		limits := streams.DeclaredLimits(stream)
		ledger.set(stream.Name, holdrecord.StoreLimits{Applied: &limits})
	}
	return ledger
}

// heldInput is an update of declared in a held row, whose hold's ledger is asDeclared, under the held
// operator's grant.
func heldInput(declared []streamset.Stream) streams.UpdateInput {
	return streams.UpdateInput{Declared: declared, Phase: phase(natsgrant.OperatorPhaseHeld), Ledger: asDeclared(declared),
		Publishes: publishes(natsgrant.Operator(natsgrant.OperatorPhaseHeld))}
}

// publishes reports whether grant's publish list holds subject.
func publishes(grant natsgrant.Permissions) func(string) bool {
	return func(subject string) bool {
		return slices.ContainsFunc(grant.Publish, func(entry string) bool { return bus.SubjectContains(entry, subject) })
	}
}

func heldUpdate(ctx context.Context, conn *natsgo.Conn, declared []streamset.Stream) (streams.Report, error) {
	return streams.Update(ctx, conn, heldInput(declared))
}

// declaredWith is the declared stream name at one copy, its max_msg_size resolved where the table
// owes it, with change made to its row.
func declaredWith(t *testing.T, name string, change func(row *topology.Store)) streamset.Stream {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() != name {
			continue
		}
		if row.Stream != nil {
			stream := *row.Stream
			row.Stream = &stream
		}
		if row.Bucket != nil {
			bucket := *row.Bucket
			row.Bucket = &bucket
		}
		row.MaxMsgSizeOwed = nil
		change(&row)
		return streamset.DeclaredFrom([]topology.Store{row}, streamset.Settings{Replicas: 1})[0]
	}
	t.Fatalf("the topology table declares no %s", name)
	return streamset.Stream{}
}

// lowerHub is a lone server that holds every declared store a fixture makes, with sixteen entries of
// one KiB in lowerBucket and sixteen messages of one KiB on the notification stream.
type lowerHub struct {
	*hub
	conn *natsgo.Conn
	ctx  context.Context
	// barriers are the streams a run put the hold's barrier on.
	barriers []string
}

func startLowerHub(t *testing.T, grant natsgrant.Permissions) *lowerHub {
	t.Helper()
	h := startHub(t, 1, grant)
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	payload := make([]byte, 1<<10)
	for index := range 16 {
		_, err := h.js.Publish(fmt.Sprintf("$KV.%s.entry%d", lowerBucket, index), payload)
		require.NoError(t, err)
		_, err = h.js.Publish("notifications.team.bytes", payload)
		require.NoError(t, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	h.writes.Take(t)
	return &lowerHub{hub: h, conn: h.connect(t, operatorInbox, nil), ctx: ctx}
}

// untilRefused is l's context, ended once the hub refuses l's connection a publish on subject, which
// the hub answers on the connection alone, so the request itself would wait its whole time out.
func (l *lowerHub) untilRefused(t *testing.T, subject string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(l.ctx)
	t.Cleanup(cancel)
	refusals := make(chan error, 8)
	l.conn = l.connect(t, operatorInbox, refusals)
	go func() {
		for {
			select {
			case err := <-refusals:
				if strings.Contains(err.Error(), `"`+subject+`"`) {
					cancel()
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return ctx
}

func (l *lowerHub) info(t *testing.T, store string) *natsgo.StreamInfo {
	t.Helper()
	info, err := l.js.StreamInfo(store)
	require.NoError(t, err, "read %s", store)
	return info
}

// change updates store as the hub's admin, and takes that update from the write watch.
func (l *lowerHub) change(t *testing.T, store string, change func(*natsgo.StreamConfig)) {
	t.Helper()
	config := l.info(t, store).Config
	change(&config)
	_, err := l.js.UpdateStream(&config)
	require.NoError(t, err, "change %s", store)
	l.writes.Take(t)
}

// input is a run of lower over declared as the held operator: its barriers are the hold's own.
func (l *lowerHub) input(t *testing.T, ledger streams.Ledger, declared ...streamset.Stream) streams.LowerInput {
	t.Helper()
	js, err := jetstream.New(l.conn)
	require.NoError(t, err)
	l.barriers = nil
	return streams.LowerInput{
		Declared: declared, Phase: phase(natsgrant.OperatorPhaseHeld), Ledger: ledger, DrainWithin: 15 * time.Second,
		HasBarrier: func(stream string) bool { return stream == lowerStore || stream == bus.Stream },
		Barrier: func(ctx context.Context, stream string) (uint64, error) {
			l.barriers = append(l.barriers, stream)
			return holdrecord.StreamBarrier(ctx, js, stream, nuid.Next())
		},
		Publishes: func(subject string) bool {
			return slices.ContainsFunc(barrierGrant().Publish, func(entry string) bool { return bus.SubjectContains(entry, subject) })
		},
	}
}

// A lowered byte or message limit must hold what the store stores with the reserve for later hold
// barriers, from a finite limit and from none alike, since no limit is above every finite one: lower
// sets one that holds exactly that, and refuses one a barrier short of it and one below what is
// stored, naming the store, the limit, what it measured, the reserve and the excess, with no store
// update. It lowers none of the stores while it refuses one of them.
//
// Controls: a lower that updates each store as it checks it; one that reads 0 as the smallest limit.
func TestStreamsLowerRefusesALimitBelowWhatIsStored(t *testing.T) {
	l := startLowerHub(t, barrierGrant())
	reserveBytes, reserveMsgs := streams.BarrierReserve(lowerStore, 1)
	record := reserveBytes / reserveMsgs
	require.EqualValues(t, 2, reserveMsgs, "a one-copy bucket's reserve")
	threeCopies, _ := streams.BarrierReserve(lowerStore, 3)
	require.Equal(t, 3*record, threeCopies, "a three-copy bucket's reserve")
	// One run's barrier is stored on the bucket's one barrier key from here on, so what it stores is
	// the same at every reading below.
	_, err := l.js.Publish("$KV."+lowerBucket+".hold.barrier", []byte(nuid.Next()))
	require.NoError(t, err)
	stored := l.info(t, lowerStore).State

	type limit struct {
		setting, unit string
		stored        uint64
		reserve, one  uint64
		set           func(*natsgo.StreamConfig, int64)
		row           func(*topology.Store, int64)
	}
	bytes := limit{"max_bytes", "bytes", stored.Bytes, reserveBytes, record,
		func(c *natsgo.StreamConfig, n int64) { c.MaxBytes = n }, func(row *topology.Store, n int64) { row.Bucket.MaxBytes = n }}
	for _, current := range []int64{1 << 30, -1} {
		for _, c := range []struct {
			name  string
			limit uint64
			fits  bool
		}{
			{"holds it with the reserve", bytes.stored + bytes.reserve, true},
			{"is one barrier short", bytes.stored + bytes.reserve - bytes.one, false},
			{"is below it", bytes.stored - bytes.one, false},
		} {
			t.Run(fmt.Sprintf("a byte limit from %d that %s", current, c.name), func(t *testing.T) {
				l.change(t, lowerStore, func(config *natsgo.StreamConfig) { bytes.set(config, current) })
				declared := declaredWith(t, lowerStore, func(row *topology.Store) { bytes.row(row, int64(c.limit)) })
				result, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
				after := l.info(t, lowerStore)
				require.Equal(t, stored.Msgs, after.State.Msgs, "lower lost a stored message")
				if !c.fits {
					require.ErrorIs(t, err, streams.ErrLowerRefused)
					require.ErrorContains(t, err, fmt.Sprintf("%s: max_bytes is %s, want %d: %d stored bytes plus a reserve of %d bytes for later hold barriers exceed it by %d bytes",
						lowerStore, shownLimit(current), c.limit, bytes.stored, bytes.reserve, bytes.stored+bytes.reserve-c.limit))
					require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
					return
				}
				require.NoError(t, err)
				require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + lowerStore}, l.writes.Take(t))
				require.EqualValues(t, c.limit, after.Config.MaxBytes)
				require.Equal(t, []string{"max_bytes"}, result.Readings[0].Lowered)
			})
		}
	}

	t.Run("a message limit on the notification stream", func(t *testing.T) {
		msgs := l.info(t, bus.Stream).State.Msgs
		// The run's own barrier is one message, and the reserve two.
		for _, c := range []struct {
			limit uint64
			fits  bool
		}{{msgs + 1 + 2 - 1, false}, {msgs + 2 + 2, true}} {
			declared := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxMsgs = int64(c.limit) })
			_, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
			if !c.fits {
				require.ErrorIs(t, err, streams.ErrLowerRefused)
				require.ErrorContains(t, err, fmt.Sprintf("%s: max_msgs is -1 (no limit), want %d: %d stored messages plus a reserve of 2 messages for later hold barriers exceed it by 1 messages", bus.Stream, c.limit, msgs+1))
				require.Empty(t, l.writes.Take(t))
				continue
			}
			require.NoError(t, err)
			require.EqualValues(t, c.limit, l.info(t, bus.Stream).Config.MaxMsgs)
			l.writes.Take(t)
		}
	})

	t.Run("one store that fits beside one that does not", func(t *testing.T) {
		l.change(t, lowerStore, func(config *natsgo.StreamConfig) { config.MaxBytes = 1 << 30 })
		fits := declaredWith(t, lowerStore, func(row *topology.Store) { row.Bucket.MaxBytes = 1 << 20 })
		overfull := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxBytes = 4 << 10 })
		_, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, fits, overfull))
		require.ErrorIs(t, err, streams.ErrLowerRefused)
		require.ErrorContains(t, err, bus.Stream+": max_bytes")
		require.NotContains(t, err.Error(), lowerStore)
		require.Empty(t, l.writes.Take(t), "lower lowered the store that fits beside a refusal")
		require.EqualValues(t, 1<<30, l.info(t, lowerStore).Config.MaxBytes)
	})
}

func shownLimit(limit int64) string {
	if limit <= 0 {
		return fmt.Sprintf("%d (no limit)", limit)
	}
	return fmt.Sprint(limit)
}

// lower refuses a lower age, unlimited to finite included, and a lower per-subject limit, since a
// server deletes stored messages by either as soon as it holds it: it names the store and both
// values, puts no barrier and changes nothing.
//
// Control: a lower that sets the age.
func TestStreamsLowerRefusesAnAgeDecrease(t *testing.T) {
	l := startLowerHub(t, barrierGrant())
	for _, c := range []struct {
		name string
		set  func(*natsgo.StreamConfig)
		row  func(*topology.Store)
		want string
	}{
		{"a finite age", func(c *natsgo.StreamConfig) { c.MaxAge = 96 * time.Hour }, func(row *topology.Store) { row.Stream.MaxAge = 72 * time.Hour }, "max_age is 96h0m0s, want 72h0m0s"},
		{"no age limit", func(c *natsgo.StreamConfig) { c.MaxAge = 0 }, func(row *topology.Store) { row.Stream.MaxAge = 72 * time.Hour }, "max_age is 0s (no limit), want 72h0m0s"},
		{"a per-subject limit", func(c *natsgo.StreamConfig) { c.MaxAge, c.MaxMsgsPerSubject = 72*time.Hour, -1 }, func(row *topology.Store) { row.Stream.MaxMsgsPerSubject = 1 }, "max_msgs_per_subject is -1 (no limit), want 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l.change(t, bus.Stream, c.set)
			before := l.info(t, bus.Stream)
			declared := declaredWith(t, bus.Stream, func(row *topology.Store) {
				row.Stream.MaxBytes = 1 << 20
				c.row(row)
			})
			_, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
			require.ErrorIs(t, err, streams.ErrLowerRefused)
			require.ErrorContains(t, err, bus.Stream+": "+c.want)
			require.Empty(t, l.writes.Take(t))
			require.Empty(t, l.barriers, "lower put a barrier on a store it had refused already")
			after := l.info(t, bus.Stream)
			require.Equal(t, before.Config.MaxAge, after.Config.MaxAge)
			require.Equal(t, before.State.Msgs, after.State.Msgs)
		})
	}
}

// A reading of what a store stores counts only at or above the hold's own barrier. An answer whose
// last sequence is below the acknowledged barrier, as a server gives that has not applied every
// write before it, stops the run, and so does a barrier the hub refuses: the held grant holds no
// put on the notification stream's barrier subject yet. Each names the store, is no refusal that
// says the store was read, and lowers nothing.
//
// Controls: a lower that does not compare the answer with the barrier; one that goes on past a
// barrier that failed.
func TestStreamsLowerCountsAReadingOnlyAtItsBarrier(t *testing.T) {
	lowered := func(t *testing.T) streamset.Stream {
		return declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxBytes = 1 << 20 })
	}
	requireStopped := func(t *testing.T, l *lowerHub, err error, want string) {
		t.Helper()
		require.ErrorContains(t, err, want)
		require.ErrorContains(t, err, bus.Stream)
		require.NotErrorIs(t, err, streams.ErrLowerRefused)
		require.Empty(t, l.writes.Take(t), "lower went on without a reading")
	}
	t.Run("an answer below the barrier", func(t *testing.T) {
		l := startLowerHub(t, barrierGrant())
		in := l.input(t, &memoryLedger{}, lowered(t))
		put := in.Barrier
		in.Barrier = func(ctx context.Context, stream string) (uint64, error) {
			floor, err := put(ctx, stream)
			return floor + 1, err
		}
		_, err := streams.Lower(l.ctx, l.conn, in)
		requireStopped(t, l, err, "below the hold's barrier at")
	})
	t.Run("a barrier the grant refuses", func(t *testing.T) {
		l := startLowerHub(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
		refused := l.untilRefused(t, topology.NotificationsBarrier)
		in := l.input(t, &memoryLedger{}, lowered(t))
		put := in.Barrier
		in.Barrier = func(_ context.Context, stream string) (uint64, error) { return put(refused, stream) }
		_, err := streams.Lower(l.ctx, l.conn, in)
		requireStopped(t, l, err, "put the hold's barrier on "+bus.Stream)
	})
}

// A per-message size limit and a replica decrease delete no stored message, so lower sets both with
// no barrier and no reading of what is stored: the notification stream takes a limit its stored
// messages exceed and keeps every one, a later publish above it is refused, and a three-copy bucket
// goes down to its declaration's one copy.
//
// Control: a lower that weighs max_msg_size, or a replica count, against what is stored.
func TestStreamsLowerSetsALimitThatDropsNothing(t *testing.T) {
	h := startHub(t, 3, barrierGrant())
	require.NoError(t, streamset.EnsureFixture(t.Context(), h.admin, h.js, declaredWith(t, bus.Stream, func(*topology.Store) {})))
	bucket := declaredWith(t, lowerStore, func(*topology.Store) {})
	threeCopies := bucket.Config
	threeCopies.Replicas = 3
	_, err := h.js.AddStream(&threeCopies)
	require.NoError(t, err)
	testnats.AwaitStreamCopies(t, h.js, lowerStore, 3)
	large := make([]byte, 8<<10)
	for range 3 {
		_, err := h.js.Publish("notifications.team.large", large)
		require.NoError(t, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	l := &lowerHub{hub: h, conn: h.connect(t, operatorInbox, nil), ctx: ctx}
	sized := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxMsgSize = 4 << 10 })

	result, err := streams.Lower(ctx, l.conn, l.input(t, &memoryLedger{}, sized, bucket))
	require.NoError(t, err)
	require.Empty(t, l.barriers, "lower put a barrier for a limit that drops nothing")
	require.Equal(t, []string{"max_msg_size"}, result.Readings[0].Lowered)
	require.Equal(t, []string{"num_replicas"}, result.Readings[1].Lowered)
	info := l.info(t, bus.Stream)
	require.EqualValues(t, 4<<10, info.Config.MaxMsgSize)
	require.EqualValues(t, 3, info.State.Msgs, "the size limit dropped a stored message")
	_, err = h.js.Publish("notifications.team.large", large)
	require.Error(t, err, "a publish above the size limit was stored")
	require.Equal(t, 1, l.info(t, lowerStore).Config.Replicas)
}

// lower takes a declared consumer whose update its connection may send down to its row's
// max_ack_pending, keeping the consumer's other settings, and leaves clickhouse-notifications above
// its row, naming it.
//
// Control: a lower that sets every declared consumer.
func TestStreamsLowerSetsAConsumersAckLimit(t *testing.T) {
	l := startLowerHub(t, barrierGrant())
	declared := declaredWith(t, bus.Stream, func(row *topology.Store) {
		clickHouse := row.Consumers[0]
		require.Equal(t, topology.ClickHouseNotificationsDurable, clickHouse.Config.Durable)
		clickHouse.Config.MaxAckPending = 100
		other := clickHouse
		other.Config.Durable = "lowered"
		row.Consumers = []topology.Consumer{clickHouse, other}
	})
	for _, consumer := range declared.Row.Consumers {
		config := consumer.Config
		config.MaxAckPending = 5000
		config.Description = "kept"
		_, err := l.js.AddConsumer(bus.Stream, &config)
		require.NoError(t, err)
	}
	result, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
	require.NoError(t, err)
	lowered, err := l.js.ConsumerInfo(bus.Stream, "lowered")
	require.NoError(t, err)
	require.Equal(t, 100, lowered.Config.MaxAckPending)
	require.Equal(t, "kept", lowered.Config.Description)
	require.Len(t, result.Consumers, 1)
	require.Equal(t, "lowered", result.Consumers[0].Consumer)
	kept, err := l.js.ConsumerInfo(bus.Stream, topology.ClickHouseNotificationsDurable)
	require.NoError(t, err)
	require.Equal(t, 5000, kept.Config.MaxAckPending)
	requireFinding(t, result.Left, bus.Stream, topology.ClickHouseNotificationsDurable, "max_ack_pending from 5000 to 100")
}

// Everything but the limits lower sets stays as the hub holds it, though the store's row differs in
// more: its subjects, its stream identity and topology stamps, its duplicate window, its source, and
// allow_atomic and allow_batched, which nats.go's configuration does not hold.
//
// Control: a lower that sends the row's configuration, or nats.go's reading of the store's.
func TestStreamsLowerKeepsEveryOtherSetting(t *testing.T) {
	l := startLowerHub(t, barrierGrant())
	raw := func() map[string]any {
		msg, err := l.admin.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, 10*time.Second)
		require.NoError(t, err)
		var answer struct {
			Config map[string]any `json:"config"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer))
		return answer.Config
	}
	config := raw()
	config["allow_atomic"], config["allow_batched"] = true, true
	config["duplicate_window"] = int64(time.Hour)
	config["sources"] = []map[string]any{{"name": streamset.MeasureStream, "filter_subject": "envoy-measure.kept.>"}}
	metadata := config["metadata"].(map[string]any)
	metadata["owner"], metadata[topology.VersionMetadataKey] = "operations", "an-earlier-version"
	measure, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 1}), streamset.MeasureStream)
	require.True(t, ok)
	require.NoError(t, streamset.EnsureFixture(l.ctx, l.admin, l.js, measure))
	body, err := json.Marshal(config)
	require.NoError(t, err)
	reply, err := l.admin.Request("$JS.API.STREAM.UPDATE."+bus.Stream, body, 10*time.Second)
	require.NoError(t, err)
	require.NotContains(t, string(reply.Data), `"error"`, "setup")
	before := raw()
	require.Equal(t, true, before["allow_batched"], "setup")
	require.NotEmpty(t, before["sources"], "setup")

	declared := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxMsgSize = 256 << 10 })
	_, err = streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
	require.NoError(t, err)
	after := raw()
	require.EqualValues(t, 256<<10, after["max_msg_size"])
	before["max_msg_size"] = after["max_msg_size"]
	require.Equal(t, before, after)
}

// A byte or message limit of a store whose stored messages no reading can hold is refused, whatever
// it stores: one the hold puts no barrier on, and one the server stores messages in with no client.
//
// Control: a lower that reads such a store as it stands.
func TestStreamsLowerRefusesAStoreNoReadingHolds(t *testing.T) {
	l := startLowerHub(t, barrierGrant())
	t.Run("no barrier", func(t *testing.T) {
		declared := declaredWith(t, topology.CICopiesStream, func(row *topology.Store) { row.Stream.MaxBytes = 1 << 20 })
		_, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
		require.ErrorIs(t, err, streams.ErrLowerRefused)
		require.ErrorContains(t, err, topology.CICopiesStream+": max_bytes: the hold puts no barrier on it")
	})
	for _, c := range []struct {
		name, want string
		set        func(*natsgo.StreamConfig)
	}{
		{"a source", `sources "` + topology.CICopiesStream + `"`, func(c *natsgo.StreamConfig) {
			c.Sources = []*natsgo.StreamSource{{Name: topology.CICopiesStream, FilterSubject: "nothing.>"}}
		}},
		{"a delete marker", "subject_delete_marker_ttl 1h0m0s", func(c *natsgo.StreamConfig) {
			c.Sources, c.AllowMsgTTL, c.AllowRollup, c.SubjectDeleteMarkerTTL = nil, true, true, time.Hour
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l.change(t, bus.Stream, c.set)
			declared := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxBytes = 1 << 20 })
			_, err := streams.Lower(l.ctx, l.conn, l.input(t, &memoryLedger{}, declared))
			require.ErrorIs(t, err, streams.ErrLowerRefused)
			require.ErrorContains(t, err, c.want)
			require.Empty(t, l.barriers)
		})
	}
	require.Empty(t, l.writes.Take(t))
}

// lower records the limits it is about to set before its first store update, and records each store
// confirmed only once the hub took its update: with the second store's update refused, the first is
// recorded at its new limits, and the second keeps the limits recorded before the run beside the
// intent. A store it lowers nothing of is recorded as it was read.
//
// Control: a lower that records its intent after its updates.
func TestStreamsLowerRecordsWhatItSets(t *testing.T) {
	grant := barrierGrant()
	grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool { return entry == "$JS.API.STREAM.UPDATE."+bus.Stream })
	l := startLowerHub(t, grant)
	ctx := l.untilRefused(t, "$JS.API.STREAM.UPDATE."+bus.Stream)
	bucketBefore := streams.LimitsOf(l.info(t, lowerStore).Config)
	streamBefore := streams.LimitsOf(l.info(t, bus.Stream).Config)
	copiesBefore := streams.LimitsOf(l.info(t, topology.CICopiesStream).Config)
	ledger := &memoryLedger{limits: map[string]holdrecord.StoreLimits{lowerStore: {Applied: &bucketBefore}, bus.Stream: {Applied: &streamBefore}}}
	ledger.intends = func(limits map[string]holdrecord.Limits) {
		require.Empty(t, l.writes.Take(t), "lower sent a store update before it recorded its intent")
		require.Len(t, limits, 2)
	}
	bucket := declaredWith(t, lowerStore, func(row *topology.Store) { row.Bucket.MaxBytes = 1 << 20 })
	stream := declaredWith(t, bus.Stream, func(row *topology.Store) { row.Stream.MaxBytes = 1 << 20 })
	copies := declaredWith(t, topology.CICopiesStream, func(*topology.Store) {})

	result, err := streams.Lower(ctx, l.conn, l.input(t, ledger, bucket, stream, copies))
	require.Error(t, err)
	require.NotErrorIs(t, err, streams.ErrLowerRefused)
	require.Equal(t, []string{"max_bytes"}, result.Readings[1].Unconfirmed)
	bucketAfter, streamAfter := bucketBefore, streamBefore
	bucketAfter.MaxBytes, streamAfter.MaxBytes = 1<<20, 1<<20
	require.Equal(t, map[string]holdrecord.StoreLimits{
		lowerStore:              {Applied: &bucketAfter},
		bus.Stream:              {Applied: &streamBefore, Intended: &streamAfter},
		topology.CICopiesStream: {Applied: &copiesBefore},
	}, ledger.limits)
}

// A row whose max_msg_size waits for its owners' input refuses the run before it reads the hub,
// naming the store and what is owed, since lower applies every limit of its rows in one run.
func TestStreamsLowerRefusesAnOwedMessageSize(t *testing.T) {
	declared := streamset.Declared(streamset.Settings{Replicas: 1})
	_, err := streams.Lower(t.Context(), nil, streams.LowerInput{Declared: declared, Phase: phase(natsgrant.OperatorPhaseHeld)})
	require.ErrorIs(t, err, streams.ErrLowerRefused)
	require.ErrorContains(t, err, bus.Stream+": max_msg_size is owed: INFRA-7052: the largest retained source")
}

// The capture run adds the hold barrier's subject to the notification stream's captures, and nothing
// else, once the deny's read passes; where the read fails it adds nothing and names why. A rerun, and
// a stream that captures the subject already, change nothing, with no read of the deny.
//
// Controls: a capture run that adds the subject before the read; one that applies the stream's row.
func TestStreamsCaptureBarrierAddsOneSubjectBehindTheDenyRead(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	info, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	config := info.Config
	config.Subjects = slices.DeleteFunc(slices.Clone(config.Subjects), func(subject string) bool {
		return subject == topology.NotificationsBarrier || strings.HasPrefix(subject, "notifications.envoy.mark.")
	})
	config.MaxBytes, config.Duplicates = config.MaxBytes*2, time.Hour
	info, err = h.js.UpdateStream(&config)
	require.NoError(t, err)
	before := info.Config
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	held := phase(natsgrant.OperatorPhaseHeld)

	denied := errors.New("the deployed auth service does not deny it")
	report, err := streams.CaptureBarrier(t.Context(), conn, held, func(context.Context) error { return denied })
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode())
	requireFinding(t, report.Failures, bus.Stream, "", denied.Error())
	require.Empty(t, h.writes.Take(t), "the capture was added past a failed read of the deny")

	report, err = streams.CaptureBarrier(t.Context(), conn, held, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Changes, bus.Stream, "", "captures "+topology.NotificationsBarrier)
	info, err = h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	want := before
	want.Subjects = append(slices.Clone(before.Subjects), topology.NotificationsBarrier)
	require.Equal(t, want, info.Config)
	h.writes.Take(t)

	report, err = streams.CaptureBarrier(t.Context(), conn, held, func(context.Context) error {
		t.Error("a rerun read the deny of a subject the stream captures")
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, h.writes.Take(t))

	_, err = streams.CaptureBarrier(t.Context(), conn, phase(natsgrant.OperatorPhasePrepare), nil)
	require.ErrorIs(t, err, streams.ErrWrongPhase)
}
