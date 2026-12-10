package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// lowerLimit is the notification stream's byte limit the lower tests' routes apply, 64 MiB: the
// seeded stream has none, so `streams update` alone refuses it as a lowering, and `streams lower`
// takes it, the stream holding nothing.
const lowerLimit = 64 << 20

// lowerReadings are the readings hold id's done `streams lower` entry records, by store.
func (h *heldStack) lowerReadings(id string) map[string]lowerRecord {
	h.t.Helper()
	done, ok := h.journal(id).Latest(CommandStreamsLower, holdrecord.StateDone)
	require.True(h.t, ok, "hold %s holds no done %s", id, CommandStreamsLower)
	readings := map[string]lowerRecord{}
	for key, value := range done.Outputs {
		store, ok := strings.CutPrefix(key, lowerReadingPrefix)
		if !ok {
			continue
		}
		var reading lowerRecord
		require.NoError(h.t, json.Unmarshal([]byte(value), &reading), "the reading of %s", store)
		readings[store] = reading
	}
	return readings
}

// streamConfig reads stream's configuration as the operator.
func (h *heldStack) streamConfig(stream string) nats.StreamConfig {
	h.t.Helper()
	ctx := context.Background()
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(h.t, err)
	defer nc.Close()
	info, found, err := streams.StreamInfo(ctx, nc, stream)
	require.NoError(h.t, err, "read %s", stream)
	require.True(h.t, found, "%s is absent", stream)
	return info.Config
}

// releasedConfigs are the configurations of the declared stores the operator's released grant
// reads: the notification stream, the session consumers' bucket, each copied bucket and
// ENVOY_MEASURE.
func (h *heldStack) releasedConfigs() map[string]nats.StreamConfig {
	h.t.Helper()
	names := []string{bus.Stream, kvStreamPrefix + bus.SessionConsumersBucket, streamset.MeasureStream}
	for _, bucket := range bus.CopiedBuckets() {
		names = append(names, kvStreamPrefix+bucket)
	}
	configs := map[string]nats.StreamConfig{}
	for _, name := range names {
		configs[name] = h.streamConfig(name)
	}
	return configs
}

