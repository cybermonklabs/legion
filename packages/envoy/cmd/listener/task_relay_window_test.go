package main

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
)

// relayWatcher is relay's watcher, nil until the relay opened the bucket.
func relayWatcher(relay *taskRelay) *kvwatch.Watcher {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.watcher
}

// heldTask is what relay holds of key: its record of the key, what it last relayed of it, and
// whether it holds a record of it at all.
func heldTask(relay *taskRelay, key string) (taskRecord, taskRelayed, bool) {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	record, held := relay.records[key]
	return record, relay.relayed[key], held
}

// watchRelayThrough puts in place of relay's watcher one made as the relay's open makes its own
// (taskRelay.newWatcher), logging through log, on a handle of the same bucket whose watches hold the
// read in its window (kvwatchtest.WindowWatch), and returns the watcher and that handle. Its read
// is a whole read of the bucket over the records the relay already holds, as a rewatch's is: the
// relay's records, and what it relayed of them, are the relay's own and stay (taskCache.BeginRead).
// The new watcher is started before it takes the old one's place, so the relay's repair, which
// rewatches a watcher whose copy needs a read nothing is making (kvwatch.Watcher.NeedsRead), never
// finds one whose read has not begun; the old one is then ended, which deletes its consumer.
func watchRelayThrough(t *testing.T, relay *taskRelay, log *slog.Logger) (*kvwatch.Watcher, *kvwatchtest.WindowWatch) {
	t.Helper()
	old := relayWatcher(relay)
	kv := old.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	watcher := relay.newWatcher(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), log)
	watcher.Start()
	relay.mu.Lock()
	relay.watcher = watcher
	relay.mu.Unlock()
	old.End(testwait.Context(t))
	return watcher, window
}

// requireSettling fails the test once records, the log of a watcher the test made, holds the WARN
// kvwatch writes for a read that could not read its bucket past its barrier: that read removes
// nothing, completes nothing and is read again, so no wait for its completion ends on it.
func requireSettling(t *testing.T, records *logtest.Recorder) {
	t.Helper()
	for _, record := range records.Records() {
		if record.Level != slog.LevelWarn || !strings.Contains(record.Message, "could not read its bucket past a barrier") {
			continue
		}
		var cause string
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				cause = attr.Value.String()
			}
			return true
		})
		t.Fatalf("the relay's read did not complete: its watcher logged %q (%s), so it removes nothing and relays nothing it has not delivered", record.Message, cause)
	}
}

