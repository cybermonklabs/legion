package store

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// A real data restore whose original DATA no longer hashes to the authenticated value is left
// intact, named as restored but unverified, and prints no restore success. This uses the actual
// archive verifier, not a Change.Verify that returns an expected STREAM.INFO.
func TestRestoreVerifiesBeforeReportingSuccess(t *testing.T) {
	t.Parallel()
	nc, js := loneHub(t)
	row := rowNamed(t, topology.Stream)
	makeStores(t, js, []topology.Store{row}, 1)
	writeMessages(t, js, row, 3)
	previous := streamID(t, js, row.Name())
	fake := newFakeStorage(t)
	ref := archiveOf(t, nc, fake.storage(), outRegionBucket, row.Name())
	path := filepath.Join(t.TempDir(), "archive"+archiveSuffix)
	_, err := download(testwait.Context(t), fake.storage(), ref, path)
	require.NoError(t, err)
	archive, err := readArchive(path, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, js.DeleteStream(row.Name()))
	// Plant the post-staging hash fault without corrupting the bytes the server must restore.
	archive.meta.SHA256 = strings.Repeat("0", 64)
	var out bytes.Buffer
	_, _, err = restoreUnpacked(testwait.Context(t), nc, archive, restoreOptions{archive: ref}, &out)
	require.ErrorContains(t, err, "not the sha256 its backup recorded")
	var left *writerhold.Left
	require.ErrorAs(t, err, &left)
	require.Contains(t, left.What, "restored but unverified; requested new stream id ")
	require.NotContains(t, out.String(), RestoreEvent)
	info, err := js.StreamInfo(row.Name())
	require.NoError(t, err, "verification must preserve the restored stream")
	require.Equal(t, uint64(3), info.State.Msgs)
	require.Equal(t, uint64(3), info.State.LastSeq)
	require.NotEqual(t, previous, info.Config.Metadata[bus.StreamIDMetadataKey])
}

// A failed immediate verification stops the complete-run machinery at that store. Earlier
// verified stores, the restored-but-unverified store's requested new id, and every unstarted
// store remain in the stop evidence; no later archive is restored.
func TestRestoreVerificationStopRetainsTheCompleteRunAccount(t *testing.T) {
	t.Parallel()
	nc, js := loneHub(t)
	rows := backedUpRows()
	require.GreaterOrEqual(t, len(rows), 3)
	makeStores(t, js, rows, 1)
	for _, row := range rows {
		writeMessages(t, js, row, 2)
	}
	fake := newFakeStorage(t)
	_, err := Backup(testwait.Context(t), nc, fake.storage(), BackupOptions{
		Destinations: []string{outRegionBucket}, Prefix: "complete", Started: time.Now(), RunID: "verify-stop",
	}, io.Discard)
	require.NoError(t, err)
	run, err := stageNewestRun(testwait.Context(t), fake.storage(), RestoreRunOptions{
		Bucket: outRegionBucket, ManifestPrefix: "complete/manifests/", LostAt: time.Now(),
	}, t.TempDir())
	require.NoError(t, err)
	for _, row := range rows {
		require.NoError(t, js.DeleteStream(row.Name()))
	}
	run.stores[1].archive.meta.SHA256 = strings.Repeat("0", 64)
	var out bytes.Buffer
	_, _, err = restoreStores(testwait.Context(t), nc, run, false, 0, &out)
	require.ErrorContains(t, err, "not the sha256 its backup recorded")
	var left *writerhold.Left
	require.ErrorAs(t, err, &left)
	require.Contains(t, left.What, rows[0].Name()+" restored under the new stream id ")
	require.Contains(t, left.What, rows[1].Name()+" restored but unverified; requested new stream id ")
	require.Contains(t, left.What, "(not confirmed)")
	var unstarted []string
	for _, row := range rows[2:] {
		unstarted = append(unstarted, row.Name())
		_, readErr := js.StreamInfo(row.Name())
		require.Error(t, readErr, "the later archive %s was started", row.Name())
	}
	require.Contains(t, left.What, "not started: "+strings.Join(unstarted, ", "))
	require.Equal(t, 1, strings.Count(out.String(), `"event":"`+RestoreEvent+`"`))
}

