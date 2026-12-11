package store

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
