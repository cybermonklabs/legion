package buckets

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// readBackWaits are production's waits with the restore's request bound at readBackBound.
func readBackWaits() waits {
	w := productionWaits(clock.Real())
	w.request = readBackBound
	return w
}

// readBackBound is the request bound of the read-back rows: shorter than the restore's own, and
// longer than nats.go's 5 s default, so a delete that waited only that default, its bound not
// reaching the request (nats.go's DeleteStream reads its bound from the call's options alone,
// getJSContextOpts), returns before the bound and fails each row.
const readBackBound = 8 * time.Second

// A restore's delete whose answer never comes is sent once and not again; the hub's stream names are
// read after the restore's request bound. Here the delete reaches the hub, which deletes the stream,
// and only its answer is kept from the command: the names no longer list it, and the restore goes on.
func TestARestoresUnansweredDeleteThatLandedReadsTheStreamGone(t *testing.T) {
	t.Parallel()
	stream := "KV_delete_landed"
	relay := &answerRelay{dropAnswer: true}
	relayed, direct := relayedStream(t, stream, relay)

	start := time.Now()
	err := deleteNow(context.Background(), readBackWaits(), relayed, stream, "delete the leftover of a cut restore of "+stream)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("a delete that landed, its answer kept back = %v, want the restore to go on", err)
	}
	if took < readBackBound {
		t.Fatalf("the delete returned after %s, before its %s bound: the answer was not kept back, or the bound did not reach the request", took.Round(time.Millisecond), readBackBound)
	}
	if sent := relay.requests.Load(); sent != 1 {
		t.Fatalf("the delete was sent %d times, want once", sent)
	}
	if streamThere(t, direct, stream) {
		t.Fatalf("%s is still there", stream)
	}
}

// A restore's delete that never reaches the hub, so no answer comes and the stream stays, is
// UNKNOWN naming the stream once the hub's names, read after the restore's request bound, still list
// it, and the stop is one that may have left the stream (leftoverRemains), which restoreAll
// records as perhaps left. The delete is sent once.
func TestARestoresUnansweredDeleteOfAStreamStillThereIsUnknown(t *testing.T) {
	t.Parallel()
	stream := "KV_delete_lost"
	relay := &answerRelay{dropRequest: true}
	relayed, direct := relayedStream(t, stream, relay)

	start := time.Now()
	err := deleteNow(context.Background(), readBackWaits(), relayed, stream, "delete the leftover of a cut restore of "+stream)
	took := time.Since(start)
	var unknown *writerhold.Unknown
	if !errors.As(err, &unknown) || !strings.Contains(err.Error(), stream+" is still there") {
		t.Fatalf("a delete with no answer of a stream still there = %v, want UNKNOWN naming %s still there", err, stream)
	}
	if took < readBackBound {
		t.Fatalf("the delete gave up after %s, before its %s bound", took.Round(time.Millisecond), readBackBound)
	}
	var remains *leftoverRemains
	if !errors.As(err, &remains) {
		t.Fatalf("the UNKNOWN delete %v is not marked as one that may have left the stream", err)
	}
	if sent := relay.requests.Load(); sent != 1 {
		t.Fatalf("the delete was sent %d times, want once", sent)
	}
	if !streamThere(t, direct, stream) {
		t.Fatalf("%s is gone: the relay let the delete through", stream)
	}
}

