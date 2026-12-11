package store

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// A complete-run restore lists only its explicit manifest prefix, follows every page and reads
// exact generations. The newest eligible complete run wins over an older complete run, newer
// archives without a completion manifest and a complete run captured after the loss. Newer
// generations of the chosen archive names hold different snapshots, so reading the newest object
// instead of the manifest's generation cannot restore the expected messages.
func TestARestoreListsOnlyItsManifestPrefixAndReadsExactGenerations(t *testing.T) {
	t.Parallel()
	const prefix = "envoy-store/restore-run"
	const manifestPrefix = prefix + "/manifests/"
	backupSeed, backupKey := testnats.User(t)
	_, sourceAdminKey := testnats.User(t)
	_, sourceURL := testnats.StartConfig(t, grantedAuthorization(sourceAdminKey,
		grantedUser(backupKey, natsgrant.Backup())), []string{"-js"}, true)
	source := testnats.Connect(t, sourceURL)
	t.Cleanup(source.Close)
	sourceJS, err := source.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	rows := backedUpRows()
	require.NotEmpty(t, rows)
	makeStores(t, sourceJS, rows, 1)
	backupConn := testnats.Connect(t, sourceURL, testnats.SeedOption(t, backupSeed), natsgo.CustomInboxPrefix(natsgrant.BackupInbox))
	t.Cleanup(backupConn.Close)
	fake := newFakeStorage(t)
	messages := map[string][]written{}
	started := time.Now().UTC()

	// Each run adds a distinct subject and payload to every real stream, including each KV
	// stream, so a later snapshot cannot look like either earlier snapshot.
	backupRun := func(runID string) (ManifestReceipt, Manifest) {
		t.Helper()
		for _, row := range rows {
			name := row.Name()
			subject := strings.ReplaceAll(strings.ReplaceAll(row.Config().Subjects[0], "*", runID), ">", runID)
			data := runID + ": " + name
			ack, err := sourceJS.Publish(subject, []byte(data))
			require.NoError(t, err)
			messages[name] = append(messages[name], written{seq: ack.Sequence, subject: subject, data: data})
		}
		var out bytes.Buffer
		receipts, err := Backup(testwait.Context(t), backupConn, fake.storage(), BackupOptions{
			Destinations: []string{outRegionBucket}, Prefix: prefix, Started: started, RunID: runID,
		}, &out)
		require.NoError(t, err)
		require.Len(t, receipts, len(rows))
		printed, complete := backupOutput(t, out.String())
		require.Equal(t, receipts, printed)
		require.Len(t, complete, 1)
		var manifest Manifest
		require.NoError(t, json.Unmarshal(fake.archive(t, complete[0].Bucket, complete[0].Object, complete[0].Generation), &manifest))
		require.Equal(t, ManifestSchema, manifest.Schema)
		require.Equal(t, runID, manifest.RunID)
		require.Len(t, manifest.Archives, len(rows))
		return complete[0], manifest
	}

	olderReceipt, older := backupRun("a-older")
	chosenReceipt, chosen := backupRun("b-eligible")
	wantMessages := map[string][]written{}
	wantStates := map[string]natsgo.StreamState{}
	wantPreviousIDs := map[string]string{}
	for _, row := range rows {
		name := row.Name()
		wantMessages[name] = slices.Clone(messages[name])
		info, err := sourceJS.StreamInfo(name)
		require.NoError(t, err)
		wantStates[name] = info.State
		wantPreviousIDs[name] = info.Config.Metadata[bus.StreamIDMetadataKey]
	}

	archiveOnlyReceipt, archiveOnly := backupRun("c-archive-only")
	// Remove only the final completion object. Every real archive remains, as when a backup
	// stops after uploading its archives but before creating its manifest.
	fake.mu.Lock()
	delete(fake.objects, objectKey(archiveOnlyReceipt.Bucket, archiveOnlyReceipt.Object, archiveOnlyReceipt.Generation))
	stillComplete := fake.exists(archiveOnlyReceipt.Bucket, archiveOnlyReceipt.Object)
	fake.mu.Unlock()
	require.False(t, stillComplete, "the archive-only run still has a completion manifest")
	afterLossReceipt, afterLoss := backupRun("d-after-loss")

	// The fault follows every cutoff in the archive-only run and precedes every cutoff of the
	// next complete run. It comes from the completed snapshots, not a sleep or a guessed clock.
	var lostAt time.Time
	for _, entry := range archiveOnly.Archives {
		captured, err := time.Parse(time.RFC3339Nano, entry.CapturedAt)
		require.NoError(t, err)
		if captured.After(lostAt) {
			lostAt = captured
		}
		require.NotEmpty(t, fake.archive(t, entry.Bucket, entry.Object, entry.Generation))
	}
	for _, manifest := range []Manifest{older, chosen} {
		for _, entry := range manifest.Archives {
			captured, err := time.Parse(time.RFC3339Nano, entry.CapturedAt)
			require.NoError(t, err)
			require.False(t, captured.After(lostAt), "%s was not eligible before the loss", manifest.RunID)
		}
	}
	for _, entry := range afterLoss.Archives {
		captured, err := time.Parse(time.RFC3339Nano, entry.CapturedAt)
		require.NoError(t, err)
		require.True(t, captured.After(lostAt), "the after-loss control was eligible before the loss")
	}
	earliest, err := time.Parse(time.RFC3339Nano, chosenReceipt.EarliestCapturedAt)
	require.NoError(t, err)
	require.LessOrEqual(t, lostAt.Sub(earliest), time.Hour, "the chosen fixture must not be stale")

	// A second generation under each chosen archive's name holds the archive-only run's later
	// contents. The manifest still pins the first generation, whose bytes remain available.
	for i, entry := range chosen.Archives {
		later := archiveOnly.Archives[i]
		require.Equal(t, entry.Store, later.Store)
		newest := fake.put(entry.Bucket, entry.Object, fake.archive(t, later.Bucket, later.Object, later.Generation))
		require.NotEqual(t, entry.Generation, newest)
	}

	operatorSeed, operatorKey := testnats.User(t)
	_, targetAdminKey := testnats.User(t)
	_, targetURL := testnats.StartConfig(t, grantedAuthorization(targetAdminKey,
		grantedUser(operatorKey, natsgrant.Operator(natsgrant.OperatorPhaseHeld))), []string{"-js"}, true)
	target := testnats.Connect(t, targetURL)
	t.Cleanup(target.Close)
	targetJS, err := target.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for _, row := range rows {
		_, err := targetJS.StreamInfo(row.Name())
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the destination must start empty")
	}
	seedFile := filepath.Join(t.TempDir(), "operator.seed")
	require.NoError(t, os.WriteFile(seedFile, []byte(operatorSeed+"\n"), 0o600))
	listPath := "/storage/v1/b/" + url.PathEscape(outRegionBucket) + "/o"

	t.Run("newest-eligible-complete-run", func(t *testing.T) {
		before := len(fake.taken())
		var scopes []string
		var stdout, stderr bytes.Buffer
		code := Command(testwait.Context(t), []string{
			"restore", "--servers", targetURL, "--seed-file", seedFile, "--as", "rehearsal",
			"--bucket", outRegionBucket, "--manifest-prefix", manifestPrefix, "--lost-at", lostAt.Format(time.RFC3339Nano),
		}, &stdout, &stderr, Deps{Storage: func(_ context.Context, scope string) (*Storage, error) {
			scopes = append(scopes, scope)
			return fake.storage(), nil
		}})
		require.Equal(t, 0, code, "restore the newest eligible complete run onto the empty hub: stdout=%s stderr=%s", stdout.String(), stderr.String())
		require.Equal(t, []string{ReadScope}, scopes, "restore must open storage for reading, never as the backup writer")

		allowedReads := map[string]string{}
		for _, receipt := range []ManifestReceipt{olderReceipt, chosenReceipt, afterLossReceipt} {
			allowedReads[listPath+"/"+url.PathEscape(receipt.Object)] = receipt.Generation
		}
		for _, entry := range chosen.Archives {
			allowedReads[listPath+"/"+url.PathEscape(entry.Object)] = entry.Generation
		}
		requests := fake.taken()[before:]
		require.NotEmpty(t, requests)
		var pageTokens []string
		read := map[string]bool{}
		for _, request := range requests {
			require.Equal(t, http.MethodGet, request.Method, "no create, overwrite, delete or compose may reach storage: %+v", request)
			query, err := url.ParseQuery(request.Query)
			require.NoError(t, err)
			if request.Path == listPath {
				require.Equal(t, manifestPrefix, query.Get("prefix"), "restore listed outside its manifest prefix: %+v", request)
				pageTokens = append(pageTokens, query.Get("pageToken"))
				continue
			}
			generation, allowed := allowedReads[request.Path]
			require.True(t, allowed, "restore read neither a candidate manifest nor a chosen archive: %+v", request)
			require.Equal(t, url.Values{"alt": {"media"}, "generation": {generation}}, query, "restore must read the exact listed or manifested generation: %+v", request)
			number, err := strconv.ParseUint(query.Get("generation"), 10, 64)
			require.NoError(t, err)
			require.Greater(t, number, uint64(1)<<53, "the fixture must expose lossy JSON number conversions")
			read[request.Path] = true
		}
		require.Equal(t, []string{"", "1", "2"}, pageTokens, "the chosen manifest is on page two, between the older and after-loss manifests")
		require.True(t, read[listPath+"/"+url.PathEscape(chosenReceipt.Object)], "restore did not read the chosen manifest's exact generation")
		for _, entry := range chosen.Archives {
			require.True(t, read[listPath+"/"+url.PathEscape(entry.Object)], "restore did not read %s's chosen archive generation", entry.Store)
		}

		// The unrestricted observer reads the real restored stores. The restore command itself
		// connected only as the static HELD operator, not a topology or backup grant union.
		for _, row := range rows {
			name := row.Name()
			info, err := targetJS.StreamInfo(name)
			require.NoError(t, err, "restore omitted %s", name)
			require.Equal(t, wantStates[name].FirstSeq, info.State.FirstSeq, "%s's first sequence", name)
			require.Equal(t, wantStates[name].LastSeq, info.State.LastSeq, "%s came from another run", name)
			require.Equal(t, wantStates[name].Msgs, info.State.Msgs, "%s came from another run", name)
			require.NotEmpty(t, info.Config.Metadata[bus.StreamIDMetadataKey], "%s has no new stream identity", name)
			require.NotEqual(t, wantPreviousIDs[name], info.Config.Metadata[bus.StreamIDMetadataKey], "%s kept its archived identity", name)
			for _, message := range wantMessages[name] {
				stored, err := targetJS.GetMsg(name, message.seq)
				require.NoError(t, err, "%s's restored message %d", name, message.seq)
				require.Equal(t, message.subject, stored.Subject, "%s's restored message %d", name, message.seq)
				require.Equal(t, message.data, string(stored.Data), "%s's restored message %d", name, message.seq)
			}
		}
	})
}
