package streams_test

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// lowerBucket is the bucket the lower tests store in and lower: Dispatch's webhook redelivery
// state, a discard-new bucket kept 72 hours, at the fixture's one copy, which the held operator
// reads and updates by its exact name.
const lowerBucket = bus.WebhookRedeliveryBucket

const (
	// lowerStore is lowerBucket's stream.
	lowerStore = "KV_" + lowerBucket
	// lowerStoreUpdate is the subject of lowerStore's store update.
	lowerStoreUpdate = "$JS.API.STREAM.UPDATE." + lowerStore
)

// lowerHub is a lone server holding every declared store but ENVOY_MEASURE, with 16 entries of one
// KiB in lowerBucket and 16 messages of one KiB on the notification stream, and a connection as
// the held operator (natsgrant.Operator of OperatorPhaseHeld).
type lowerHub struct {
	*hub
	conn *natsgo.Conn
	ctx  context.Context
}

func startLowerHub(t *testing.T) *lowerHub {
	t.Helper()
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{})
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

// info is store's info as the hub's admin reads it.
func (l *lowerHub) info(t *testing.T, store string) *natsgo.StreamInfo {
	t.Helper()
	info, err := l.js.StreamInfo(store)
	require.NoError(t, err, "read %s", store)
	return info
}

// change updates store's configuration by change as the hub's admin, and takes that update from
// the write watch.
func (l *lowerHub) change(t *testing.T, store string, change func(*natsgo.StreamConfig)) {
	t.Helper()
	config := l.info(t, store).Config
	change(&config)
	_, err := l.js.UpdateStream(&config)
	require.NoError(t, err, "change %s", store)
	l.writes.Take(t)
}

// stamp writes into store's metadata the topology stamps of an earlier build, a stream id where it
// has none and an unrelated key, as an earlier update left them: lower keeps every one.
func (l *lowerHub) stamp(t *testing.T, store string) {
	t.Helper()
	l.change(t, store, func(c *natsgo.StreamConfig) {
		metadata := maps.Clone(c.Metadata)
		if metadata == nil {
			metadata = map[string]string{}
		}
		metadata[topology.VersionMetadataKey] = "an-earlier-version"
		metadata[topology.InputsMetadataKey] = "inputs-of-an-earlier-build"
		if metadata[bus.StreamIDMetadataKey] == "" {
			metadata[bus.StreamIDMetadataKey] = "kept-id"
		}
		metadata["owner"] = "operations"
		c.Metadata = metadata
	})
}

// lowerRow is the declared row of store with change applied, carrying the topology stamps of a
// later build in place of the store's own: a lower that wrote its row's metadata would change them.
func lowerRow(t *testing.T, store string, change func(*natsgo.StreamConfig)) streamset.Stream {
	t.Helper()
	row, ok := streamset.Find(streamset.Declared(streamset.Settings{}), store)
	require.True(t, ok, "no declared row %s", store)
	row.Config.Metadata = map[string]string{topology.VersionMetadataKey: topology.Version, topology.InputsMetadataKey: "inputs-of-a-later-build"}
	change(&row.Config)
	return row
}

// ownMetadata is metadata without the keys nats-server writes itself (_nats.), which it writes
// again on every update: the keys a client wrote, the topology stamps and the stream id among
// them, and nil for none.
func ownMetadata(metadata map[string]string) map[string]string {
	own := maps.Clone(metadata)
	maps.DeleteFunc(own, func(key, _ string) bool { return strings.HasPrefix(key, "_nats.") })
	if len(own) == 0 {
		return nil
	}
	return own
}

