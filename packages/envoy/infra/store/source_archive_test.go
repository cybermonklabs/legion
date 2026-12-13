package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

type sourceArchiveHub struct {
	ctx         context.Context
	rows        []topology.Store
	admin, held *nats.Conn
	js          nats.JetStreamContext
	storage     *fakeStorage
}

func newSourceArchiveHub(t *testing.T) *sourceArchiveHub {
	t.Helper()
	rows := testnats.SourceRows(1)
	for i := range rows {
		rows[i].BackedUp = true
	}
	adminSeed, adminKey := testnats.User(t)
	heldSeed, heldKey := testnats.User(t)
	grant := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	grant.Publish = natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows)
	_, url := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: heldKey, Publish: grant.Publish, Subscribe: grant.Subscribe, PublishDeny: grant.PublishDeny},
	), []string{"-js"}, false)
	admin := testnats.Connect(t, url, testnats.SeedOption(t, adminSeed))
	held := testnats.Connect(t, url, testnats.SeedOption(t, heldSeed), nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	ctx := context.WithValue(testwait.Context(t), declaredStoresKey{}, rows)
	_, err := reconcile.Apply(ctx, admin, rows, reconcile.FixedNames)
	require.NoError(t, err)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for _, key := range []string{"h.alpha.beta", "h.sync"} {
		_, err := js.Publish("$KV."+testnats.SourceOriginBucket+"."+key, []byte(key))
		require.NoError(t, err)
	}
	testwait.Eventually(t, "both head and sync to reach the destination before its snapshot", func() bool {
		info, err := js.StreamInfo(testnats.SourceDestination)
		return err == nil && info.State.Msgs == 2
	})
	_, err = js.AddConsumer(testnats.SourceDestination, &nats.ConsumerConfig{Durable: "archive_observer", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	return &sourceArchiveHub{ctx: ctx, rows: rows, admin: admin, held: held, js: js, storage: newFakeStorage(t)}
}

func (h *sourceArchiveHub) backup(t *testing.T, consumerStore string) RestoreRunOptions {
	t.Helper()
	runID := nuid.Next()
	manifest := Manifest{Schema: ManifestSchema, RunID: runID}
	mgr, err := jsm.New(h.admin, jsm.WithTimeout(snapshotRequest))
	require.NoError(t, err)
	for _, row := range h.rows {
		name := row.Name()
		dir := filepath.Join(t.TempDir(), name)
		taken, err := snapshotArchive(h.ctx, mgr, name, dir, runID)
		require.NoError(t, err)
		if name == consumerStore {
			stream, err := mgr.LoadStream(name)
			require.NoError(t, err)
			withConsumers := filepath.Join(dir, "with-consumers")
			_, err = stream.SnapshotToDirectory(h.ctx, withConsumers, jsm.SnapshotConsumers())
			require.NoError(t, err)
			data, err := jsm.SnapshotDataPath(withConsumers)
			require.NoError(t, err)
			taken.meta.SHA256, err = fileSHA256(data)
			require.NoError(t, err)
			// writeArchive creates its file, so the consumer-bearing archive takes a name of its own.
			taken.path = filepath.Join(dir, "with-consumers"+archiveSuffix)
			taken.sha256, err = writeArchive(taken.path, taken.meta, withConsumers)
			require.NoError(t, err)
		}
		receipt, err := uploadArchive(h.ctx, h.storage.storage(), io.Discard, name, outRegionBucket, "source-test/"+runID+"/"+name+archiveSuffix, taken.path)
		require.NoError(t, err)
		manifest.Archives = append(manifest.Archives, ManifestArchive{Store: name, Bucket: receipt.Bucket,
			Object: receipt.Object, Generation: receipt.Generation, ArchiveSHA256: taken.sha256,
			CapturedAt: taken.meta.CapturedAt, LastSeq: taken.meta.LastSeq})
	}
	_, err = uploadManifest(h.ctx, h.storage.storage(), io.Discard, outRegionBucket, "source-test/manifests/"+runID+".json", manifest)
	require.NoError(t, err)
	return RestoreRunOptions{Bucket: outRegionBucket, ManifestPrefix: "source-test/manifests/", LostAt: time.Now().UTC(), ReplaceEmpty: true}
}

func (h *sourceArchiveHub) operatorAdmission(opts RestoreRunOptions, command string) (int, string, string, bool) {
	var out, stderr bytes.Buffer
	opened := false
	// h.ctx carries the fixture rows (declaredStoresKey), which Command passes to every store path.
	deps := Deps{Storage: func(context.Context, string) (*Storage, error) { return h.storage.storage(), nil },
		Hold: writerhold.Deps{Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
			opened = true
			return nil, fmt.Errorf("the invalid archive reached hold preparation")
		}}}
	args := []string{command, "--as", "operator", "--hold", "archive-admission-test", "--bucket", opts.Bucket,
		"--manifest-prefix", opts.ManifestPrefix, "--lost-at", stamp(opts.LostAt), "--reason", "test archive admission",
		"--broker-url", "https://broker.internal.example", "--token-file", "not-opened", "--verify-keys", "AAAA",
		"--signing-key-secret", "projects/test/secrets/hold-signing-key", "--nats", h.admin.ConnectedUrl()}
	code := Command(h.ctx, args, &out, &stderr, deps)
	return code, out.String(), stderr.String(), opened
}

// The real backup path snapshots both rows under the held operator's row-derived rights. The
// live streams each hold a consumer, but neither archive contains one. This fixture uses a static
// held grant; it does not exercise Set or the postcheck.
func TestBackupOfDeclaredSourceOmitsConsumers(t *testing.T) {
	t.Parallel()
	h := newSourceArchiveHub(t)
	var out bytes.Buffer
	_, err := Backup(h.ctx, h.held, h.storage.storage(), BackupOptions{Destinations: []string{outRegionBucket},
		Prefix: "source-test", Started: time.Now(), RunID: nuid.Next()}, &out)
	require.NoError(t, err)
	_, manifests := backupOutput(t, out.String())
	require.Len(t, manifests, 1)
	run, err := stageNewestRun(h.ctx, h.storage.storage(), RestoreRunOptions{Bucket: outRegionBucket,
		ManifestPrefix: "source-test/manifests/", LostAt: time.Now().UTC()}, t.TempDir())
	require.NoError(t, err, "backup restored a consumer along with one of the source streams")
	require.Len(t, run.stores, 2)
}

// The destination's archive holds the declared source, since the fixture snapshots it after Apply
// added that source, and its restore sends a configuration that names none: the restored stream
// sources nothing until a later step adds the new epoch's source. Both targets are fresh empty
// streams, which the replace-empty rule deletes before each restore.
func TestARestoredSourceDestinationNamesNoSource(t *testing.T) {
	t.Parallel()
	h := newSourceArchiveHub(t)
	opts := h.backup(t, "")
	run, err := stageNewestRun(h.ctx, h.storage.storage(), opts, t.TempDir())
	require.NoError(t, err)
	var destination unpacked
	for _, store := range run.stores {
		if store.entry.Store == testnats.SourceDestination {
			destination = store.archive
			break
		}
	}
	require.Equal(t, testnats.SourceDestination, destination.meta.Store, "the staged run holds no archive of the destination")
	declared := h.rows[1].ConsumerSource
	if sources := destination.request.Config.Sources; len(sources) != 1 || sources[0].Name != declared.Origin ||
		sources[0].Consumer == nil || sources[0].Consumer.Name != declared.ConsumerName(1) {
		t.Fatalf("the staged archive of %s carries no source: its configuration names %d sources, want %s's through %s",
			testnats.SourceDestination, len(sources), declared.Origin, declared.ConsumerName(1))
	}
	// Fresh empty targets, as TestSourceArchiveConsumersAreRefusedBeforeAnyTargetDeletion makes.
	for _, row := range h.rows {
		require.NoError(t, h.js.DeleteStream(row.Name()))
		testnats.CreateStreamOn(t, h.admin, row.Config())
	}
	_, err = RestoreRun(h.ctx, h.held, h.storage.storage(), opts, io.Discard)
	require.NoError(t, err)
	restored, err := h.js.StreamInfo(testnats.SourceDestination)
	require.NoError(t, err)
	require.Empty(t, restored.Config.Sources, "the restored destination names a source")
	require.Equal(t, destination.meta.LastSeq, restored.State.LastSeq)
}

// Both real operator commands refuse consumer-bearing archives during staging, before opening
// any hold connection. This is the actual command's archive-admission boundary, not a completed
// held restore. The narrower RestoreRun row below exercises the before-delete invariant on NATS.
func TestOperatorRestoreRefusesSourceConsumersBeforePreparingAHold(t *testing.T) {
	t.Parallel()
	for _, name := range []string{testnats.SourceOrigin, testnats.SourceDestination} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSourceArchiveHub(t)
			opts := h.backup(t, name)
			for _, command := range []string{"restore", "restore-restart"} {
				code, stdout, stderr, opened := h.operatorAdmission(opts, command)
				require.Equal(t, 1, code, "%s%s", stdout, stderr)
				require.Contains(t, stderr, "snapshot holds")
				require.False(t, opened, "a consumer-bearing archive reached the hold")
			}
		})
	}
}