// A task the relay holds from an earlier read is stored again, and another claim's task is stored
// for the first time, after the relay's read of the bucket made its consumer and before the read
// began. The read under test is a new watch's whole read over the records the relay holds, as a
// rewatch's is (watchRelayThrough). Its consumer was made when the bucket held the first task's
// older record alone, so its scan delivers that record or the newer one that replaced it, and every
// delivery after the scan's end is held. A read that completes at its scan's end leaves the relay
// without the record its scan did not deliver: the new task, and, where the scan delivered the
// older record, the newer one too, until each is delivered. The relay's read writes no barrier
// (its holder writes no key of the bucket, taskRelay.newWatcher): it reads every key the bucket
// holds from the stream's leader before it completes, so the relay holds each, and the session
// holding the first task's role is relayed its newer value once, not again: once the held
// deliveries go on, a marker written after the read completed, a task of another role the session
// holds, is the next frame the session receives, and the relay logged relaying the first task's
// two records alone.
// Every wait ends on its fact, bounded by the test binary's deadline alone (testwait).
func TestATaskWrittenAsTheRelaysReadStartsIsStillRelayedOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_task_window"
	rewritten, stored, marker := "legion-infra-infra-8444-1-implementer", "legion-infra-infra-8444-2-implementer", "legion-infra-infra-8444-3-implementer"
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	session := startTaskStandIn(t, rig.url, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, rewritten)
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, marker)
	epoch := taskEpoch(t, js)
	relay := rig.tasks

	before := putTask(t, kv, rewritten, 1)
	testwait.Receive(t, "the relay to relay the task stored before the read", session.tasks).require(t, rewritten, legiontasks.OpPut, epoch, before, encodedTask(t, 1))
	testwait.Eventually(t, "the relay's earlier read to complete and the relay to hold the task it relayed", func() bool {
		record, sent, held := heldTask(relay, rewritten)
		watcher := relayWatcher(relay)
		return watcher != nil && watcher.Following() && held && record.revision == before && sent.revision == before
	})

	watcher, window := watchRelayThrough(t, relay, relay.logger.Slog())
	testwait.Receive(t, "the read's consumer to be made", window.Made())
	again := putTask(t, kv, rewritten, 2)
	first := putTask(t, kv, stored, 1)
	if record, _, _ := heldTask(relay, rewritten); record.revision != before {
		t.Fatalf("the relay holds %s at revision %d before its read began, want the earlier read's %d: the order this row forces did not hold", rewritten, record.revision, before)
	}
	if _, _, held := heldTask(relay, stored); held {
		t.Fatalf("the relay holds %s before its read began: the order this row forces did not hold", stored)
	}
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after both
	// records and waits for its consumer to deliver them and the barrier.
	testwait.Eventually(t, "the read to follow its bucket or store its barrier", func() bool {
		return watcher.Following() || lastTaskRevision(t, js) > first
	})
	if !watcher.Following() {
		window.LetThrough()
		testwait.Eventually(t, "the read to complete past its barrier", watcher.Following)
	}
	if record, _, held := heldTask(relay, rewritten); !held || record.op != legiontasks.OpPut || record.revision != again {
		t.Fatalf("the relay holds %s as op %q at revision %d (held %v) once its read completed, want the put stored in the read's window at revision %d",
			rewritten, record.op, record.revision, held, again)
	}
	if record, _, held := heldTask(relay, stored); !held || record.op != legiontasks.OpPut || record.revision != first {
		t.Fatalf("the relay holds %s as op %q at revision %d (held %v) once its read completed, want the put stored in the read's window at revision %d",
			stored, record.op, record.revision, held, first)
	}
	testwait.Receive(t, "the relay to relay the task stored again in the read's window", session.tasks).require(t, rewritten, legiontasks.OpPut, epoch, again, encodedTask(t, 2))
	// The read's own result is read above; every delivery held after its scan goes on from here, as
	// a live watch's does, whether or not the read waited for them.
	window.LetThrough()

	written := putTask(t, kv, marker, 1)
	frame := testwait.Receive(t, "the relay to relay the marker written once the read completed", session.tasks)
	if frame.claim == rewritten {
		t.Fatalf("the session was relayed %s again (op %q, revision %d) after its value at revision %d: the relay relayed the task stored in the read's window twice",
			rewritten, frame.op, frame.revision, again)
	}
	frame.require(t, marker, legiontasks.OpPut, epoch, written, encodedTask(t, 1))
	if revisions := relayedRevisions(rig, rewritten); !slices.Equal(revisions, []uint64{before, again}) {
		t.Fatalf("the relay logged relaying %s at revisions %v, want %d and %d once each", rewritten, revisions, before, again)
	}
}

