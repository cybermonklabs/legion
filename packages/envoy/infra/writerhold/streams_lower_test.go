package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// lowerLimit is the notification stream's byte limit the lower tests' routes apply, 64 MiB: the
// seeded stream holds its row's, far above it, so `streams update` alone refuses it as a lowering,
// and `streams lower` takes it, the stream holding nothing.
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

// fillBucket puts records in bucket as the operator under a hold of no steps
// (asOperatorWithoutTheSteps) until its stream stores exactly bytes, with no barrier key. Each
// record takes its subject, its value and the server's record overhead, which the first record
// measures, so the last record is sized to the byte.
func (h *heldStack) fillBucket(bucket string, bytes uint64) {
	h.t.Helper()
	const chunk = 512 << 10
	stream := kvStreamPrefix + bucket
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		js, err := jetstream.New(nc)
		require.NoError(h.t, err)
		kv, err := js.KeyValue(ctx, bucket)
		require.NoError(h.t, err, "open %s", bucket)
		stored := func() uint64 {
			info, found, err := streams.StreamInfo(ctx, nc, stream)
			require.NoError(h.t, err, "read %s", stream)
			require.True(h.t, found, "%s is absent", stream)
			return info.State.Bytes
		}
		put := func(key string, size uint64) {
			_, err := kv.Put(ctx, key, []byte(strings.Repeat("f", int(size))))
			require.NoError(h.t, err, "put %s in %s", key, bucket)
		}
		subject := func(key string) uint64 { return uint64(len("$KV." + bucket + "." + key)) }
		before := stored()
		require.Less(h.t, before+chunk, bytes, "%s holds too much to fill to %d bytes", stream, bytes)
		first := "fill-0000"
		put(first, 1)
		overhead := stored() - before - subject(first) - 1
		for i := 1; ; i++ {
			have := stored()
			require.LessOrEqual(h.t, have, bytes, "%s holds more than %d bytes", stream, bytes)
			if have == bytes {
				break
			}
			key := fmt.Sprintf("fill-%04d", i)
			record := subject(key) + overhead
			left := bytes - have
			require.Greater(h.t, left, record, "%s is %d bytes short, less than one record", stream, left)
			if left > chunk+2*record {
				put(key, chunk)
				continue
			}
			put(key, left-record)
		}
		h.t.Logf("%s holds %d bytes; one record's overhead is %d bytes beside its subject and value", stream, stored(), overhead)
	})
}