// requireSettings fails unless got keeps want's settings: its byte, message, age and per-subject
// limits, discard, retention, subjects, storage, copies and duplicate window, and every metadata
// key a client wrote (ownMetadata): the topology stamps, the stream id and the rest.
func requireSettings(t *testing.T, want, got natsgo.StreamConfig) {
	t.Helper()
	require.Equal(t, want.MaxBytes, got.MaxBytes, "%s's max_bytes", want.Name)
	require.Equal(t, want.MaxMsgs, got.MaxMsgs, "%s's max_msgs", want.Name)
	require.Equal(t, want.MaxAge, got.MaxAge, "%s's max_age", want.Name)
	require.Equal(t, want.MaxMsgsPerSubject, got.MaxMsgsPerSubject, "%s's max_msgs_per_subject", want.Name)
	require.Equal(t, want.Discard, got.Discard, "%s's discard", want.Name)
	require.Equal(t, want.Retention, got.Retention, "%s's retention", want.Name)
	require.Equal(t, want.Subjects, got.Subjects, "%s's subjects", want.Name)
	require.Equal(t, want.Storage, got.Storage, "%s's storage", want.Name)
	require.Equal(t, want.Replicas, got.Replicas, "%s's copies", want.Name)
	require.Equal(t, want.Duplicates, got.Duplicates, "%s's duplicate window", want.Name)
	require.Equal(t, ownMetadata(want.Metadata), ownMetadata(got.Metadata), "%s's metadata: streams lower writes no topology stamp and keeps every key", want.Name)
}

// requireReading fails unless reading is lower's reading of the store before read, under row, with
// its barrier key stored or not as barrier says.
func requireReading(t *testing.T, reading streams.LowerReading, before *natsgo.StreamInfo, row streamset.Stream, barrier bool) {
	t.Helper()
	reserveBytes, reserveMsgs := streams.BarrierReserve(before.Config.Name, before.Config.Replicas)
	require.Equal(t, streams.LowerReading{
		Store:           before.Config.Name,
		CurrentMaxBytes: before.Config.MaxBytes,
		TargetMaxBytes:  row.Config.MaxBytes,
		CurrentMaxMsgs:  before.Config.MaxMsgs,
		TargetMaxMsgs:   row.Config.MaxMsgs,
		CurrentMaxAge:   before.Config.MaxAge,
		TargetMaxAge:    row.Config.MaxAge,
		Bytes:           before.State.Bytes,
		Msgs:            before.State.Msgs,
		LastSeq:         before.State.LastSeq,
		ReserveBytes:    reserveBytes,
		ReserveMsgs:     reserveMsgs,
		BarrierPresent:  barrier,
		Changed:         reading.Changed,
	}, reading)
}

// lowerLimit is one limit lower checks before it updates a store, as a test sets and reads it:
// max_bytes against the stored bytes, or max_msgs against the stored messages, each with its share
// of the barrier reserve.
type lowerLimit struct {
	// setting is the limit's name, and unit what it counts, as lower's refusal names them.
	setting, unit string
	set           func(*natsgo.StreamConfig, int64)
	get           func(natsgo.StreamConfig) int64
	stored        func(natsgo.StreamState) uint64
	reserve       func(store string, replicas int) uint64
	// record is one barrier record's share of the limit in lowerBucket.
	record uint64
}

var (
	byteLimit = lowerLimit{
		setting: "max_bytes",
		unit:    "bytes",
		set:     func(c *natsgo.StreamConfig, limit int64) { c.MaxBytes = limit },
		get:     func(c natsgo.StreamConfig) int64 { return c.MaxBytes },
		stored:  func(s natsgo.StreamState) uint64 { return s.Bytes },
		reserve: func(store string, replicas int) uint64 {
			bytes, _ := streams.BarrierReserve(store, replicas)
			return bytes
		},
		record: streams.BarrierRecordBytes(lowerBucket),
	}
	countLimit = lowerLimit{
		setting: "max_msgs",
		unit:    "messages",
		set:     func(c *natsgo.StreamConfig, limit int64) { c.MaxMsgs = limit },
		get:     func(c natsgo.StreamConfig) int64 { return c.MaxMsgs },
		stored:  func(s natsgo.StreamState) uint64 { return s.Msgs },
		reserve: func(store string, replicas int) uint64 {
			_, msgs := streams.BarrierReserve(store, replicas)
			return msgs
		},
		record: 1,
	}
)

