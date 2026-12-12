package streams_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// withRow is rows with change applied to the configuration of the row named name, a test's own
// row in place of the build's.
func withRow(t *testing.T, rows []streamset.Stream, name string, change func(*natsgo.StreamConfig)) []streamset.Stream {
	t.Helper()
	for index := range rows {
		if rows[index].Name == name {
			change(&rows[index].Config)
			return rows
		}
	}
	t.Fatalf("no declared row %s", name)
	return nil
}

// refusedBeforeAnyWrite is the text of update's refusal of a lowering, which it sends before any
// store create or update.
const refusedBeforeAnyWrite = "update stops here, before it sends any store create or update"

// held update refuses to set a byte limit on a store that has none, naming the store and both
// values, before it sends any store create or update: on ENVOY_NOTIFICATIONS, holding 16 KiB at no
// limit, whether the deployment's ENVOY_STREAM_MAX_BYTES would hold what it stores (fitting, 1 MiB)
// or not (overfull, 4 KiB), and on a bucket row, the webhook redelivery bucket's with a test's
// limit of 1 MiB. The fixture makes both at their rows' byte limits and lifts each to none, as a
// store made before the table held one has it. The spent-proof bucket, missing and before that
// bucket in the declared order, is not made, and the notification stream keeps its limit and every
// message. The fault control is the same bucket row, beside a notification stream row at no limit,
// with only the refusal before any write removed (UpdateRowsWithoutTheLoweringGuard): the run
// makes the spent-proof bucket and only then stops at the bucket row, a store write the refusal
// never sends.
func TestStreamsUpdateRefusesUnlimitedToFiniteMaxBytes(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{})
	webhook := "KV_" + bus.WebhookRedeliveryBucket
	for _, name := range []string{bus.Stream, webhook} {
		info, err := h.js.StreamInfo(name)
		require.NoError(t, err)
		unlimited := info.Config
		unlimited.MaxBytes = -1
		_, err = h.js.UpdateStream(&unlimited)
		require.NoError(t, err, "lift %s's byte limit", name)
	}
	payload := make([]byte, 1<<10)
	for range 16 {
		_, err := h.js.Publish("notifications.team.bytes", payload)
		require.NoError(t, err)
	}
	stored, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.LessOrEqual(t, stored.Config.MaxBytes, int64(0), "the fixture's notification stream has a byte limit")
	dpop := "KV_" + bus.DPoPProofBucket
	require.NoError(t, h.js.DeleteKeyValue(bus.DPoPProofBucket))
	bucketRow := func(c *natsgo.StreamConfig) { c.MaxBytes = 1 << 20 }
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	for _, row := range []struct {
		name  string
		limit int64
	}{
		{"fitting", 1 << 20},
		{"overfull", 4 << 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.name == "fitting", uint64(row.limit) > stored.State.Bytes, "the row's limit against the %d stored bytes", stored.State.Bytes)
			rows := withRow(t, streamset.Declared(streamset.Settings{StreamMaxBytes: row.limit}), webhook, bucketRow)
			h.writes.Take(t)
			report, err := streams.UpdateRows(ctx, conn, rows, phase(natsgrant.OperatorPhaseHeld))
			require.NoError(t, err)
			require.Empty(t, report.Unknown)
			require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
			require.Empty(t, h.writes.Take(t), "the refused update sent a store write")
			require.Empty(t, report.Changes, "the refused update changed a store")
			requireFailureNaming(t, report, bus.Stream, fmt.Sprintf("max_bytes is %d (no limit), want %d: %s", stored.Config.MaxBytes, row.limit, refusedBeforeAnyWrite))
			requireFailureNaming(t, report, webhook, "max_bytes is -1 (no limit), want 1048576: "+refusedBeforeAnyWrite)
			info, err := h.js.StreamInfo(bus.Stream)
			require.NoError(t, err)
			require.Equal(t, stored.Config.MaxBytes, info.Config.MaxBytes, "the refused update set a byte limit")
			require.Equal(t, stored.State.Msgs, info.State.Msgs, "the refused update lost a message")
			_, err = h.js.StreamInfo(dpop)
			require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the refused update made %s", dpop)
		})
	}

	rows := withRow(t, streamset.Declared(streamset.Settings{}), webhook, bucketRow)
	rows = withRow(t, rows, bus.Stream, func(c *natsgo.StreamConfig) { c.MaxBytes = -1 })
	h.writes.Take(t)
	report, err := streams.UpdateRowsWithoutTheLoweringGuard(ctx, conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"$JS.API.STREAM.CREATE." + dpop}, h.writes.Take(t), "fault control: %v", report.Lines())
	requireFailureNaming(t, report, webhook, "max_bytes is -1 (no limit), want 1048576")
	t.Logf("fault control, without the refusal before any write: %v", report.Lines())
}