// laterHold sets a new streams-update hold with `hold set`, reads bucket behind its barrier puts
// times under that hold's id on the operator's held connection, as a held command's read of a
// bucket does (ReadBucket), and logs each barrier write with the bucket's state after it. It
// returns the hold's id and each read's error, and leaves the hold set.
func (h *heldStack) laterHold(bucket string, puts int) (string, []error) {
	h.t.Helper()
	h.awaitStreamLeaders()
	code, _, _ := h.run(actionSet, "--workflow", string(holdrecord.WorkflowStreamsUpdate), "--reason", "the later hold")
	require.Zero(h.t, code, "the later hold's set")
	id := h.row().HoldID
	require.Equal(h.t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	stream := kvStreamPrefix + bucket
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer nc.Close()
	var errs []error
	for put := 1; put <= puts; put++ {
		err := ReadBucket(rowContext(h.t), nc, bucket, id, func(context.Context) error { return nil })
		info, found, infoErr := streams.StreamInfo(rowContext(h.t), nc, stream)
		require.NoError(h.t, infoErr)
		require.True(h.t, found, "%s is absent", stream)
		h.t.Logf("hold %s's barrier write %d: %v; %s holds %d bytes, %d messages, last_seq %d, max_bytes %d",
			id, put, err, stream, info.State.Bytes, info.State.Msgs, info.State.LastSeq, info.Config.MaxBytes)
		errs = append(errs, err)
	}
	return id, errs
}

// barrierKeys reads, as the operator under the held grant, the hold barrier records bucket holds:
// the value of its one fixed key, hold.barrier, the records stored on that key, and the subjects
// stored under hold.barrier.>, the per-hold keys a barrier of another build would leave, each from
// the subjects a STREAM.INFO filtered to them lists.
func (h *heldStack) barrierKeys(bucket string) (value string, fixed, perHold uint64) {
	h.t.Helper()
	ctx := rowContext(h.t)
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(h.t, err)
	defer nc.Close()
	value, err = lastBySubject(ctx, nc, bucket, kvrecords.HoldBarrierKey)
	require.NoError(h.t, err, "read %s's barrier key", bucket)
	stream := kvStreamPrefix + bucket
	key := "$KV." + bucket + "." + kvrecords.HoldBarrierKey
	for _, filter := range []string{key, key + ".>"} {
		var info streamset.Info
		request := struct {
			SubjectsFilter string `json:"subjects_filter"`
		}{filter}
		require.NoError(h.t, streams.Request(ctx, nc, "$JS.API.STREAM.INFO."+stream, request, &info), "read %s's subjects %s", stream, filter)
		if filter == key {
			fixed = info.State.Subjects[key]
		} else {
			perHold = uint64(len(info.State.Subjects))
		}
	}
	return value, fixed, perHold
}

// On a bucket of three copies whose barrier key is absent at the fit measurement (the session
// consumers' bucket, which every hold's census reads behind its barrier, history 1), the post-cut
// route lowers the byte limit to its row's with exactly the stored bytes plus the three-record
// reserve: `streams lower` with no --hold sets its streams-update hold and lowers the bucket from no
// limit to its row's, `streams update --hold` completes the record, and `hold release` ends the
// hold. A later hold, set by `hold set` under its own 22-character hold id, reads the bucket behind
// its barrier three times on the operator's held connection: each barrier put succeeds, and the
// bucket then holds one hold.barrier record, holding that hold's id, and no per-hold barrier key.
// `hold release` ends that hold.
//
// The fault control has a fixture of its own at the one-record boundary: the same bucket, its
// barrier key absent at the fit measurement, holding its row's byte limit less one barrier record.
// The route's `streams lower` refuses that lowering naming the store, its stop records the run
// unchanged, and `hold release` ends the hold over that stop with the bucket as it was. A fault
// build whose reserve is one record admits that lowering, which the operator makes here under a
// hold of no steps: the later hold's first barrier put stores the key, its second is checked one
// record over the limit and refused by the server, and that read ends UNKNOWN, which is what fails
// the first case under that build. Each case logs whether the barrier key was present at the fit
// measurement and every barrier write after it.
func TestTheNextHoldsBarrierPutSucceedsOnAJustLoweredBucket(t *testing.T) {
	bucket := bus.SessionConsumersBucket
	stream := kvStreamPrefix + bucket
	record := streams.BarrierRecordBytes(bucket)
	row, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 3}), stream)
	require.True(t, ok, "%s is no declared row", stream)
	require.Positive(t, row.Config.MaxBytes, "%s's row sets no byte limit", stream)
	limit := uint64(row.Config.MaxBytes)

	// fixture is a stack whose protected streams are seeded, the bucket at three copies, history 1
	// and no byte limit, holding exactly its row's byte limit less room bytes and no barrier key.
	// The seed makes the bucket at its row's byte limit, so the fixture lifts it to none, as a
	// bucket made before the table held one has it.
	fixture := func(t *testing.T, room uint64) *heldStack {
		h := newHeldStack(t)
		h.seedProtectedStreams()
		h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
			js, err := jetstream.New(nc)
			require.NoError(t, err)
			s, err := js.Stream(ctx, stream)
			require.NoError(t, err)
			config := s.CachedInfo().Config
			config.MaxBytes = -1
			_, err = js.UpdateStream(ctx, config)
			require.NoError(t, err, "setup: lift %s's byte limit", stream)
		})
		h.fillBucket(bucket, limit-room)
		config := h.streamConfig(stream)
		require.Equal(t, 3, config.Replicas, "the seeded %s's copies", stream)
		require.LessOrEqual(t, config.MaxBytes, int64(0), "the seeded %s has a byte limit", stream)
		return h
	}

	t.Run("lowered with the three-record reserve", func(t *testing.T) {
		h := fixture(t, 3*record)
		code, _, _ := h.streamsRun(nil, "lower")
		require.Zero(t, code, "streams lower of %s to its row with exactly the reserve left", stream)
		id := h.row().HoldID
		reading, ok := h.lowerReadings(id)[stream]
		require.True(t, ok, "the lower recorded no reading of %s", stream)
		t.Logf("fit measurement of %s: %d bytes, %d messages, barrier key present %t; lowered to %d (reserve %d bytes)",
			stream, reading.Bytes, reading.Msgs, reading.BarrierPresent, reading.TargetMaxBytes, reading.ReserveBytes)
		require.False(t, reading.BarrierPresent, "the fixture's barrier key is present at the fit measurement")
		require.Equal(t, 3*record, reading.ReserveBytes)
		require.Equal(t, limit-3*record, reading.Bytes, "the fit measurement of %s", stream)
		require.True(t, reading.Changed, "the lowering that fits with the reserve was not sent")
		code, _, _ = h.streamsRun(nil, "update", "--hold", id)
		require.Zero(t, code, "streams update after the lower")
		code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the route is done")
		require.Zero(t, code, "release of the route's hold")
		require.EqualValues(t, limit, h.streamConfig(stream).MaxBytes, "the route left %s at another byte limit", stream)

		later, errs := h.laterHold(bucket, 3)
		require.NotEqual(t, id, later)
		for put, err := range errs {
			require.NoError(t, err, "the later hold's barrier write %d on the just-lowered %s", put+1, stream)
		}
		value, fixed, perHold := h.barrierKeys(bucket)
		require.Equal(t, later, value, "%s's barrier key holds another hold's id", stream)
		require.EqualValues(t, 1, fixed, "%s's barrier key's records", stream)
		require.Zero(t, perHold, "%s holds a per-hold barrier key", stream)
		code, _, _ = h.run(actionRelease, "--hold", later, "--reason", "the later hold read the bucket")
		require.Zero(t, code, "release of the later hold")
	})

	t.Run("fault control: a one-record reserve", func(t *testing.T) {
		h := fixture(t, record)
		code, _, stderr := h.streamsRun(nil, "lower")
		require.Equal(t, 1, code, "the guard admitted a lowering one barrier record over the stored bytes")
		require.Contains(t, stderr, stream)
		require.Contains(t, stderr, streams.ErrLowerRefused.Error())
		id := h.row().HoldID
		ops := h.journal(id).Ops
		last := ops[len(ops)-1]
		require.Equal(t, CommandStreamsLower+" "+holdrecord.StateStop, last.Command+" "+last.State)
		require.Equal(t, holdrecord.LeftUnchanged, last.Outputs["left"])
		code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the refused lower changed nothing")
		require.Zero(t, code, "release over the unchanged stop")
		require.LessOrEqual(t, h.streamConfig(stream).MaxBytes, int64(0), "the refused lowering changed %s", stream)

		// The fault build: one record of reserve, so the stored bytes plus one barrier record fit.
		h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
			js, err := jetstream.New(nc)
			require.NoError(t, err)
			s, err := js.Stream(ctx, stream)
			require.NoError(t, err)
			config := s.CachedInfo().Config
			require.Equal(t, limit-record, s.CachedInfo().State.Bytes)
			config.MaxBytes = int64(limit)
			_, err = js.UpdateStream(ctx, config)
			require.NoError(t, err, "the fault build's lowering")
		})
		later, errs := h.laterHold(bucket, 2)
		require.NoError(t, errs[0], "the first barrier write stores the key within the limit")
		requireUnknown(t, errs[1], StepBarrier, "the bucket barrier of "+bucket)
		code, _, _ = h.run(actionRelease, "--hold", later, "--reason", "the fault build's later hold")
		require.Zero(t, code, "release of the later hold")
	})
}