// refusal is the text of lower's refusal to lower l on store from current to limit, a store that
// holds stored, with reserve kept for barrier puts.
func (l lowerLimit) refusal(store string, current, limit int64, stored, reserve uint64) string {
	return fmt.Sprintf("%s: %s is %s, want %d: %d stored %s plus a reserve of %d %s for the hold barrier's puts exceed it by %d %s",
		store, l.setting, limitShown(current), limit, stored, l.unit, reserve, l.unit, stored+reserve-uint64(limit), l.unit)
}

// limitShown is a limit as lower's refusal names it, with "(no limit)" after a value of 0 or less.
func limitShown(limit int64) string {
	if limit <= 0 {
		return fmt.Sprintf("%d (no limit)", limit)
	}
	return fmt.Sprint(limit)
}

// lowerCases are the four lowerings each limit's check runs against, each a limit from the store's
// stored amount, its barrier reserve and one barrier record's share: well inside, exactly the
// stored amount with the reserve, one barrier put short of the reserve, and below the stored
// amount. Lower takes the first two and refuses the others.
var lowerCases = []struct {
	name  string
	limit func(stored, reserve, record uint64) uint64
	fits  bool
}{
	{"fitting", func(stored, reserve, record uint64) uint64 { return stored + reserve + 8*record }, true},
	{"fits with the reserve", func(stored, reserve, _ uint64) uint64 { return stored + reserve }, true},
	{"one put short of the reserve", func(stored, reserve, record uint64) uint64 { return stored + reserve - record }, false},
	{"overfull", func(stored, _, record uint64) uint64 { return stored - record }, false},
}

// checkLowerings runs lower over lowerStore's row with each of lowerCases' limits of limit, the
// store set to current before each (a limit of 0 or less is none) and its barrier key stored or
// not as barrier says. A case lower takes sends that one store update, which sets the limit and
// keeps every other setting and metadata key: lower writes no topology stamp, though its row
// carries a later build's. A refused case names the store, the requested limit, the measured
// amount, the reserve and the excess, wraps streams.ErrLowerRefused, sends no store update and
// leaves the store as it was.
func (l *lowerHub) checkLowerings(t *testing.T, limit lowerLimit, current int64, barrier bool) {
	t.Helper()
	for _, c := range lowerCases {
		t.Run(limit.setting+" "+c.name, func(t *testing.T) {
			l.change(t, lowerStore, func(config *natsgo.StreamConfig) { limit.set(config, current) })
			before := l.info(t, lowerStore)
			stored := limit.stored(before.State)
			reserve := limit.reserve(lowerStore, before.Config.Replicas)
			require.Positive(t, reserve, "the reserve of %s", lowerStore)
			want := int64(c.limit(stored, reserve, limit.record))
			require.Positive(t, want, "the case's limit")
			if current > 0 {
				require.Less(t, want, current, "the case's limit lowers no limit of %d", current)
			}
			// The row asks for this case's limit alone: its other limit stays the store's own, so a
			// fitting case lowers only the setting under test.
			row := lowerRow(t, lowerStore, func(config *natsgo.StreamConfig) {
				config.MaxBytes, config.MaxMsgs = before.Config.MaxBytes, before.Config.MaxMsgs
				limit.set(config, want)
			})

			result, err := streams.LowerRows(l.ctx, l.conn, []streamset.Stream{row}, phase(natsgrant.OperatorPhaseHeld))
			writes := l.writes.Take(t)
			after := l.info(t, lowerStore)
			require.Len(t, result.Readings, 1, "lower's readings, with %v", err)
			requireReading(t, result.Readings[0], before, row, barrier)
			require.Equal(t, before.State.Msgs, after.State.Msgs, "lower lost a message of %s", lowerStore)
			if !c.fits {
				require.ErrorIs(t, err, streams.ErrLowerRefused)
				require.ErrorContains(t, err, limit.refusal(lowerStore, limit.get(before.Config), want, stored, reserve))
				require.Empty(t, writes, "the refused lower sent a store update")
				require.False(t, result.Readings[0].Changed, "the refused lower changed %s", lowerStore)
				requireSettings(t, before.Config, after.Config)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{lowerStoreUpdate}, writes)
			require.True(t, result.Readings[0].Changed, "lower did not record its change of %s", lowerStore)
			lowered := before.Config
			limit.set(&lowered, want)
			requireSettings(t, lowered, after.Config)
		})
	}
}