func TestSourceArchiveConsumersAreRefusedBeforeAnyTargetDeletion(t *testing.T) {
	t.Parallel()
	for _, name := range []string{testnats.SourceOrigin, testnats.SourceDestination} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSourceArchiveHub(t)
			opts := h.backup(t, name)
			// Fresh empty targets are deletable under the ordinary replace-empty rule. Thus the
			// late-inspection control really deletes a target, rather than stopping on live data.
			before := map[string]streamset.Info{}
			for _, row := range h.rows {
				require.NoError(t, h.js.DeleteStream(row.Name()))
				testnats.CreateStreamOn(t, h.admin, row.Config())
				var info streamset.Info
				require.NoError(t, streamset.StreamAPI(h.ctx, h.admin, "INFO", row.Name(), nil, &info))
				before[row.Name()] = info
			}
			_, err := RestoreRun(h.ctx, h.held, h.storage.storage(), opts, io.Discard)
			require.ErrorContains(t, err, "snapshot holds")
			requireUnchanged := func(target string) {
				t.Helper()
				var after streamset.Info
				if err := streamset.StreamAPI(h.ctx, h.admin, "INFO", target, nil, &after); err != nil {
					t.Fatalf("archive admission deleted %s: %v", target, err)
				}
				was := before[target]
				if !was.Created.Equal(after.Created) || !reflect.DeepEqual(was.Config, after.Config) ||
					was.State.Msgs != after.State.Msgs || was.State.LastSeq != after.State.LastSeq || was.State.Consumers != after.State.Consumers {
					t.Fatalf("archive admission changed %s: created %s -> %s, last_seq %d -> %d, messages %d -> %d, consumers %d -> %d",
						target, was.Created, after.Created, was.State.LastSeq, after.State.LastSeq,
						was.State.Msgs, after.State.Msgs, was.State.Consumers, after.State.Consumers)
				}
			}
			requireUnchanged(name)
			for _, row := range h.rows {
				if row.Name() != name {
					requireUnchanged(row.Name())
				}
			}
		})
	}
}