// `streams lower` with no --hold prepares and sets a streams-update hold and lowers the
// notification stream from its row's byte limit, as seeded, to the route's; the hold stays held
// and its record is not complete, so its output names `streams update --hold` as the next step
// and never release, and `hold release` is refused. `streams update --hold` with the same settings
// then completes the record, its journal hold set, lower, update, names release as the next step,
// and `hold release` ends the hold. The lower's done entry records the stream's reading and the
// binding both commands applied: topology.Version, topology.InputsDigest of the session age, the
// copies and the stream byte limit. A second identical route lowers nothing and the update changes
// no declared store the released grant reads.
func TestStreamsLowerThenUpdateCompletesOneHold(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	limit := fmt.Sprint(lowerLimit)

	code, stdout, _ := h.streamsRun(nil, "lower", "--stream-max-bytes", limit)
	require.Zero(t, code, "streams lower")
	require.Contains(t, stdout, "streams lower done in hold")
	id := h.row().HoldID
	require.Contains(t, stdout, "run envoy-infra streams update --hold "+id+" next")
	require.NotContains(t, stdout, "hold release", "a lower that does not complete the hold names release as a next step")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.False(t, h.journal(id).Complete, "a lower-only success completed the record")
	reading, ok := h.lowerReadings(id)[bus.Stream]
	require.True(t, ok, "the lower recorded no reading of %s", bus.Stream)
	require.True(t, reading.Changed)
	require.EqualValues(t, lowerLimit, reading.TargetMaxBytes)
	require.EqualValues(t, lowerLimit, h.streamConfig(bus.Stream).MaxBytes)
	done, _ := h.journal(id).Latest(CommandStreamsLower, holdrecord.StateDone)
	binding := streamsBinding(streamset.Settings{Replicas: 3, StreamMaxBytes: lowerLimit})
	require.Equal(t, map[string]string{
		topologyVersionKey: topology.Version,
		topologyInputsKey:  topology.InputsDigest(topology.DefaultInputs()),
		replicasKey:        "3",
		streamMaxBytesKey:  limit,
	}, binding, "the binding is the table's version, its inputs' digest and the two settings")
	for key, value := range binding {
		require.Equal(t, value, done.Outputs[key], "the done %s's %s", CommandStreamsLower, key)
	}
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "after a lower alone")
	require.Equal(t, 1, code, "release after a lower-only success")

	code, stdout, _ = h.streamsRun(nil, "update", "--hold", id, "--stream-max-bytes", limit)
	require.Zero(t, code, "streams update after the lower")
	require.Contains(t, stdout, "streams update done in hold "+id+": release it with envoy-infra hold release --hold "+id)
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
	seeded := h.streamConfig(bus.Stream).MaxBytes
	require.Greater(t, seeded, int64(lowerLimit), "the seeded %s's byte limit is not above the lower's", bus.Stream)

	code, _, stderr := h.streamsRun(nil, "lower", "--hold", id, "--stream-max-bytes", fmt.Sprint(lowerLimit))
	require.Equal(t, 1, code, "a lower after the update completed the hold")
	require.Contains(t, stderr, holdrecord.ErrAlreadyDone.Error())
	require.Equal(t, before, h.journalCommands(id), "the refused lower wrote to the journal")
	require.Equal(t, seeded, h.streamConfig(bus.Stream).MaxBytes, "the refused lower lowered %s", bus.Stream)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the update is done")
	require.Zero(t, code)
}