// requireAllOrNothing runs lower with both a lowering of lowerStore's limit that fits, the store
// set to current first, and an overfull one of the notification stream's: lower refuses the
// notification stream, naming it with its reserve of none, and not the bucket, sends no store
// update and changes neither store.
func (l *lowerHub) requireAllOrNothing(t *testing.T, limit lowerLimit, current int64) {
	t.Helper()
	t.Run(limit.setting+" one fitting and one overfull", func(t *testing.T) {
		l.change(t, lowerStore, func(config *natsgo.StreamConfig) { limit.set(config, current) })
		bucket := l.info(t, lowerStore)
		notifications := l.info(t, bus.Stream)
		fitting := int64(limit.stored(bucket.State) + limit.reserve(lowerStore, bucket.Config.Replicas) + 8*limit.record)
		require.Less(t, fitting, current, "the fitting limit lowers no limit of %d", current)
		overfull := int64(limit.stored(notifications.State) / 2)
		require.Positive(t, overfull, "the notification stream's overfull limit")
		rows := []streamset.Stream{
			lowerRow(t, lowerStore, func(config *natsgo.StreamConfig) { limit.set(config, fitting) }),
			lowerRow(t, bus.Stream, func(config *natsgo.StreamConfig) { limit.set(config, overfull) }),
		}

		result, err := streams.LowerRows(l.ctx, l.conn, rows, phase(natsgrant.OperatorPhaseHeld))
		require.ErrorIs(t, err, streams.ErrLowerRefused)
		require.ErrorContains(t, err, limit.refusal(bus.Stream, limit.get(notifications.Config), overfull, limit.stored(notifications.State), 0))
		require.NotContains(t, err.Error(), lowerStore+":", "lower refused the store that fits")
		require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
		require.Len(t, result.Readings, 2)
		for index, store := range []string{lowerStore, bus.Stream} {
			require.Equal(t, store, result.Readings[index].Store)
			require.False(t, result.Readings[index].Changed, "the refused lower changed %s", store)
		}
		requireSettings(t, bucket.Config, l.info(t, lowerStore).Config)
		after := l.info(t, bus.Stream)
		requireSettings(t, notifications.Config, after.Config)
		require.Equal(t, notifications.State.Msgs, after.State.Msgs, "the refused lower lost a notification")
	})
}

