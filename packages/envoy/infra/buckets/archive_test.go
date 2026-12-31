package buckets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	jsmbackup "github.com/nats-io/jsm.go/backup"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writtenArchive is a bucket's archive as a test writes it, its messages with the ages that a backup
// of its own would have to wait for: those of ages, from sequence 1. Its state counts counted
// messages to seq 5, dataLastSeq in the data file alone when it is set.
type writtenArchive struct {
	config      func(*natsgo.StreamConfig)
	ages        []time.Duration
	counted     uint64
	dataLastSeq uint64
	noEnd       bool
}

const (
	writtenAge     = time.Hour
	writtenLastSeq = 5
)

func (a writtenArchive) write(t *testing.T, dir, bucket string) {
	t.Helper()
	config := natsgo.StreamConfig{Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, MaxAge: writtenAge, Replicas: 1}
	if a.config != nil {
		a.config(&config)
	}
	state := api.StreamState{Msgs: a.counted, FirstSeq: 1, LastSeq: writtenLastSeq}
	meta, err := json.Marshal(map[string]any{"config": config, "state": state})
	if err != nil {
		t.Fatal(err)
	}
	if a.dataLastSeq != 0 {
		state.LastSeq = a.dataLastSeq
	}
	now := time.Now()
	var data bytes.Buffer
	encoder := jsmbackup.NewEncoder(&data)
	written := encoder.WriteState(now.UnixNano(), state)
	for i, age := range a.ages {
		written = errors.Join(written, encoder.WriteMessage(&jsmbackup.Message{Subject: fmt.Sprintf("$KV.%s.%d", bucket, i),
			Seq: uint64(i + 1), Ts: now.Add(-age).UnixNano(), PayloadSize: 4, Body: strings.NewReader("kept")}))
	}
	if !a.noEnd {
		written = errors.Join(written, encoder.WriteEnd())
	}
	if err := errors.Join(written, encoder.Close()); err != nil {
		t.Fatalf("write the archive of %s: %v", bucket, err)
	}
	bucketDir := filepath.Join(dir, bucket)
	if err := os.MkdirAll(bucketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{jsm.SnapshotMetaFile: meta, jsm.SnapshotDataFile: data.Bytes()} {
		if err := os.WriteFile(filepath.Join(bucketDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func provedArchive(t *testing.T, dir, bucket string) Archive {
	t.Helper()
	bucketDir := filepath.Join(dir, bucket)
	archive, err := readArchive(bucketDir)
	if err != nil {
		t.Fatal(err)
	}
	if archive, err = proveArchive(bucketDir, archive); err != nil {
		t.Fatalf("the archive of %s: %v", bucket, err)
	}
	return archive
}

// Neither `buckets restore` nor `buckets recreate` deletes a bucket for an archive that a restore of
// it could not be judged by: each reads the archive to its end before its first delete. An archive
// that holds fewer messages than its state counts, since one expired while the snapshot was taken, is
// a whole one, and its manifest records the archive's own count.
func TestAnArchiveIsProvedBeforeAnyBucketIsDeletedForIt(t *testing.T) {
	t.Parallel()
	const bucket = "proved"
	five := []time.Duration{0, 0, 0, 0, 0}
	for _, row := range []struct {
		name     string
		archive  writtenArchive
		recorded uint64
		refusal  string
	}{
		{"a whole archive", writtenArchive{ages: five, counted: 5}, 5, ""},
		{"a message expired during the snapshot", writtenArchive{ages: five[:4], counted: 5}, 4, ""},
		{"the manifest records the state's count", writtenArchive{ages: five[:4], counted: 5}, 5, "state is not the manifest's"},
		{"no end marker", writtenArchive{ages: five, counted: 5, noEnd: true}, 5, "does not read to its end"},
		{"it ends at another sequence", writtenArchive{ages: five[:4], counted: 5, dataLastSeq: 4}, 4, "a restore of it ends at seq 4, and its meta file records seq 5"},
		{"a message may have a lifetime of its own", writtenArchive{ages: five, counted: 5,
			config: func(c *natsgo.StreamConfig) { c.AllowMsgTTL = true }}, 5, "a lifetime of its own"},
		{"the hub writes a marker when one expires", writtenArchive{ages: five, counted: 5,
			config: func(c *natsgo.StreamConfig) { c.SubjectDeleteMarkerTTL = time.Hour }}, 5, "a lifetime of its own"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			row.archive.write(t, dir, bucket)
			archive, err := readArchive(filepath.Join(dir, bucket))
			if err != nil {
				t.Fatal(err)
			}
			archive.Messages = row.recorded
			raw, err := json.Marshal(Manifest{Buckets: map[string]Archive{bucket: archive}})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, ManifestFile)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			manifest, restoreErr := ReadManifest(dir, []string{bucket})
			recreateErr := backupCovers(holdrecord.Done{Ops: []holdrecord.Operation{{Command: CommandBackup, State: holdrecord.StateDone, Outputs: map[string]string{
				BackupManifestOutput: path, BackupManifestSHA256Output: bytesSHA256(raw), "sha256." + bucket: archive.SHA256,
			}}}}, []string{bucket})
			if row.refusal == "" {
				if err := errors.Join(restoreErr, recreateErr); err != nil {
					t.Fatalf("a whole archive is refused: %v", err)
				}
				if got := manifest.Buckets[bucket]; got.Messages != uint64(len(row.archive.ages)) || got.LastSeq != writtenLastSeq {
					t.Fatalf("the restore will be judged by %d messages to seq %d, want the archive's own %d to seq %d", got.Messages, got.LastSeq, len(row.archive.ages), writtenLastSeq)
				}
				return
			}
			for command, err := range map[string]error{"restore": restoreErr, "recreate": recreateErr} {
				if err == nil || !strings.Contains(err.Error(), bucket+"'s archive") || !strings.Contains(err.Error(), row.refusal) {
					t.Errorf("%s with this archive = %v, want a refusal that names %s and says %q", command, err, bucket, row.refusal)
				}
			}
		})
	}
}

// The hub removes a restored message that has passed the bucket's age by itself, a moment after the
// restore, so a backup older than the age restores, and the reading that the postcheck judges may
// miss those messages and no others.
func TestARestoreOfABackupOlderThanTheBucketsAgeMayMissOnlyExpiredMessages(t *testing.T) {
	t.Parallel()
	uri, js := server(t)
	nc, _ := jetStream(t, uri)
	dir := t.TempDir()

	t.Run("the hub removes them after the restore", func(t *testing.T) {
		const bucket = "aged"
		writtenArchive{ages: []time.Duration{2 * writtenAge, 2 * writtenAge, 0, 0, 0}, counted: 5}.write(t, dir, bucket)
		archive := provedArchive(t, dir, bucket)
		changes, _, err := restoreAll(t.Context(), shortLeftover(), nc, io.Discard, dir, &Manifest{Buckets: map[string]Archive{bucket: archive}}, []string{bucket}, 0)
		if err != nil {
			t.Fatalf("the restore of a backup older than the bucket's age: %v", err)
		}
		testwait.Eventually(t, "the hub to remove the two messages that have passed the age", func() bool { return streamOf(t, js, bucket).State.Msgs == 3 })
		unexpired := changes["KV_"+bucket].Unexpired
		if now, before := unexpired(time.Now()), unexpired(time.Now().Add(-3*writtenAge/2)); now != 3 || before != 5 {
			t.Fatalf("the change leaves %d messages now and %d before any had expired, want 3 and 5", now, before)
		}
	})

	for i, row := range []struct {
		name    string
		expired []time.Duration
		refused bool
	}{
		{"both missing messages have passed the age", []time.Duration{-time.Hour, -time.Hour}, false},
		{"one passes it within the allowance for this host's clock", []time.Duration{-time.Hour, clockAllowance / 2}, false},
		{"one has not passed it", []time.Duration{-time.Hour, time.Hour}, true},
		{"the bucket has no age", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			bucket := fmt.Sprintf("fewer_%d", i)
			writtenArchive{ages: []time.Duration{0, 0, 0}, counted: 5}.write(t, dir, bucket)
			archive := provedArchive(t, dir, bucket)
			archive.Messages = 5
			for at, expiry := range row.expired {
				archive.expires[at] = time.Now().Add(expiry).UnixNano()
			}
			state, err := restoreOne(t.Context(), shortLeftover(), nc, io.Discard, bucket, filepath.Join(dir, bucket), archive, 0)
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), "restored 3 messages to seq 5, and the archive holds 5 to seq 5") {
					t.Fatalf("a restore that lost an unexpired message = %v, want an error that names both counts", err)
				}
				return
			}
			if err != nil || state.Msgs != 3 {
				t.Fatalf("a restore without the expired messages = %d messages, %v, want 3 and no error", state.Msgs, err)
			}
		})
	}
}