// held update refuses to set a message limit on a store that has none, naming the store and both
// values, before it sends any store create or update: on ENVOY_MEASURE, a stream, with a test's
// row of 100 messages, and on the Legion task bucket with one of 1000. The spent-proof bucket,
// missing and before both in the declared order, is not made, and both keep no message limit. The
// fault control is the same rows with only the refusal before any write removed: the run makes the
// spent-proof bucket and only then stops at the task bucket.
func TestStreamsUpdateRefusesUnlimitedToFiniteMaxMsgs(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{}
	h.makeDeclared(t, settings)
	measure, ok := streamset.Find(streamset.Declared(settings), streamset.MeasureStream)
	require.True(t, ok)
	_, err := h.js.AddStream(&measure.Config)
	require.NoError(t, err)
	dpop := "KV_" + bus.DPoPProofBucket
	require.NoError(t, h.js.DeleteKeyValue(bus.DPoPProofBucket))
	rows := withRow(t, streamset.Declared(settings), streamset.MeasureStream, func(c *natsgo.StreamConfig) { c.MaxMsgs = 100 })
	rows = withRow(t, rows, "KV_"+legiontasks.Bucket, func(c *natsgo.StreamConfig) { c.MaxMsgs = 1000 })
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	h.writes.Take(t)

	report, err := streams.UpdateRows(ctx, conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, h.writes.Take(t), "the refused update sent a store write")
	require.Empty(t, report.Changes, "the refused update changed a store")
	requireFailureNaming(t, report, streamset.MeasureStream, "max_msgs is -1 (no limit), want 100: "+refusedBeforeAnyWrite)
	requireFailureNaming(t, report, "KV_"+legiontasks.Bucket, "max_msgs is -1 (no limit), want 1000: "+refusedBeforeAnyWrite)
	for _, name := range []string{streamset.MeasureStream, "KV_" + legiontasks.Bucket} {
		info, err := h.js.StreamInfo(name)
		require.NoError(t, err)
		require.LessOrEqual(t, info.Config.MaxMsgs, int64(0), "the refused update set %s's message limit", name)
	}
	_, err = h.js.StreamInfo(dpop)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the refused update made %s", dpop)

	report, err = streams.UpdateRowsWithoutTheLoweringGuard(ctx, conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"$JS.API.STREAM.CREATE." + dpop}, h.writes.Take(t), "fault control: %v", report.Lines())
	requireFailureNaming(t, report, "KV_"+legiontasks.Bucket, "max_msgs is -1 (no limit), want 1000")
	t.Logf("fault control, without the refusal before any write: %v", report.Lines())
}