// held lower checks a lowered byte limit against the stored bytes and the barrier reserve before it
// sends any store update. The reserve is three barrier records on a bucket of more than one copy
// and two on a bucket of one copy, each the bucket name's length plus 69 bytes, and none on a
// stream that is no bucket's. On the webhook redelivery bucket, at one copy and a byte limit of 1
// MiB, lower takes a fitting limit and one that holds exactly the stored bytes with the reserve,
// and refuses one a barrier put short of the reserve and an overfull one (checkLowerings); with the
// bucket fitting and the notification stream overfull it changes neither (requireAllOrNothing).
// Each store's stamps, an earlier build's, stay through every lower it takes. Outside a hold it
// runs not at all. The fault controls: a reserve of one record admits the limit one barrier put
// short of the real reserve, and the byte check removed alone sends the overfull lowering.
func TestStreamsLowerChecksBytesBeforeUpdating(t *testing.T) {
	record := streams.BarrierRecordBytes(lowerBucket)
	require.Equal(t, uint64(len(lowerBucket)+69), record)
	for _, row := range []struct {
		store       string
		replicas    int
		bytes, msgs uint64
	}{
		{lowerStore, 3, 3 * record, 3},
		{lowerStore, 1, 2 * record, 2},
		{bus.Stream, 3, 0, 0},
		{bus.Stream, 1, 0, 0},
	} {
		bytes, msgs := streams.BarrierReserve(row.store, row.replicas)
		require.Equal(t, row.bytes, bytes, "the reserve's bytes on %s at %d copies", row.store, row.replicas)
		require.Equal(t, row.msgs, msgs, "the reserve's messages on %s at %d copies", row.store, row.replicas)
	}

	l := startLowerHub(t)
	_, err := streams.LowerRows(l.ctx, l.conn, nil, phase(natsgrant.OperatorPhaseReleased))
	require.ErrorIs(t, err, streams.ErrWrongPhase)
	require.Empty(t, l.writes.Take(t), "lower outside a hold sent a store update")
	l.stamp(t, lowerStore)
	l.stamp(t, bus.Stream)
	l.checkLowerings(t, byteLimit, 1<<20, false)
	l.requireAllOrNothing(t, byteLimit, 1<<20)

	// Fault control of the reserve: one barrier record of room is a put short of the two-record
	// reserve of a one-copy bucket, which lower refuses and a reserve of one record admits.
	l.change(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxBytes = 1 << 20 })
	before := l.info(t, lowerStore)
	short := []streamset.Stream{lowerRow(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxBytes = int64(before.State.Bytes + record) })}
	_, err = streams.LowerRows(l.ctx, l.conn, short, phase(natsgrant.OperatorPhaseHeld))
	require.ErrorIs(t, err, streams.ErrLowerRefused)
	require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
	result, err := streams.LowerRowsWithAOneRecordReserve(l.ctx, l.conn, short, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err, "fault control: a reserve of one record refused the lowering")
	require.Equal(t, []string{lowerStoreUpdate}, l.writes.Take(t), "fault control: a reserve of one record sent no update")
	require.Len(t, result.Readings, 1)
	require.Equal(t, record, result.Readings[0].ReserveBytes, "fault control: the reserve")
	t.Logf("fault control, a reserve of one record: lowered %s to %d bytes over %d stored", lowerStore, short[0].Config.MaxBytes, before.State.Bytes)

	// Fault control of the byte check: removed alone, lower sends the overfull lowering.
	l.change(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxBytes = 1 << 20 })
	before = l.info(t, lowerStore)
	overfull := []streamset.Stream{lowerRow(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxBytes = int64(before.State.Bytes - record) })}
	_, err = streams.LowerRows(l.ctx, l.conn, overfull, phase(natsgrant.OperatorPhaseHeld))
	require.ErrorIs(t, err, streams.ErrLowerRefused)
	require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
	result, err = streams.LowerRowsWithoutTheByteCheck(l.ctx, l.conn, overfull, phase(natsgrant.OperatorPhaseHeld))
	require.Equal(t, []string{lowerStoreUpdate}, l.writes.Take(t), "fault control: without the byte check lower sent no update (%v)", err)
	t.Logf("fault control, without the byte check: %+v, %v", result.Readings, err)
}

// held lower checks a lowered message limit against the stored messages and the barrier reserve's
// messages before it sends any store update, as it checks bytes: on the webhook redelivery bucket,
// at one copy and a message limit of 1000, holding a hold's barrier key, which is one message of
// exactly one barrier record's bytes and which lower's reading reports, lower takes a fitting
// limit and one that holds exactly the stored messages with the reserve, and refuses one a barrier
// put short of the reserve and an overfull one; with the bucket fitting and the notification
// stream overfull it changes neither. Each store's stamps stay through every lower it takes. The
// fault control is the count check removed alone, which sends the overfull lowering.
func TestStreamsLowerChecksMessageCountBeforeUpdating(t *testing.T) {
	l := startLowerHub(t)
	l.stamp(t, lowerStore)
	l.stamp(t, bus.Stream)
	before := l.info(t, lowerStore)
	_, err := l.js.Publish("$KV."+lowerBucket+".hold.barrier", []byte(nuid.Next()))
	require.NoError(t, err, "put the barrier key")
	barriered := l.info(t, lowerStore)
	require.Equal(t, before.State.Msgs+1, barriered.State.Msgs, "the barrier key is one message")
	require.Equal(t, before.State.Bytes+streams.BarrierRecordBytes(lowerBucket), barriered.State.Bytes, "the barrier key is one barrier record of bytes")
	l.checkLowerings(t, countLimit, 1000, true)
	l.requireAllOrNothing(t, countLimit, 1000)

	l.change(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxMsgs = 1000 })
	before = l.info(t, lowerStore)
	overfull := []streamset.Stream{lowerRow(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxMsgs = int64(before.State.Msgs - 1) })}
	_, err = streams.LowerRows(l.ctx, l.conn, overfull, phase(natsgrant.OperatorPhaseHeld))
	require.ErrorIs(t, err, streams.ErrLowerRefused)
	require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
	result, err := streams.LowerRowsWithoutTheCountCheck(l.ctx, l.conn, overfull, phase(natsgrant.OperatorPhaseHeld))
	require.Equal(t, []string{lowerStoreUpdate}, l.writes.Take(t), "fault control: without the count check lower sent no update (%v)", err)
	t.Logf("fault control, without the count check: %+v, %v", result.Readings, err)
}