func TestSourceArchiveSequenceBoundIsVerifiedBeforeTheHold(t *testing.T) {
	t.Parallel()
	h := newSourceArchiveHub(t)
	opts := h.backup(t, "")
	run, err := stageNewestRun(h.ctx, h.storage.storage(), opts, t.TempDir())
	require.NoError(t, err)
	store := run.stores[0]
	archive := store.archive
	archive.meta.LastSeq++
	archive.request.State.LastSeq++
	raw, err := json.Marshal(archive.request)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(archive.dir, jsm.SnapshotMetaFile), raw, 0o600))
	// Repack matching manifest and metadata bounds while leaving DATA's bound unchanged.
	// writeArchive supplies its own MetadataFile; the extracted copy is not a snapshot file.
	require.NoError(t, os.Remove(filepath.Join(archive.dir, MetadataFile)))
	path := filepath.Join(t.TempDir(), "bad-sequence"+archiveSuffix)
	sum, err := writeArchive(path, archive.meta, archive.dir)
	require.NoError(t, err)
	receipt, err := uploadArchive(h.ctx, h.storage.storage(), io.Discard, store.entry.Store, opts.Bucket,
		"bad-sequence/"+nuid.Next()+archiveSuffix, path)
	require.NoError(t, err)
	manifest := run.run
	for i := range manifest.Archives {
		if manifest.Archives[i].Store == store.entry.Store {
			manifest.Archives[i].Object = receipt.Object
			manifest.Archives[i].Generation = receipt.Generation
			manifest.Archives[i].ArchiveSHA256 = sum
			manifest.Archives[i].LastSeq = archive.meta.LastSeq
		}
	}
	opts.ManifestPrefix = "bad-sequence/manifests/"
	_, err = uploadManifest(h.ctx, h.storage.storage(), io.Discard, opts.Bucket,
		opts.ManifestPrefix+nuid.Next()+".json", manifest)
	require.NoError(t, err)
	before := make(map[string]*nats.StreamInfo, len(h.rows))
	for _, row := range h.rows {
		before[row.Name()], err = h.js.StreamInfo(row.Name())
		require.NoError(t, err)
	}
	for _, command := range []string{"restore", "restore-restart"} {
		code, stdout, stderr, opened := h.operatorAdmission(opts, command)
		require.Equal(t, 1, code, "%s%s", stdout, stderr)
		require.Contains(t, stderr, "not the archive's")
		require.False(t, opened, "an inconsistent archive reached the hold")
		for _, row := range h.rows {
			after, err := h.js.StreamInfo(row.Name())
			require.NoError(t, err)
			was := before[row.Name()]
			if !was.Created.Equal(after.Created) || !reflect.DeepEqual(was.Config, after.Config) || !reflect.DeepEqual(was.State, after.State) {
				t.Fatalf("%s changed %s before refusing the inconsistent archive", command, row.Name())
			}
		}
	}
}