// held update refuses every age decrease, naming the store and both ages, before it sends any
// store create or update: the listener state bucket found at an hour against its row's 20
// minutes, ENVOY_NOTIFICATIONS found with no age limit against the build's, and the session bucket
// against a deployment's ENVOY_SESSION_MAX_AGE of half its age, which update once set. The
// spent-proof bucket, missing, is not made, and every age stays. The fault control is the
// listener state bucket's decrease alone with only the refusal before any write removed: the run
// makes the spent-proof bucket and only then stops at that bucket.
func TestStreamsUpdateRefusesAnAgeDecrease(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{})
	listener := "KV_" + topology.ListenerStateBucket
	row, ok := streamset.Find(streamset.Declared(streamset.Settings{}), listener)
	require.True(t, ok)
	require.NoError(t, h.js.DeleteStream(listener))
	longer := row.Config
	longer.MaxAge = time.Hour
	_, err := h.js.AddStream(&longer)
	require.NoError(t, err)
	notifications, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	declaredAge := notifications.Config.MaxAge
	require.Positive(t, declaredAge, "the build's notification stream has no age limit")
	noAge := notifications.Config
	noAge.MaxAge = 0
	_, err = h.js.UpdateStream(&noAge)
	require.NoError(t, err)
	sessions := "KV_" + bus.SessionBucket
	sessionInfo, err := h.js.StreamInfo(sessions)
	require.NoError(t, err)
	settings := streamset.Settings{SessionMaxAge: sessionInfo.Config.MaxAge / 2}
	dpop := "KV_" + bus.DPoPProofBucket
	require.NoError(t, h.js.DeleteKeyValue(bus.DPoPProofBucket))
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	h.writes.Take(t)

	report, err := streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, h.writes.Take(t), "the refused update sent a store write")
	require.Empty(t, report.Changes, "the refused update changed a store")
	requireFailureNaming(t, report, listener, "max_age is 1h0m0s, want 20m0s: "+refusedBeforeAnyWrite)
	requireFailureNaming(t, report, bus.Stream, fmt.Sprintf("max_age is 0s (no limit), want %s: %s", declaredAge, refusedBeforeAnyWrite))
	requireFailureNaming(t, report, sessions, fmt.Sprintf("max_age is %s, want %s: %s", sessionInfo.Config.MaxAge, settings.SessionMaxAge, refusedBeforeAnyWrite))
	for name, age := range map[string]time.Duration{listener: time.Hour, bus.Stream: 0, sessions: sessionInfo.Config.MaxAge} {
		info, err := h.js.StreamInfo(name)
		require.NoError(t, err)
		require.Equal(t, age, info.Config.MaxAge, "the refused update changed %s's age", name)
	}
	_, err = h.js.StreamInfo(dpop)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the refused update made %s", dpop)

	_, err = h.js.UpdateStream(&notifications.Config)
	require.NoError(t, err, "put the notification stream's age back for the fault control")
	h.writes.Take(t)
	report, err = streams.UpdateRowsWithoutTheLoweringGuard(ctx, conn, streamset.Declared(streamset.Settings{}), phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"$JS.API.STREAM.CREATE." + dpop}, h.writes.Take(t), "fault control: %v", report.Lines())
	requireFailureNaming(t, report, listener, "max_age is 1h0m0s, want 20m0s")
	t.Logf("fault control, without the refusal before any write: %v", report.Lines())
}

// revisionsConsumer is Dispatch's durable on ENVOY_CI_REVISIONS as topology.Declared declares it,
// following its stream's copies, as a lone server holds it.
func revisionsConsumer(t *testing.T) natsgo.ConsumerConfig {
	t.Helper()
	for _, store := range topology.Declared() {
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				config := consumer.Config
				config.Replicas = 0
				return config
			}
		}
	}
	t.Fatalf("topology.Declared declares no %s", topology.DispatchCIRevisionsDurable)
	return natsgo.ConsumerConfig{}
}

// The census keeps Dispatch's durable on ENVOY_CI_REVISIONS, taking its shape from
// topology.Declared (DeclaredConsumers): in fixed mode under its own name,
// dispatch-ci-revisions, and in fresh mode under the fresh name dispatch-ci-revisions~<nuid> that
// Dispatch's selection record names; it removes, naming it, a fresh form no record names, a
// crashed create's orphan. Control: a census whose declared consumers leave the table's shape out
// removes the durable, naming it.
func TestTheCensusKeepsDispatchsRevisionsDurable(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	durable := revisionsConsumer(t)
	_, err := c.js.AddConsumer(topology.CIRevisionsStream, &durable)
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, c.consumers(t, topology.CIRevisionsStream), topology.DispatchCIRevisionsDurable, "the census removed the fixed-mode durable")

	recorded, orphan := revisionsConsumer(t), revisionsConsumer(t)
	recorded.Durable = topology.DispatchCIRevisionsDurable + "~" + nuid.Next()
	orphan.Durable = topology.DispatchCIRevisionsDurable + "~" + nuid.Next()
	for _, config := range []natsgo.ConsumerConfig{recorded, orphan} {
		_, err := c.js.AddConsumer(topology.CIRevisionsStream, &config)
		require.NoError(t, err)
	}
	in := c.input()
	in.RecordedFreshNames = func(context.Context) (map[string][]string, map[string]string, error) {
		return map[string][]string{"session": {c.listenerFresh}, "dispatch": {recorded.Durable}}, nil, nil
	}
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	requireConsumerFailure(t, report, topology.CIRevisionsStream, orphan.Durable, "no selection record names")
	left := c.consumers(t, topology.CIRevisionsStream)
	require.Contains(t, left, recorded.Durable, "the census removed the fresh-mode durable its selection record names")
	require.NotContains(t, left, orphan.Durable, "the census kept a fresh form no selection record names")
	require.Contains(t, left, topology.DispatchCIRevisionsDurable)

	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool {
		return shape.Stream == topology.CIRevisionsStream && !shape.Ordered
	})
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireConsumerFailure(t, report, topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, "matches no declared consumer")
	require.NotContains(t, c.consumers(t, topology.CIRevisionsStream), topology.DispatchCIRevisionsDurable, "control: a census without the table's shape kept the durable")
}