// held lower reads no limit, 0 or less, as above every finite one: on the webhook redelivery
// bucket with no byte and no message limit, it takes a fitting finite limit of each and one that
// holds exactly the stored amount with the reserve, and refuses one a barrier put short of the
// reserve and an overfull one, the store set back to no limit before each (checkLowerings). The
// fixture makes the bucket at its row's byte limit and lifts it to none, as a bucket made before
// the table held one has it.
func TestStreamsLowerTreatsUnlimitedAsAboveEveryFiniteLimit(t *testing.T) {
	l := startLowerHub(t)
	l.stamp(t, lowerStore)
	l.change(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxBytes, c.MaxMsgs = -1, -1 })
	bucket := l.info(t, lowerStore)
	require.LessOrEqual(t, bucket.Config.MaxBytes, int64(0), "the fixture's %s has a byte limit", lowerStore)
	require.LessOrEqual(t, bucket.Config.MaxMsgs, int64(0), "the fixture's %s has a message limit", lowerStore)
	l.checkLowerings(t, byteLimit, -1, false)
	l.checkLowerings(t, countLimit, -1, false)
}

// held lower refuses every age decrease before it sends any store update, naming the store and
// both ages, and keeps every age: the listener state bucket's age halved, finite to a smaller
// finite age, and the notification stream, found with no age limit, asked for the build's. In the
// same run a byte lowering of the webhook redelivery bucket that fits is not sent either: the
// refused run changes no store. The fault control is the age check removed alone, which sends that
// byte lowering, and still sets no age.
func TestStreamsLowerRefusesAnAgeDecrease(t *testing.T) {
	l := startLowerHub(t)
	listener := "KV_" + topology.ListenerStateBucket
	listenerBefore := l.info(t, listener)
	listenerAge := listenerBefore.Config.MaxAge
	require.Positive(t, listenerAge, "the fixture's %s has no age limit", listener)
	declaredAge := l.info(t, bus.Stream).Config.MaxAge
	require.Positive(t, declaredAge, "the build's notification stream has no age limit")
	l.change(t, bus.Stream, func(c *natsgo.StreamConfig) { c.MaxAge = 0 })
	notificationsBefore := l.info(t, bus.Stream)
	l.stamp(t, lowerStore)
	bucketBefore := l.info(t, lowerStore)
	reserve, _ := streams.BarrierReserve(lowerStore, bucketBefore.Config.Replicas)
	fitting := int64(bucketBefore.State.Bytes + reserve + 8*streams.BarrierRecordBytes(lowerBucket))
	shorter := listenerAge / 2
	rows := []streamset.Stream{
		lowerRow(t, lowerStore, func(c *natsgo.StreamConfig) { c.MaxBytes = fitting }),
		lowerRow(t, listener, func(c *natsgo.StreamConfig) { c.MaxAge = shorter }),
		lowerRow(t, bus.Stream, func(c *natsgo.StreamConfig) { c.MaxAge = declaredAge }),
	}

	result, err := streams.LowerRows(l.ctx, l.conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.ErrorIs(t, err, streams.ErrLowerRefused)
	require.ErrorContains(t, err, fmt.Sprintf("%s: max_age is %s, want %s", listener, listenerAge, shorter))
	require.ErrorContains(t, err, fmt.Sprintf("%s: max_age is 0s (no limit), want %s", bus.Stream, declaredAge))
	require.NotContains(t, err.Error(), lowerStore+":", "lower refused the byte lowering that fits")
	require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
	require.Len(t, result.Readings, 3)
	for index, store := range []string{lowerStore, listener, bus.Stream} {
		require.Equal(t, store, result.Readings[index].Store)
		require.False(t, result.Readings[index].Changed, "the refused lower changed %s", store)
	}
	requireSettings(t, bucketBefore.Config, l.info(t, lowerStore).Config)
	requireSettings(t, listenerBefore.Config, l.info(t, listener).Config)
	requireSettings(t, notificationsBefore.Config, l.info(t, bus.Stream).Config)

	// Fault control: the age check removed alone, lower sends the bucket's byte lowering.
	result, err = streams.LowerRowsWithoutTheAgeCheck(l.ctx, l.conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err, "fault control")
	require.Equal(t, []string{lowerStoreUpdate}, l.writes.Take(t), "fault control: without the age check lower sent no update")
	require.Equal(t, fitting, l.info(t, lowerStore).Config.MaxBytes, "fault control: the bucket's byte limit")
	require.Equal(t, listenerAge, l.info(t, listener).Config.MaxAge, "fault control: lower set %s's age", listener)
	require.Zero(t, l.info(t, bus.Stream).Config.MaxAge, "fault control: lower set %s's age", bus.Stream)
	t.Logf("fault control, without the age check: %+v", result.Readings)
}

// held lower refuses a target whose configuration sets subject_delete_marker_ttl before it sends
// any store update, naming the store and the setting, even when the stored data fits: the webhook
// redelivery bucket's row lowers its byte limit to a limit that holds its bytes and the reserve and
// sets a marker TTL of a minute. A fitting byte lowering of the notification stream, before it in
// the rows, is not sent either. The fault control is the marker check removed alone, which sends
// both updates, and the test's check fails on them.
func TestStreamsLowerRefusesAMarkerEnabledTarget(t *testing.T) {
	l := startLowerHub(t)
	notificationsBefore := l.info(t, bus.Stream)
	bucketBefore := l.info(t, lowerStore)
	reserve, _ := streams.BarrierReserve(lowerStore, bucketBefore.Config.Replicas)
	fitting := int64(bucketBefore.State.Bytes + reserve + 8*streams.BarrierRecordBytes(lowerBucket))
	rows := []streamset.Stream{
		lowerRow(t, bus.Stream, func(c *natsgo.StreamConfig) { c.MaxBytes = int64(notificationsBefore.State.Bytes) + 1<<20 }),
		lowerRow(t, lowerStore, func(c *natsgo.StreamConfig) {
			c.MaxBytes = fitting
			c.SubjectDeleteMarkerTTL = time.Minute
		}),
	}

	result, err := streams.LowerRows(l.ctx, l.conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.ErrorIs(t, err, streams.ErrLowerRefused)
	require.ErrorContains(t, err, lowerStore+": "+streamset.SettingSubjectDeleteMarkerTTL+" 1m0s")
	require.NotContains(t, err.Error(), "max_bytes", "lower refused a byte lowering that fits")
	require.NotContains(t, err.Error(), bus.Stream+":", "lower refused the notification stream")
	require.Empty(t, l.writes.Take(t), "the refused lower sent a store update")
	require.Len(t, result.Readings, 2)
	for index, store := range []string{bus.Stream, lowerStore} {
		require.Equal(t, store, result.Readings[index].Store)
		require.False(t, result.Readings[index].Changed, "the refused lower changed %s", store)
	}
	requireSettings(t, notificationsBefore.Config, l.info(t, bus.Stream).Config)
	requireSettings(t, bucketBefore.Config, l.info(t, lowerStore).Config)

	// Fault control: the marker check removed alone, lower sends both store updates.
	result, err = streams.LowerRowsWithoutTheMarkerCheck(l.ctx, l.conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err, "fault control")
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + bus.Stream, lowerStoreUpdate}, l.writes.Take(t), "fault control: without the marker check lower sent no update")
	require.Equal(t, fitting, l.info(t, lowerStore).Config.MaxBytes, "fault control: the bucket's byte limit")
	t.Logf("fault control, without the marker check: %+v", result.Readings)
}