// The task relay reads the bucket under the grant a hub renders for the listener's own NATS user
// (testnats.ListenerGrant, natsgrant.Listener's subjects), which reads the task bucket
// (natsgrant.KVRead) and writes none of its keys; a second user, the server's admin, writes the
// bucket as the daemon does. Before the read under test the writer puts a key and deletes it, so
// the read's consumer, made over that delete, scans it, and puts another key, which the relay's
// earlier read holds, and then purges that key's one record, so the bucket holds no message of it.
// The read under test is a new watch's whole read over the records the relay holds
// (watchRelayThrough), held in its window, where the writer puts the first key again. The read
// completes (a read that instead logs that it could not read its bucket past its barrier, as one
// whose barrier the grant refuses does, fails the row there, naming that line) holding the put,
// read as it completes and before any delivery held after its scan goes on, so only the read
// itself can have brought the put in; the relay reads the bucket again on a schedule only an hour
// after a read, so no scheduled read stands in for it. The session holding the key's role is then
// relayed the put, and the relay no longer holds the purged key, which the read found no evidence
// of. Every wait ends on its fact, bounded by the test binary's deadline alone (testwait).
func TestATaskRelayUnderTheListenersGrantCompletesItsReadAndKeepsTheWindowWrite(t *testing.T) {
	t.Parallel()
	const machineID, sessionID = "test-machine", "ses_task_granted_window"
	rewritten, purged := "legion-infra-infra-8444-4-implementer", "legion-infra-infra-8444-5-implementer"
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, machineID)})
	admin := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream as the bucket's writer: %v", err)
	}
	kv := createTaskBucketOn(t, js)
	putTask(t, kv, rewritten, 1)
	deleteTask(t, kv, rewritten)
	deleted := lastTaskRevision(t, js)
	held := putTask(t, kv, purged, 2)

	rig := newTaskRigAs(t, granted.URL(), machineID, time.Hour, nil, bus.WithEnvironment(testnats.SeedOnly(seed)))
	rig.relays.setOwned(true)
	session := startTaskStandInOn(t, admin, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	claimTaskRole(t, rig.sessionConsumerRig, sessionID, rewritten)
	epoch := taskEpoch(t, js)
	relay := rig.tasks
	testwait.Eventually(t, "the relay to hold the delete of one key and the put of the other", func() bool {
		gone, _, holdsGone := heldTask(relay, rewritten)
		kept, _, holdsKept := heldTask(relay, purged)
		return holdsGone && gone.op == legiontasks.OpDelete && gone.revision == deleted && holdsKept && kept.revision == held
	})
	testwait.Receive(t, "the relay to relay the delete to the session holding its role", session.tasks).require(t, rewritten, legiontasks.OpDelete, epoch, deleted, nil)

	// The writer purges the other key's record by its subject, as it purges an old delete marker:
	// the bucket holds no message of it, and no watch delivers anything for it.
	stream, err := js.Stream(testwait.Context(t), legiontasks.Stream)
	if err != nil {
		t.Fatalf("read the task bucket's stream as its writer: %v", err)
	}
	if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSubject("$KV."+legiontasks.Bucket+"."+purged)); err != nil {
		t.Fatalf("purge %s's record as the bucket's writer: %v", purged, err)
	}
	if _, _, holds := heldTask(relay, purged); !holds {
		t.Fatalf("the relay no longer holds %s before the read under test began: this row is about a read that must drop it", purged)
	}

	records := &logtest.Recorder{}
	watcher, window := watchRelayThrough(t, relay, slog.New(records))
	testwait.Receive(t, "the read's consumer to be made", window.Made())
	again := putTask(t, kv, rewritten, 3)
	if record, _, _ := heldTask(relay, rewritten); record.revision != deleted {
		t.Fatalf("the relay holds %s at revision %d before its read began, want the delete at %d: the order this row forces did not hold", rewritten, record.revision, deleted)
	}
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after the put and
	// waits for its consumer to deliver both, or reports that it could not read past its barrier.
	testwait.Eventually(t, "the read to follow its bucket or store its barrier", func() bool {
		requireSettling(t, records)
		return watcher.Following() || lastTaskRevision(t, js) > again
	})
	if !watcher.Following() {
		window.LetThrough()
		testwait.Eventually(t, "the read to complete past its barrier", func() bool {
			requireSettling(t, records)
			return watcher.Following()
		})
	}
	if record, _, holds := heldTask(relay, rewritten); !holds || record.op != legiontasks.OpPut || record.revision != again {
		t.Fatalf("the relay holds %s as op %q at revision %d (held %v) once its read completed, want the put stored in the read's window at revision %d",
			rewritten, record.op, record.revision, holds, again)
	}
	// The read's own result is read above; every delivery held after its scan goes on from here.
	window.LetThrough()
	testwait.Receive(t, "the relay to relay the put stored in the read's window", session.tasks).require(t, rewritten, legiontasks.OpPut, epoch, again, encodedTask(t, 3))
	if record, _, holds := heldTask(relay, purged); holds {
		t.Fatalf("the relay still holds %s as op %q at revision %d once its read completed, which the bucket holds no message of", purged, record.op, record.revision)
	}
}