// catchupConsumer is the catch-up service's durable on ENVOY_NOTIFICATIONS as topology.Declared
// declares it, following its stream's copies, as a lone server holds it.
func catchupConsumer(t *testing.T) natsgo.ConsumerConfig {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() != bus.Stream {
			continue
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == topology.CatchupRetirementsDurable {
				config := consumer.Config
				config.Replicas = 0
				return config
			}
		}
	}
	t.Fatalf("topology.Declared declares no %s on %s", topology.CatchupRetirementsDurable, bus.Stream)
	return natsgo.ConsumerConfig{}
}

// The census keeps the catch-up service's durable on ENVOY_NOTIFICATIONS in its row's shape,
// taking that shape from topology.Declared (DeclaredConsumers): one shape of it is declared, and a
// census of a hub holding the durable is clean and leaves it. The hub renders its users' allow
// lists alone (hubConfig), so the held operator's deny of the durable's delete, which natsgrant's
// TestEveryGrantDeniesTheCatchupDurablesDelete holds, is not what keeps it here. Control: a census
// whose declared consumers leave the table's shape out removes the durable, naming it.
func TestTheCensusKeepsTheCatchupDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	durable := catchupConsumer(t)
	_, err := c.js.AddConsumer(bus.Stream, &durable)
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)
	in := c.input()
	shaped := func(shape streams.ConsumerShape) bool {
		return shape.Stream == bus.Stream && shape.Name == topology.CatchupRetirementsDurable
	}
	require.Len(t, slices.DeleteFunc(slices.Clone(in.Consumers), func(shape streams.ConsumerShape) bool { return !shaped(shape) }), 1,
		"DeclaredConsumers holds other than one shape of %s", topology.CatchupRetirementsDurable)

	report, err := streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, c.consumers(t, bus.Stream), topology.CatchupRetirementsDurable, "the census removed the catch-up durable in its row's shape")

	in.Consumers = slices.DeleteFunc(in.Consumers, shaped)
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireConsumerFailure(t, report, bus.Stream, topology.CatchupRetirementsDurable, "matches no declared consumer")
	require.NotContains(t, c.consumers(t, bus.Stream), topology.CatchupRetirementsDurable, "control: a census without the table's shape kept the durable")
}