// TestRestoreStoresUsesExactPlannedIDsAndRestartOwnership proves that stageRun assigns fresh
// planned_stream_id.<store> values distinct from archive IDs, restoreStores restores using those
// exact planned IDs, and restart ownership deletes only intent-owned targets while refusing any
// unowned target (including an empty unowned store) before any deletion.
func TestRestoreStoresUsesExactPlannedIDsAndRestartOwnership(t *testing.T) {
	t.Parallel()
	nc, js := loneHub(t)
	rows := backedUpRows()
	require.GreaterOrEqual(t, len(rows), 2)
	makeStores(t, js, rows, 1)
	for _, row := range rows {
		writeMessages(t, js, row, 2)
	}
	fake := newFakeStorage(t)
	_, err := Backup(testwait.Context(t), nc, fake.storage(), BackupOptions{
		Destinations: []string{outRegionBucket}, Prefix: "planned", Started: time.Now(), RunID: "planned-run",
	}, io.Discard)
	require.NoError(t, err)
	run, err := stageNewestRun(testwait.Context(t), fake.storage(), RestoreRunOptions{
		Bucket: outRegionBucket, ManifestPrefix: "planned/manifests/", LostAt: time.Now(),
	}, t.TempDir())
	require.NoError(t, err)
	inputs := run.inputs(false)
	owned := map[string][]string{}
	for _, s := range run.stores {
		prev := s.archive.request.Config.Metadata[bus.StreamIDMetadataKey]
		require.NotEmpty(t, s.plannedID)
		require.NotEqual(t, prev, s.plannedID)
		require.Equal(t, s.plannedID, inputs["planned_stream_id."+s.entry.Store])
		owned[s.entry.Store] = []string{s.plannedID}
	}
	for _, row := range rows {
		require.NoError(t, js.DeleteStream(row.Name()))
	}
	restored, _, err := restoreStores(testwait.Context(t), nc, run, false, 0, io.Discard)
	require.NoError(t, err)
	for i, one := range restored {
		require.Equal(t, run.stores[i].plannedID, one.StreamID)
		require.Equal(t, one.StreamID, streamID(t, js, one.Store))
	}

	restartRun, err := stageNewestRun(testwait.Context(t), fake.storage(), RestoreRunOptions{
		Bucket: outRegionBucket, ManifestPrefix: "planned/manifests/", LostAt: time.Now(),
	}, t.TempDir())
	require.NoError(t, err)
	restartRun.owned = owned
	// The successful procedure is the restart itself, with every owned target still present.
	restarted, _, err := restoreStores(testwait.Context(t), nc, restartRun, false, 0, io.Discard)
	require.NoError(t, err)
	freshOwned := map[string][]string{}
	for i, one := range restarted {
		require.Equal(t, restartRun.stores[i].plannedID, one.StreamID)
		require.NotEqual(t, owned[one.Store][0], one.StreamID)
		require.Equal(t, one.StreamID, streamID(t, js, one.Store))
		freshOwned[one.Store] = []string{one.StreamID}
	}
	restartRun.owned = freshOwned
	// A fixture replacement plants the unowned negative row. No successful recovery follows
	// a raw deletion of this target.
	unownedName := rows[1].Name()
	require.NoError(t, js.DeleteStream(unownedName))
	cfg := rows[1].Config()
	cfg.Replicas, cfg.MaxBytes = 1, -1
	if cfg.Metadata == nil {
		cfg.Metadata = map[string]string{}
	}
	cfg.Metadata[bus.StreamIDMetadataKey] = "unowned-empty-id"
	_, err = js.AddStream(&cfg)
	require.NoError(t, err)
	_, _, err = restoreStores(testwait.Context(t), nc, restartRun, false, 0, io.Discard)
	require.ErrorContains(t, err, "refusing to restart "+unownedName)
	info0, err := js.StreamInfo(rows[0].Name())
	require.NoError(t, err)
	require.Equal(t, uint64(2), info0.State.Msgs)
	require.Equal(t, freshOwned[rows[0].Name()][0], info0.Config.Metadata[bus.StreamIDMetadataKey])
}