// On a bucket of three copies (the session consumers' bucket, which every hold's census reads
// behind its barrier, history 1) whose barrier key is absent at the fit measurement, lower takes a
// byte limit of exactly the stored bytes plus the three-record reserve. The lowering hold ends, and
// a later hold, its own 22-character hold id, reads the bucket behind its barrier three times: each
// barrier put succeeds. The lowering runs as the admin, since at this tree the held grant names no
// update of that bucket's stream; the later hold's reads run under exactly the held grant.
//
// The fault control has a fixture of its own at the one-record boundary: the same bucket, its
// barrier key absent at the fit measurement, and a byte limit of the stored bytes plus one barrier
// record. The correct guard refuses that lowering and leaves the bucket as it was. A fault build
// whose reserve is one record admits it: the later hold's first barrier put stores the key, its
// second is checked one record over the limit and refused by the server, and that read ends
// UNKNOWN, which is what fails this test's first case under that build. Each case logs whether the
// barrier key was present at the fit measurement and every barrier write after it.
func TestTheNextHoldsBarrierPutSucceedsOnAJustLoweredBucket(t *testing.T) {
	bucket := bus.SessionConsumersBucket
	stream := kvStreamPrefix + bucket
	record := streams.BarrierRecordBytes(bucket)
	held := func(context.Context) (natsgrant.OperatorPhase, error) { return natsgrant.OperatorPhaseHeld, nil }

	// fixture is a held-grant cluster with the bucket at three copies and history 1, holding five
	// records and no barrier key, and its measurement as the admin reads it.
	fixture := func(t *testing.T) (*nats.Conn, jetstream.JetStream, *nats.Conn, streamset.Info) {
		cluster, _ := heldGrantCluster(t)
		ctx := rowContext(t)
		adminConn, adminJS := admin(t, cluster)
		kv, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3, History: 1})
		require.NoError(t, err)
		for i := range 5 {
			_, err := kv.Put(ctx, fmt.Sprintf("consumer-%d", i), []byte(strings.Repeat("r", 40)))
			require.NoError(t, err)
		}
		info, found, err := streams.StreamInfo(ctx, adminConn, stream)
		require.NoError(t, err)
		require.True(t, found)
		return adminConn, adminJS, heldOperator(t, cluster), info
	}
	// rowOf is the bucket's stream as read, at byte limit maxBytes: a lowering of that limit alone.
	rowOf := func(info streamset.Info, maxBytes int64) []streamset.Stream {
		row := streamset.Stream{Name: stream, Config: info.Config}
		row.Config.MaxBytes = maxBytes
		return []streamset.Stream{row}
	}
	// laterHold reads the bucket behind the barrier puts times under one new hold id, as a later
	// hold's held reads do, and returns each read's error, logging each write.
	laterHold := func(t *testing.T, operator *nats.Conn, adminJS jetstream.JetStream, puts int) []error {
		hold := nuid.Next()
		var errs []error
		for put := 1; put <= puts; put++ {
			err := ReadBucket(rowContext(t), operator, bucket, hold, func(context.Context) error { return nil })
			s, serr := adminJS.Stream(rowContext(t), stream)
			require.NoError(t, serr)
			info := s.CachedInfo()
			t.Logf("hold %s's barrier write %d: %v; %s holds %d bytes, %d messages, last_seq %d, max_bytes %d",
				hold, put, err, stream, info.State.Bytes, info.State.Msgs, info.State.LastSeq, info.Config.MaxBytes)
			errs = append(errs, err)
		}
		return errs
	}

	t.Run("lowered with the three-record reserve", func(t *testing.T) {
		adminConn, adminJS, operator, info := fixture(t)
		target := int64(info.State.Bytes + 3*record)
		result, err := streams.LowerRows(rowContext(t), adminConn, rowOf(info, target), held)
		require.NoError(t, err, "a lowering that fits with the reserve")
		require.Len(t, result.Readings, 1)
		reading := result.Readings[0]
		t.Logf("fit measurement of %s: %d bytes, %d messages, barrier key present %t; lowered to %d (reserve %d bytes)",
			stream, reading.Bytes, reading.Msgs, reading.BarrierPresent, target, reading.ReserveBytes)
		require.False(t, reading.BarrierPresent, "the fixture's barrier key is present at the fit measurement")
		require.Equal(t, 3*record, reading.ReserveBytes)
		require.True(t, reading.Changed, "the lowering that fits with the reserve was not sent")
		for put, err := range laterHold(t, operator, adminJS, 3) {
			require.NoError(t, err, "the later hold's barrier write %d on the just-lowered %s", put+1, stream)
		}
	})

	t.Run("fault control: a one-record reserve", func(t *testing.T) {
		adminConn, adminJS, operator, info := fixture(t)
		ctx := rowContext(t)
		target := int64(info.State.Bytes + record)
		result, err := streams.LowerRows(ctx, adminConn, rowOf(info, target), held)
		require.ErrorIs(t, err, streams.ErrLowerRefused, "the guard admitted a lowering one barrier record over the stored bytes")
		require.Len(t, result.Readings, 1)
		reading := result.Readings[0]
		t.Logf("fit measurement of %s: %d bytes, barrier key present %t; refused at %d: %v", stream, reading.Bytes, reading.BarrierPresent, target, err)
		require.False(t, reading.BarrierPresent, "the fixture's barrier key is present at the fit measurement")
		require.False(t, reading.Changed)
		s, err := adminJS.Stream(ctx, stream)
		require.NoError(t, err)
		config := s.CachedInfo().Config
		require.Equal(t, info.Config.MaxBytes, config.MaxBytes, "the refused lowering changed %s", stream)

		// The fault build: one record of reserve, so the stored bytes plus one barrier record fit.
		require.LessOrEqual(t, info.State.Bytes+record, uint64(target))
		config.MaxBytes = target
		_, err = adminJS.UpdateStream(ctx, config)
		require.NoError(t, err, "the fault build's lowering")
		errs := laterHold(t, operator, adminJS, 2)
		require.NoError(t, errs[0], "the first barrier write stores the key within the limit")
		requireUnknown(t, errs[1], StepBarrier, "the bucket barrier of "+bucket)
	})
}