// The hub leaves a record that it cannot read out of a snapshot, though the stream's state counts it,
// and reports no error. Here the relay raises that count in the hub's answer. A backup that holds fewer
// messages than its stream writes no manifest, by which `buckets recreate` would delete the bucket,
// unless the missing ones may have expired: the oldest had passed the bucket's age, and they lay before
// the first message in the archive. A message that the hub cannot read has no time and never explains it.
func TestABackupWithFewerMessagesThanItsStreamCountsWritesNoManifest(t *testing.T) {
	t.Parallel()
	const bucket = "backup_short"
	const refusal = "the snapshot of KV_" + bucket + " holds 3 messages, and the stream's state counts "
	expired := time.Now().Add(-2 * time.Hour)
	// The stream's messages are 2 to 4. The state may name another first one and count more.
	counts := func(first, messages uint64, oldest time.Time) func(*natsserver.StreamState) {
		return func(state *natsserver.StreamState) {
			state.FirstSeq, state.Msgs, state.FirstTime = first, messages, oldest
		}
	}
	for _, row := range []struct {
		name    string
		age     time.Duration
		state   func(*natsserver.StreamState)
		refusal string
	}{
		{"the oldest message has expired", time.Hour, counts(1, 4, expired), ""},
		{"the bucket has no age", 0, counts(1, 4, expired), refusal + "4"},
		{"no message has passed the age", time.Hour, counts(1, 4, time.Now()), refusal + "4"},
		{"the hub cannot read the oldest message", time.Hour, counts(1, 4, time.Time{}), refusal + "4"},
		{"the oldest message has passed the age and is in the archive", time.Hour, counts(2, 4, expired), refusal + "4"},
		{"more are missing than can have expired", time.Hour, counts(1, 5, expired), refusal + "5"},
		{"control: every message is there", 0, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relayed, direct := relayedStream(t, "KV_"+bucket, &answerRelay{state: row.state})
			js, err := direct.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.UpdateStream(&natsgo.StreamConfig{Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, MaxAge: row.age}); err != nil {
				t.Fatalf("set the bucket's age: %v", err)
			}
			for key := range 4 {
				if _, err := js.Publish(fmt.Sprintf("$KV.%s.%d", bucket, key), []byte("kept")); err != nil {
					t.Fatalf("store a record: %v", err)
				}
			}
			if err := js.DeleteMsg("KV_"+bucket, 1); err != nil {
				t.Fatalf("remove the first record: %v", err)
			}
			dir := t.TempDir()
			_, err = Backup(t.Context(), relayed, dir, []string{bucket}, io.Discard)
			_, noManifest := os.Stat(filepath.Join(dir, ManifestFile))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) || !errors.Is(noManifest, os.ErrNotExist) {
					t.Fatalf("the backup = %v, its manifest %v; want an error that says %q and no manifest", err, noManifest, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("the backup of a whole stream is refused: %v", err)
			}
			manifest, err := ReadManifest(dir, []string{bucket})
			if err != nil {
				t.Fatalf("its manifest is refused: %v", err)
			}
			if got := manifest.Buckets[bucket].Messages; got != 3 {
				t.Fatalf("the manifest records %d messages, want the archive's 3", got)
			}
		})
	}
}