func TestRestorePreflightRecordsOnlyReadableEmptyTargets(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"empty", "message", "consumer", "missing identity"} {
		t.Run(state, func(t *testing.T) {
			nc, js := loneHub(t)
			row := rowNamed(t, topology.Stream)
			makeStores(t, js, []topology.Store{row}, 1)
			id := streamID(t, js, row.Name())
			switch state {
			case "message":
				writeMessages(t, js, row, 1)
			case "consumer":
				_, err := js.AddConsumer(row.Name(), &nats.ConsumerConfig{Durable: "preflight-test", AckPolicy: nats.AckExplicitPolicy})
				require.NoError(t, err)
			case "missing identity":
				info, err := js.StreamInfo(row.Name())
				require.NoError(t, err)
				delete(info.Config.Metadata, bus.StreamIDMetadataKey)
				_, err = js.UpdateStream(&info.Config)
				require.NoError(t, err)
			}
			run := stagedRun{stores: []stagedStore{{entry: ManifestArchive{Store: row.Name()}, plannedID: "planned-new-id"}}}
			inputs := map[string]string{"planned_stream_id." + row.Name(): "planned-new-id"}
			err := run.preflightInputs(testwait.Context(t), nc, true, inputs)
			if state == "empty" {
				require.NoError(t, err)
				require.Equal(t, id, inputs["preflight_empty_stream_id."+row.Name()])
				require.NotEqual(t, inputs["planned_stream_id."+row.Name()], inputs["preflight_empty_stream_id."+row.Name()])
			} else {
				require.Error(t, err)
				require.NotContains(t, inputs, "preflight_empty_stream_id."+row.Name())
			}
			info, err := js.StreamInfo(row.Name())
			require.NoError(t, err, "preflight must never delete a target")
			want := uint64(0)
			if state == "message" {
				want = 1
			}
			require.Equal(t, want, info.State.LastSeq, "the preflight wrote a message")
		})
	}
}

func TestClearTargetRechecksPreflightIdentityAndEmptiness(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"identity", "message", "consumer"} {
		t.Run(fault, func(t *testing.T) {
			nc, js := loneHub(t)
			row := rowNamed(t, topology.Stream)
			makeStores(t, js, []topology.Store{row}, 1)
			id := streamID(t, js, row.Name())
			opts := restoreOptions{restart: true, preflightIDs: []string{id}}
			exists, err := checkRestoreTarget(testwait.Context(t), js, row.Name(), opts)
			require.NoError(t, err)
			require.True(t, exists)
			switch fault {
			case "identity":
				info, err := js.StreamInfo(row.Name())
				require.NoError(t, err)
				info.Config.Metadata[bus.StreamIDMetadataKey] = "replacement-id"
				_, err = js.UpdateStream(&info.Config)
				require.NoError(t, err)
			case "message":
				writeMessages(t, js, row, 1)
			case "consumer":
				_, err := js.AddConsumer(row.Name(), &nats.ConsumerConfig{Durable: "pre-delete-test", AckPolicy: nats.AckExplicitPolicy})
				require.NoError(t, err)
			}
			left, err := clearTarget(testwait.Context(t), nc, row.Name(), opts)
			require.Error(t, err)
			require.Empty(t, left)
			info, err := js.StreamInfo(row.Name())
			require.NoError(t, err, "a changed preflight-owned target was deleted")
			if fault == "identity" {
				require.Equal(t, "replacement-id", info.Config.Metadata[bus.StreamIDMetadataKey])
			} else {
				require.Equal(t, id, info.Config.Metadata[bus.StreamIDMetadataKey])
			}
			// The namespace control gives this live identity planned restoration authority.
			// Such authority permits nonempty data, unlike the original preflight record.
			control := restoreOptions{restart: true, ownedIDs: []string{info.Config.Metadata[bus.StreamIDMetadataKey]}}
			left, err = clearTarget(testwait.Context(t), nc, row.Name(), control)
			require.NoError(t, err)
			require.NotEmpty(t, left, "merging the ownership namespaces must fail the preservation obligation")
			_, err = js.StreamInfo(row.Name())
			require.ErrorIs(t, err, nats.ErrStreamNotFound)
		})
	}
}