// held update, as the operator under natsgrant.Operator(OperatorPhaseHeld), makes the missing
// ENVOY_CI_REVISIONS and listener state bucket with every setting their rows of topology.Declared
// declare, at the deployment's copies, each with both topology stamps, and ENVOY_MEASURE, one
// create each. A store that needs no raise and carries an older topology version, the notification
// stream, it stamps with one update that keeps its envoy_stream_id and an unrelated metadata key.
// It then raises ENVOY_CI_REVISIONS found at a finite byte limit below its row's to the row's, with
// one update that keeps an envoy_stream_id and an unrelated metadata key beside the stamps, and a
// third update finds nothing to make, raise or stamp and sends nothing.
func TestHeldStreamsUpdateMakesTheTopologyStores(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{}
	h.makeDeclared(t, settings)
	listener := "KV_" + topology.ListenerStateBucket
	require.NoError(t, h.js.DeleteStream(topology.CIRevisionsStream))
	require.NoError(t, h.js.DeleteStream(listener))
	notifications, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	older := notifications.Config
	older.Metadata = maps.Clone(notifications.Config.Metadata)
	older.Metadata[topology.VersionMetadataKey] = "1"
	older.Metadata["owner"] = "operations"
	streamID := older.Metadata[bus.StreamIDMetadataKey]
	require.NotEmpty(t, streamID, "the fixture's notification stream carries no %s", bus.StreamIDMetadataKey)
	_, err = h.js.UpdateStream(&older)
	require.NoError(t, err)
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	h.writes.Take(t)

	report, err := streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{
		"$JS.API.STREAM.UPDATE." + bus.Stream,
		"$JS.API.STREAM.CREATE." + listener,
		"$JS.API.STREAM.CREATE." + streamset.MeasureStream,
		"$JS.API.STREAM.CREATE." + topology.CIRevisionsStream,
	}, h.writes.Take(t))
	require.Contains(t, strings.Join(report.Lines(), "\n"), fmt.Sprintf("CHANGED %s: stamped: metadata.%s is %q, want %q", bus.Stream, topology.VersionMetadataKey, "1", topology.Version))
	stamped, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, topology.Version, stamped.Config.Metadata[topology.VersionMetadataKey], "update left the notification stream's older version")
	require.Equal(t, topology.InputsDigest(topology.DefaultInputs()), stamped.Config.Metadata[topology.InputsMetadataKey])
	require.Equal(t, streamID, stamped.Config.Metadata[bus.StreamIDMetadataKey], "the stamp changed the stream id")
	require.Equal(t, "operations", stamped.Config.Metadata["owner"], "the stamp dropped an unrelated metadata key")
	require.True(t, notifications.Created.Equal(stamped.Created), "the stamp made the notification stream again")
	require.Equal(t, notifications.Config.MaxBytes, stamped.Config.MaxBytes, "the stamp changed a limit")
	declared := streamset.Declared(settings)
	for _, store := range topology.Declared() {
		row, ok := streamset.Find(declared, store.Name())
		require.True(t, ok, "the declared set lacks %s", store.Name())
		info, err := h.js.StreamInfo(store.Name())
		require.NoError(t, err, "update did not make %s", store.Name())
		require.Empty(t, streamset.Drift(row, streamset.Info{StreamInfo: *info}), "update made %s unlike its row", store.Name())
		for key, value := range store.Config().Metadata {
			require.Equal(t, value, info.Config.Metadata[key], "%s's metadata %s", store.Name(), key)
		}
	}
	revisions, err := h.js.StreamInfo(topology.CIRevisionsStream)
	require.NoError(t, err)
	revisionsRow, _ := streamset.Find(declared, topology.CIRevisionsStream)
	require.Equal(t, natsgo.InterestPolicy, revisions.Config.Retention)
	require.Equal(t, natsgo.DiscardNew, revisions.Config.Discard)
	require.Equal(t, revisionsRow.Config.MaxBytes, revisions.Config.MaxBytes)
	require.Equal(t, topology.Version, revisions.Config.Metadata[topology.VersionMetadataKey])
	require.Equal(t, revisionsRow.Config.Metadata[topology.InputsMetadataKey], revisions.Config.Metadata[topology.InputsMetadataKey])
	require.NotEmpty(t, revisions.Config.Metadata[topology.InputsMetadataKey])
	state, err := h.js.StreamInfo(listener)
	require.NoError(t, err)
	require.Equal(t, int64(1), state.Config.MaxMsgsPerSubject, "the listener state bucket's history")
	require.Equal(t, 20*time.Minute, state.Config.MaxAge, "the listener state bucket's age")
	require.Equal(t, natsgo.FileStorage, state.Config.Storage)

	lowered := revisions.Config
	lowered.MaxBytes = 1 << 30
	lowered.Metadata = maps.Clone(revisions.Config.Metadata)
	lowered.Metadata["owner"] = "operations"
	lowered.Metadata[bus.StreamIDMetadataKey] = "kept-id"
	_, err = h.js.UpdateStream(&lowered)
	require.NoError(t, err)
	h.writes.Take(t)
	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + topology.CIRevisionsStream}, h.writes.Take(t))
	require.Contains(t, strings.Join(report.Lines(), "\n"), fmt.Sprintf("CHANGED %s: raised: max_bytes is %d, want %d", topology.CIRevisionsStream, int64(1<<30), revisionsRow.Config.MaxBytes))
	raised, err := h.js.StreamInfo(topology.CIRevisionsStream)
	require.NoError(t, err)
	require.Equal(t, revisionsRow.Config.MaxBytes, raised.Config.MaxBytes, "update did not raise the byte limit")
	require.Equal(t, "operations", raised.Config.Metadata["owner"], "update dropped an unrelated metadata key")
	require.Equal(t, "kept-id", raised.Config.Metadata[bus.StreamIDMetadataKey], "update dropped the stream id")
	require.Equal(t, topology.Version, raised.Config.Metadata[topology.VersionMetadataKey], "update dropped a topology stamp")
	require.Equal(t, revisionsRow.Config.Metadata[topology.InputsMetadataKey], raised.Config.Metadata[topology.InputsMetadataKey], "update dropped a topology stamp")

	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, h.writes.Take(t), "a third update sent a write")
}