// `buckets recreate` sends its delete in the same way: when no answer comes, the hub's names say
// whether the bucket is gone. It creates one that is, and is UNKNOWN for one that is not.
func TestARecreatesUnansweredDeleteIsJudgedByTheHubsNames(t *testing.T) {
	t.Parallel()
	const stream = "KV_" + bus.SessionBucket
	for _, row := range []struct {
		name   string
		relay  *answerRelay
		landed bool
	}{
		{"it landed", &answerRelay{dropAnswer: true}, true},
		{"it never reached the hub", &answerRelay{dropRequest: true}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relayed, direct := relayedStream(t, stream, row.relay)
			_, outputs, err := recreate(t.Context(), readBackWaits(), relayed, io.Discard, []string{bus.SessionBucket}, 1, 0)
			if sent := row.relay.requests.Load(); sent != 1 {
				t.Fatalf("the delete was sent %d times, want once", sent)
			}
			if !streamThere(t, direct, stream) {
				t.Fatalf("%s is gone after the recreate, which ended with %v", stream, err)
			}
			if row.landed {
				if err != nil || outputs["bucket."+bus.SessionBucket] != "recreated" {
					t.Fatalf("the recreate whose delete landed = %v, %v; want the bucket created again", outputs, err)
				}
				return
			}
			var unknown *writerhold.Unknown
			var left *writerhold.Left
			if !errors.As(err, &unknown) || !errors.As(err, &left) || left.What != stream+" possibly deleted" {
				t.Fatalf("the recreate whose delete had no answer = %v, want UNKNOWN that leaves %s possibly deleted", err, stream)
			}
		})
	}
}

// nats.go ends a request that is under way when its connection closes, as it does after two equal
// refusals of the login, and when the command is stopped. The hub may have deleted the stream by then,
// and no one can ask it, so either is UNKNOWN and no refusal. The relay holds the hub's answer until the
// request has ended.
func TestADeleteCutOffBeforeItsAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	const stream = "KV_" + bus.SessionBucket
	for _, ending := range []struct {
		name string
		end  func(nc *natsgo.Conn, stop context.CancelFunc)
	}{
		{"its connection closes", func(nc *natsgo.Conn, _ context.CancelFunc) { nc.Close() }},
		{"the command is stopped", func(_ *natsgo.Conn, stop context.CancelFunc) { stop() }},
	} {
		for _, command := range []struct {
			name string
			run  func(ctx context.Context, nc *natsgo.Conn) error
		}{
			{"a restore's", func(ctx context.Context, nc *natsgo.Conn) error {
				return deleteNow(ctx, readBackWaits(), nc, stream, "delete "+stream+" before its restore")
			}},
			{"a recreate's", func(ctx context.Context, nc *natsgo.Conn) error {
				_, _, err := recreate(ctx, readBackWaits(), nc, io.Discard, []string{bus.SessionBucket}, 1, 0)
				return err
			}},
		} {
			t.Run(command.name+", "+ending.name, func(t *testing.T) {
				t.Parallel()
				hold := make(chan struct{})
				defer close(hold)
				relay := &answerRelay{hold: hold}
				relayed, direct := relayedStream(t, stream, relay)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				go func() {
					<-relay.holding
					ending.end(relayed, stop)
				}()
				err := command.run(ctx, relayed)
				var unknown *writerhold.Unknown
				var remains *leftoverRemains
				if !errors.As(err, &unknown) || !errors.As(err, &remains) || !strings.Contains(err.Error(), "whether "+stream+" is still there is not known") {
					t.Fatalf("a delete cut off before its answer = %v, want UNKNOWN naming %s as perhaps left", err, stream)
				}
				if streamThere(t, direct, stream) {
					t.Fatalf("%s is still there: the relay kept the delete from the hub", stream)
				}
			})
		}
	}
}