// `streams lower` with no --hold prepares and sets a streams-update hold and lowers the
// notification stream from no limit to the route's; the hold stays held and its record is not
// complete, so `hold release` is refused. `streams update --hold` with the same settings then
// completes the record, its journal hold set, lower, update, and `hold release` ends the hold. The
// lower's done entry records the stream's reading and the topology both commands applied. A second
// identical route lowers nothing and the update changes no declared store the released grant reads.
func TestStreamsLowerThenUpdateCompletesOneHold(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	limit := fmt.Sprint(lowerLimit)

	code, stdout, _ := h.streamsRun(nil, "lower", "--stream-max-bytes", limit)
	require.Zero(t, code, "streams lower")
	require.Contains(t, stdout, "streams lower done in hold")
	id := h.row().HoldID
	require.Contains(t, stdout, "streams update --hold "+id)
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.False(t, h.journal(id).Complete, "a lower-only success completed the record")
	reading, ok := h.lowerReadings(id)[bus.Stream]
	require.True(t, ok, "the lower recorded no reading of %s", bus.Stream)
	require.True(t, reading.Changed)
	require.EqualValues(t, lowerLimit, reading.TargetMaxBytes)
	require.EqualValues(t, lowerLimit, h.streamConfig(bus.Stream).MaxBytes)
	done, _ := h.journal(id).Latest(CommandStreamsLower, holdrecord.StateDone)
	binding := streamsBinding(streamset.Settings{Replicas: 3, StreamMaxBytes: lowerLimit})
	require.Equal(t, binding[topologyVersionKey], done.Outputs[topologyVersionKey])
	require.Equal(t, binding[topologyInputsKey], done.Outputs[topologyInputsKey])
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "after a lower alone")
	require.Equal(t, 1, code, "release after a lower-only success")

	code, stdout, _ = h.streamsRun(nil, "update", "--hold", id, "--stream-max-bytes", limit)
	require.Zero(t, code, "streams update after the lower")
	require.Contains(t, stdout, "streams update done in hold "+id)
	require.True(t, h.journal(id).Complete)
	require.Equal(t, []string{"hold set intent", "hold set done", "streams lower intent", "streams lower done",
		"streams update intent", "streams update done"}, h.journalCommands(id))
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the route is done")
	require.Zero(t, code)

	h.awaitStreamLeaders()
	before := h.releasedConfigs()
	code, _, _ = h.streamsRun(nil, "lower", "--stream-max-bytes", limit)
	require.Zero(t, code, "the second route's lower")
	second := h.row().HoldID
	require.NotEqual(t, id, second)
	for store, reading := range h.lowerReadings(second) {
		require.False(t, reading.Changed, "the second route's lower changed %s", store)
	}
	code, _, _ = h.streamsRun(nil, "update", "--hold", second, "--stream-max-bytes", limit)
	require.Zero(t, code, "the second route's update")
	require.Equal(t, before, h.releasedConfigs(), "the second identical route changed a declared store")
	code, _, _ = h.run(actionRelease, "--hold", second, "--reason", "the second route is done")
	require.Zero(t, code)
}

// Once `streams update` completes a streams-update hold, `streams lower --hold` of it is refused at
// its admission (holdrecord.ErrAlreadyDone: the record is complete), writes nothing to the journal
// and lowers no store, though its settings ask the notification stream's lowering. `hold release`
// then ends the hold.
func TestACompletedStreamsUpdateHoldRefusesLower(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()

	code, _, _ := h.streamsRun(nil, "update")
	require.Zero(t, code, "the update-only route")
	id := h.row().HoldID
	require.True(t, h.journal(id).Complete)
	before := h.journalCommands(id)

	code, _, stderr := h.streamsRun(nil, "lower", "--hold", id, "--stream-max-bytes", fmt.Sprint(lowerLimit))
	require.Equal(t, 1, code, "a lower after the update completed the hold")
	require.Contains(t, stderr, holdrecord.ErrAlreadyDone.Error())
	require.Equal(t, before, h.journalCommands(id), "the refused lower wrote to the journal")
	require.LessOrEqual(t, h.streamConfig(bus.Stream).MaxBytes, int64(0), "the refused lower lowered %s", bus.Stream)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the update is done")
	require.Zero(t, code)
}

// `streams update --hold` whose settings differ from the hold's done `streams lower`'s (another
// --stream-max-bytes, so another inputs digest) is refused naming the inputs digest before it
// writes any store: the notification stream keeps the lower's limit, which the update would raise,
// and ENVOY_MEASURE stays absent, which the update would make. Its stop records LeftUnchanged. The
// control is the update with the lower's settings, which completes the hold.
func TestStreamsLowerAndUpdateUseTheSameTopologyInputs(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	limit := fmt.Sprint(lowerLimit)

	code, _, _ := h.streamsRun(nil, "lower", "--stream-max-bytes", limit)
	require.Zero(t, code, "streams lower")
	id := h.row().HoldID

	code, _, stderr := h.streamsRun(nil, "update", "--hold", id, "--stream-max-bytes", fmt.Sprint(2*lowerLimit))
	require.Equal(t, 1, code, "an update with other settings than the lower's")
	require.Contains(t, stderr, topologyInputsKey)
	ops := h.journal(id).Ops
	last := ops[len(ops)-1]
	require.Equal(t, CommandStreamsUpdate+" "+holdrecord.StateStop, last.Command+" "+last.State)
	require.Equal(t, holdrecord.LeftUnchanged, last.Outputs["left"])
	require.EqualValues(t, lowerLimit, h.streamConfig(bus.Stream).MaxBytes, "the refused update wrote %s", bus.Stream)
	h.requireStreamAbsent(streamset.MeasureStream)

	code, stdout, _ := h.streamsRun(nil, "update", "--hold", id, "--stream-max-bytes", limit)
	require.Zero(t, code, "control: the update with the lower's settings")
	require.Contains(t, stdout, "streams update done in hold "+id)
	require.True(t, h.journal(id).Complete)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the route is done")
	require.Zero(t, code)
}