// `streams update --hold` whose binding differs from the hold's done `streams lower`'s is refused
// naming the key that differs, before it writes any store: another --session-max-age, so another
// topology.InputsDigest, and, separately, another --stream-max-bytes. After each, the notification
// stream keeps the lower's limit, which the update would raise, and ENVOY_MEASURE stays absent,
// which the update would make, and the update's stop records LeftUnchanged. The control is the
// update with the lower's settings, which completes the hold.
func TestStreamsLowerAndUpdateUseTheSameTopologyInputs(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	limit := fmt.Sprint(lowerLimit)

	code, _, _ := h.streamsRun(nil, "lower", "--stream-max-bytes", limit)
	require.Zero(t, code, "streams lower")
	id := h.row().HoldID

	for _, mismatch := range []struct {
		key  string
		args []string
	}{
		{topologyInputsKey, []string{"--stream-max-bytes", limit, "--session-max-age", "3h"}},
		{streamMaxBytesKey, []string{"--stream-max-bytes", fmt.Sprint(2 * lowerLimit)}},
	} {
		code, _, stderr := h.streamsRun(nil, append([]string{"update", "--hold", id}, mismatch.args...)...)
		require.Equal(t, 1, code, "an update with another %s than the lower's", mismatch.key)
		require.Contains(t, stderr, mismatch.key)
		ops := h.journal(id).Ops
		last := ops[len(ops)-1]
		require.Equal(t, CommandStreamsUpdate+" "+holdrecord.StateStop, last.Command+" "+last.State)
		require.Equal(t, holdrecord.LeftUnchanged, last.Outputs["left"])
		require.EqualValues(t, lowerLimit, h.streamConfig(bus.Stream).MaxBytes, "the refused update wrote %s", bus.Stream)
		h.requireStreamAbsent(streamset.MeasureStream)
	}

	code, stdout, _ := h.streamsRun(nil, "update", "--hold", id, "--stream-max-bytes", limit)
	require.Zero(t, code, "control: the update with the lower's settings")
	require.Contains(t, stdout, "streams update done in hold "+id)
	require.True(t, h.journal(id).Complete)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the route is done")
	require.Zero(t, code)
}