// While a stream's group has no leader, a member without a copy answers `stream not found` of a
// stream that is there, so that answer does not show that a delete landed. The hub here answers it to
// the stream's first read and its info to the second, and never answers the delete: UNKNOWN, since
// its names still list the stream. The control is a hub whose names no longer list it.
func TestARestoresUnansweredDeleteOfAListedStreamThatAMemberAnswersNotFoundIsUnknown(t *testing.T) {
	t.Parallel()
	const stream = "KV_delete_leaderless"
	for _, row := range []struct {
		name   string
		listed []string
	}{
		{"the names list it", []string{stream}},
		{"control: the names do not list it", []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartConfig(t, "", nil, true)
			hub, err := testnats.ConnectSeed(t, uri, "")
			if err != nil {
				t.Fatalf("connect the hub's stand-in: %v", err)
			}
			t.Cleanup(hub.Close)
			names, err := json.Marshal(map[string]any{"total": len(row.listed), "offset": 0, "limit": 1024, "streams": row.listed})
			if err != nil {
				t.Fatal(err)
			}
			info := []string{
				`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`,
				`{"config":{"name":"` + stream + `"},"state":{}}`,
			}
			for subject, answers := range map[string][]string{
				fmt.Sprintf(natsserver.JSApiStreamDeleteT, stream): nil,
				fmt.Sprintf(natsserver.JSApiStreamInfoT, stream):   info,
				natsserver.JSApiStreams:                            {string(names)},
			} {
				if _, err := hub.Subscribe(subject, func(msg *natsgo.Msg) {
					if len(answers) == 0 {
						return
					}
					_ = msg.Respond([]byte(answers[0]))
					if len(answers) > 1 {
						answers = answers[1:]
					}
				}); err != nil {
					t.Fatalf("answer %s: %v", subject, err)
				}
			}
			if err := hub.Flush(); err != nil {
				t.Fatal(err)
			}
			nc, err := testnats.ConnectSeed(t, uri, "")
			if err != nil {
				t.Fatalf("connect the restore: %v", err)
			}
			t.Cleanup(nc.Close)

			w := productionWaits(clock.Real())
			w.request = time.Second
			err = deleteNow(t.Context(), w, nc, stream, "delete "+stream+" before its restore")
			if len(row.listed) == 0 {
				if err != nil {
					t.Fatalf("control: an unanswered delete of a stream that the names do not list = %v, want the restore to go on", err)
				}
				return
			}
			var remains *leftoverRemains
			if !errors.As(err, &remains) || !strings.Contains(err.Error(), stream+" is still there") {
				t.Fatalf("an unanswered delete of a stream that the names list = %v, want UNKNOWN naming %s as perhaps left", err, stream)
			}
		})
	}
}

// The operator's connection connects again by itself, so the last part of a snapshot, which the hub
// expects no answer to, can be lost on its way. With its last piece lost, the end marker still ends
// the snapshot without an error of jsm.go's; with the end marker lost, jsm.go waits for it for ever.
// Either backup is an error and leaves no manifest, since `buckets recreate` deletes what a manifest
// covers. The control is the same backup with nothing lost.
func TestABackupThatLostTheEndOfItsSnapshotWritesNoManifest(t *testing.T) {
	t.Parallel()
	const bucket = "backup_cut"
	for _, row := range []struct {
		name  string
		loses snapshotPart
		want  string
	}{
		{"its last piece is lost", lastPiece, "the snapshot of KV_" + bucket + " cannot be restored: it does not read to its end"},
		{"its end marker is lost", endMarker, "snapshot KV_" + bucket + ": the hub sent nothing more for 2s"},
		{"control: nothing is lost", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := &answerRelay{loses: row.loses}
			relayed, direct := relayedStream(t, "KV_"+bucket, relay)
			js, err := direct.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			// More than one piece of random bytes, which do not compress.
			value := make([]byte, 4096)
			for key := range 50 {
				if _, err := rand.Read(value); err != nil {
					t.Fatal(err)
				}
				if _, err := js.Publish(fmt.Sprintf("$KV.%s.%d", bucket, key), value); err != nil {
					t.Fatalf("store a record: %v", err)
				}
			}
			dir := t.TempDir()
			w := productionWaits(clock.Real())
			w.request = 2 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			_, err = backupWithin(ctx, w, relayed, dir, []string{bucket}, io.Discard)
			_, noManifest := os.Stat(filepath.Join(dir, ManifestFile))
			if row.loses == "" {
				if err != nil || noManifest != nil {
					t.Fatalf("control: the backup of a whole archive = %v, its manifest %v; want both there", err, noManifest)
				}
				return
			}
			if !relay.lost.Load() {
				t.Fatalf("the relay kept nothing back, want the snapshot's %s", row.loses)
			}
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the backup whose %s was lost = %v, want an error that says %q", row.loses, err, row.want)
			}
			if !errors.Is(noManifest, os.ErrNotExist) {
				t.Fatalf("the backup whose %s was lost left a manifest (%v), by which recreate would delete the bucket", row.loses, noManifest)
			}
		})
	}
}
