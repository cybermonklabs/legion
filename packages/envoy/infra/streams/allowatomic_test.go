package streams_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/store"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// atomicRows are a stream row and a bucket row that take atomic batch publishes
// (topology.Store.AllowAtomic): test profiles, not production rows, and neither is ENVOY_MAILBOXES.
// Each copies the table's first row of its kind, but the notification stream, for the topology
// stamps the table gives that row, under a name, subjects and byte limit of its own, and reaches the
// commands through streamset.Row, as each row of the table reaches them through streamset.Declared.
func atomicRows(t *testing.T) []streamset.Stream {
	t.Helper()
	var stream, bucket *topology.Store
	table := topology.Declared()
	for index := range table {
		row := &table[index]
		switch {
		case stream == nil && row.Stream != nil && row.Name() != topology.Stream:
			stream = row
		case bucket == nil && row.Bucket != nil:
			bucket = row
		}
	}
	require.NotNil(t, stream, "the table holds no stream row but the notification stream")
	require.NotNil(t, bucket, "the table holds no bucket row")
	stream.Stream = &nats.StreamConfig{
		Name: "ATOMIC_PROFILE", Subjects: []string{"atomic.profile.>"}, Storage: nats.FileStorage,
		Retention: nats.LimitsPolicy, Discard: nats.DiscardNew, MaxBytes: 1 << 20, Replicas: 1,
	}
	bucket.Bucket = &nats.KeyValueConfig{Bucket: "atomic_profile", Storage: nats.FileStorage, MaxBytes: 1 << 20, Replicas: 1}
	var rows []streamset.Stream
	for _, row := range []*topology.Store{stream, bucket} {
		row.Consumers, row.AllowMsgTTL, row.AllowAtomic = nil, false, true
		rows = append(rows, streamset.Row(*row, streamset.Settings{}))
	}
	return rows
}

// atomicGrant is the held operator's grant with the info, create and update of each of rows, which
// the table does not declare.
func atomicGrant(rows []streamset.Stream) natsgrant.Permissions {
	grant := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	for _, row := range rows {
		grant.Publish = append(grant.Publish, "$JS.API.STREAM.CREATE."+row.Name, "$JS.API.STREAM.UPDATE."+row.Name, "$JS.API.STREAM.INFO."+row.Name)
	}
	return grant
}

// requireAtomic is stream name's info on conn, failing t, naming the step after which it was read,
// unless the server holds the stream with allow_atomic.
func requireAtomic(t *testing.T, conn *nats.Conn, name, after string) streamset.Info {
	t.Helper()
	info, found, err := streams.StreamInfo(t.Context(), conn, name)
	require.NoError(t, err, "read %s after %s", name, after)
	require.True(t, found, "%s is missing after %s", name, after)
	require.True(t, info.AllowAtomicPublish, "%s lost allow_atomic after %s", name, after)
	return info
}

// A stream row and a bucket row that declare atomic batch publishes keep allow_atomic on the server
// through every write the operator's commands send them, each step on both: streams update makes
// each with it; raises each after an admin halved its byte limit, keeping the flag; and stamps
// each after an admin set a stale topology stamp, keeping the flag. streams lower lowers each byte
// limit; the census updates each back without the republish an admin planted, keeping the flag;
// and a new epoch stamps a new stream id on the stream. After each step every store still holds
// allow_atomic and the change the step made. The rows are test profiles (atomicRows).
func TestStreamsKeepADeclaredAllowAtomicThroughEveryWrite(t *testing.T) {
	t.Parallel()
	rows := atomicRows(t)
	c := startCensus(t, atomicGrant(rows))
	ctx := t.Context()
	nc := c.connect(t, operatorInbox, nil)
	held := phase(natsgrant.OperatorPhaseHeld)
	update := func(step, done string) {
		t.Helper()
		report, err := streams.UpdateRows(ctx, nc, rows, held)
		require.NoError(t, err, step)
		require.Zero(t, report.ExitCode(), "%s: %v", step, report.Lines())
		for _, row := range rows {
			require.True(t, slices.ContainsFunc(report.Changes, func(change streams.Finding) bool {
				return change.Stream == row.Name && strings.HasPrefix(change.What, done)
			}), "%s: %s was not %s: %v", step, row.Name, done, report.Lines())
		}
	}
	adminUpdate := func(step string, change func(streamset.Stream, *nats.StreamConfig)) {
		t.Helper()
		for _, row := range rows {
			config := requireAtomic(t, c.admin, row.Name, "the step before "+step).Config
			config.Metadata = maps.Clone(config.Metadata)
			change(row, &config)
			require.NoError(t, streams.Request(ctx, c.admin, "$JS.API.STREAM.UPDATE."+row.Name,
				topology.WireConfig{StreamConfig: config, AllowAtomicPublish: true}, nil), step)
			requireAtomic(t, c.admin, row.Name, step)
		}
	}

	update("the make", "made")
	for _, row := range rows {
		requireAtomic(t, c.admin, row.Name, "its make")
	}

	adminUpdate("the admin's halving", func(_ streamset.Stream, config *nats.StreamConfig) { config.MaxBytes /= 2 })
	update("the raise", "raised")
	for _, row := range rows {
		raised := requireAtomic(t, c.admin, row.Name, "its raise")
		require.Equal(t, row.Config.MaxBytes, raised.Config.MaxBytes, "%s's byte limit after its raise", row.Name)
	}

	adminUpdate("the admin's stale stamp", func(_ streamset.Stream, config *nats.StreamConfig) {
		config.Metadata[topology.VersionMetadataKey] = "stale"
	})
	update("the stamp", "stamped")
	for _, row := range rows {
		stamped := requireAtomic(t, c.admin, row.Name, "its stamp")
		require.Equal(t, row.Config.Metadata[topology.VersionMetadataKey], stamped.Config.Metadata[topology.VersionMetadataKey], "%s's stamp", row.Name)
	}

	lowered := slices.Clone(rows)
	for index := range lowered {
		lowered[index].Config.MaxBytes /= 2
	}
	result, err := streams.LowerRows(ctx, nc, lowered, held)
	require.NoError(t, err)
	require.Len(t, result.Readings, len(lowered))
	for index, row := range lowered {
		require.True(t, result.Readings[index].Changed, "streams lower left %s's byte limit", row.Name)
		after := requireAtomic(t, c.admin, row.Name, "its lowering")
		require.Equal(t, row.Config.MaxBytes, after.Config.MaxBytes, "%s's byte limit after its lowering", row.Name)
	}

	adminUpdate("the admin's republish", func(row streamset.Stream, config *nats.StreamConfig) {
		config.RePublish = &nats.RePublish{Source: config.Subjects[0], Destination: "atomic.republished." + strings.ToLower(row.Name) + ".>"}
	})
	report, err := streams.CensusWithDeclared(ctx, nc, c.input(), append(streamset.Declared(streamset.Settings{}), lowered...))
	require.NoError(t, err)
	for _, failure := range report.Failures {
		require.True(t, slices.ContainsFunc(rows, func(row streamset.Stream) bool { return row.Name == failure.Stream }),
			"the census failed on a store the test did not change: %v", report.Lines())
	}
	for _, row := range rows {
		requireFailureNaming(t, report, row.Name, "republish")
		require.Contains(t, report.Changes, streams.Finding{Stream: row.Name, What: "updated back to the build's configuration, without republish"}, "%v", report.Lines())
		after := requireAtomic(t, c.admin, row.Name, "its census")
		require.Nil(t, after.Config.RePublish, "the census left %s's republish", row.Name)
	}

	stream := rows[0].Name
	before := requireAtomic(t, c.admin, stream, "its census")
	epoch, err := store.NewEpoch(ctx, c.admin, stream)
	require.NoError(t, err)
	require.Equal(t, before.Config.Metadata[bus.StreamIDMetadataKey], epoch.PreviousStreamID)
	after := requireAtomic(t, c.admin, stream, "its new epoch")
	require.Equal(t, epoch.StreamID, after.Config.Metadata[bus.StreamIDMetadataKey], "%s's stream id after its new epoch", stream)
}
