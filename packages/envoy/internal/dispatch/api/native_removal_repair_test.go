package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// catchupBucket is a NATS server of the row's own, which holds catch-up's bucket
// envoy_context_records where the row makes it, and Dispatch's read of its served key
// (NewBusServedReader over envoybus.ConnectCatchupServed), connected before the row starts any
// process and closed at the test's end. The read's connection reconnects after a drop, and a stop
// and a start of the server keep its store and its URL, so the key stays there across them.
type catchupBucket struct {
	server *testnats.Server
	url    string
	kv     natsgo.KeyValue
	read   *BusServedReader
}

// startCatchupBucket starts the row's NATS server, makes envoy_context_records on it where made is
// true, and connects the read to it.
func startCatchupBucket(t *testing.T, made bool) catchupBucket {
	t.Helper()
	server, url := testnats.Start(t)
	bucket := catchupBucket{server: server, url: url}
	if made {
		bucket.kv = testnats.CreateKeyValueOn(t, testnats.Connect(t, url), &natsgo.KeyValueConfig{Bucket: native.ContextRecordsBucket})
	}
	bucket.read = newServedRead(t, (&connectCount{url: url}).connect)
	if err := bucket.read.Connect(); err != nil {
		t.Fatalf("connect Dispatch's read of catch-up's served key: %v", err)
	}
	return bucket
}

// newServedRead is a read of catch-up's served key whose connections connect makes, closed at the
// test's end.
func newServedRead(t *testing.T, connect func() (*envoybus.CatchupServedReader, error)) *BusServedReader {
	t.Helper()
	read := NewBusServedReader(connect)
	testcleanup.Add(t, func() {
		if err := read.Close(); err != nil {
			t.Errorf("close Dispatch's read of catch-up's served key: %v", err)
		}
	})
	return read
}

// connectCount connects Dispatch's read of catch-up's served key to url, and counts the connects
// that run.
type connectCount struct {
	url     string
	running atomic.Int32
}

func (c *connectCount) connect() (*envoybus.CatchupServedReader, error) {
	c.running.Add(1)
	defer c.running.Add(-1)
	return envoybus.ConnectCatchupServed("dispatch-catchup-served-test", []string{c.url}, func(string) (string, bool) { return "", false })
}

// markServed puts catch-up's marker on the served key as catch-up's store writes it: a KV create,
// which sends the expectation header the read takes as catch-up's own.
func (b catchupBucket) markServed(t *testing.T) {
	t.Helper()
	marker, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode catch-up's served marker: %v", err)
	}
	if _, err := b.kv.Create(listenerwire.CatchupServedKey, marker); err != nil {
		t.Fatalf("put catch-up's marker on the served key: %v", err)
	}
}

// restoreBeforeTheTurnOn deletes the turn-on record as a restore of the database to a time before
// the turn-on leaves it, with no turn-off record: in one transaction it reads the definition of the
// record's row trigger (pg_get_triggerdef), drops the trigger, deletes the record and makes the
// trigger again from that definition, so the trigger it leaves is the migration's.
func restoreBeforeTheTurnOn(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the restore: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var definition string
	if err := tx.QueryRow(ctx, `
		select pg_catalog.pg_get_triggerdef(oid) from pg_catalog.pg_trigger
		where tgrelid = 'public.native_removal_latch'::regclass and tgname = 'native_removal_latch_kept'`).Scan(&definition); err != nil {
		t.Fatalf("read the definition of native_removal_latch_kept: %v", err)
	}
	if _, err := tx.Exec(ctx, `drop trigger native_removal_latch_kept on public.native_removal_latch`); err != nil {
		t.Fatalf("drop native_removal_latch_kept: %v", err)
	}
	if deleted, err := tx.Exec(ctx, `delete from public.native_removal_latch`); err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("delete the turn-on record: %v, %d rows, want the one record", err, deleted.RowsAffected())
	}
	if _, err := tx.Exec(ctx, definition); err != nil {
		t.Fatalf("make native_removal_latch_kept again from %q: %v", definition, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the restore: %v", err)
	}
}

// repairProcess is one server process of a row: its latch, run on served, and the live
// server_processes row the test registered for it on database, which reports the latch's setting.
type repairProcess struct {
	*servingLatch
	database, served *store.Store
	options          latchOptions
	instance         string
}

// startRepairProcess registers the process's row and starts its latch with options, and requires
// its /healthz to report its setting.
func startRepairProcess(t *testing.T, database, served *store.Store, options latchOptions) *repairProcess {
	t.Helper()
	value := "'off'"
	if options.setting {
		value = "'on'"
	}
	process := &repairProcess{database: database, served: served, options: options, instance: insertLiveProcess(t, database, value)}
	process.servingLatch = startLatchWith(t, served, options)
	requireSetting(t, process.latch, database, options.setting)
	return process
}

// restart ends the process, deregisters its row, and starts another of the same options in its
// place, as a restart of its pod does.
func (p *repairProcess) restart(t *testing.T) *repairProcess {
	t.Helper()
	p.stop()
	p.deregister(t)
	return startRepairProcess(t, p.database, p.served, p.options)
}

// deregister deletes the process's row.
func (p *repairProcess) deregister(t *testing.T) {
	t.Helper()
	if _, err := p.database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, p.instance); err != nil {
		t.Fatalf("deregister %s: %v", p.instance, err)
	}
}

// restoredStack is the start of each row of a restore on a database whose turn-on facts do not
// hold, since the recording release's start time is an hour old: the turn-on record exists, a
// process whose setting is on starts beside it (Start, then Run) with read as its read of catch-up's
// served key, and then the record is deleted as a restore to a time before the turn-on deletes it.
func restoredStack(t *testing.T, database *store.Store, read ServedReader) *repairProcess {
	t.Helper()
	seedRecording(t, database, time.Hour, time.Hour, time.Minute)
	writeTurnOnRecord(t, database)
	process := startRepairProcess(t, database, database, latchOptions{setting: true, inboxPrefixSet: true, served: read, start: true})
	restoreBeforeTheTurnOn(t, database)
	return process
}

// requireSetting requires latch's /healthz object to report setting.
func requireSetting(t *testing.T, latch *Latch, database *store.Store, setting bool) {
	t.Helper()
	if got := healthzObject(t, turnOffHealthz(t, latch, database))["setting"]; got != setting {
		t.Fatalf("/healthz of a process whose setting is %t reports the setting %v", setting, got)
	}
}

// requireServedRead requires latch's /healthz object, given reads of both records, to hold
// served_read with answer and its time at, or null where answer is "".
func requireServedRead(t *testing.T, what string, latch *Latch, database *store.Store, answer string, at time.Time) {
	t.Helper()
	object := healthzObject(t, turnOffHealthz(t, latch, database))
	member, present := object["served_read"]
	if !present {
		t.Fatalf("%s: native_removal = %v, want a served_read member", what, object)
	}
	if answer == "" {
		if member != nil {
			t.Fatalf("%s: served_read = %v, want null", what, member)
		}
		return
	}
	read, _ := member.(map[string]any)
	if read == nil || read["answer"] != answer {
		t.Fatalf("%s: served_read = %v, want the answer %s", what, member, answer)
	}
	requireMemberTime(t, what+": served_read.at", read["at"], &at)
}

// requireRemovalAsksCatchUp requires a person's subscriber DELETE of the frame's session to take the
// step's path: it asks catch-up, remover, once more, for that session, and answers 204 once catch-up
// has removed the session's contexts.
func (f latchFrame) requireRemovalAsksCatchUp(t *testing.T, what string, remover *fakeRemoval) {
	t.Helper()
	asked := len(remover.sent())
	f.listener.mu.Lock()
	f.listener.interests[f.session] = []string{issueSubscriberBase(f.key) + ".>"}
	f.listener.mu.Unlock()
	path := "/api/v1/issues/" + f.key + "/subscribers/" + f.session
	response := dispatchRequest(t, f.handler, http.MethodDelete, path, nil, "alice")
	sent := remover.sent()
	if response.Code != http.StatusNoContent || len(sent) != asked+1 || sent[len(sent)-1].SessionID != f.session {
		t.Fatalf("%s: a person's DELETE %s answered %d %s and catch-up was sent %+v, want one request for %s after the %d before it, and 204",
			what, path, response.Code, response.Body.String(), sent, f.session, asked)
	}
}

// requireRemovalAsAtMainAskingNothing is requireRemovalAsAtMain with catch-up, remover, asked
// nothing.
func (f latchFrame) requireRemovalAsAtMainAskingNothing(t *testing.T, what string, remover *fakeRemoval) {
	t.Helper()
	f.requireRemovalAsAtMain(t, what)
	if sent := remover.sent(); len(sent) != 0 {
		t.Fatalf("%s: catch-up was sent %+v, want nothing", what, sent)
	}
}

// stepFrame is the server of process, with remover as its catch-up removal. A database holds one,
// since its issue's project is the same in every frame; a removal decides its path from its own
// read of the turn-on record, never from the server's latch, so a row whose processes follow each
// other keeps the first one's server.
func stepFrame(t *testing.T, process *repairProcess) (latchFrame, *fakeRemoval) {
	t.Helper()
	remover := &fakeRemoval{}
	return newLatchFrameWith(t, process.database, process.served, process.latch, remover), remover
}

// hangingRead is a read of catch-up's served key that answers nothing until its context ends.
type hangingRead struct{}

func (hangingRead) ReadServed(ctx context.Context) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// After a restore of Dispatch's database to a time before the turn-on, on a stack whose value is on
// and whose database holds neither the turn-on record nor the turn-off record, Dispatch writes the
// record again once its read of catch-up's served key answers served, at its start or on a tick,
// with no wait of the turn-on's facts, which no row's database holds: a removal then asks catch-up.
// On any other answer it writes nothing, and a removal answers as at main. Each row has a database
// of its own and, where it reads the key, a NATS server of its own, whose served key catch-up's
// marker is put on with a KV create.
func TestARestoredStackRelatchesOnCatchupsServedKey(t *testing.T) {
	// Not parallel: read_hangs holds Start to its 3 s bound on the wall clock, which the load of the
	// tests beside it could make it miss.

	// (1) The key is present and the process restarts: its start writes the record before the
	// first removal, which asks catch-up, and served_read is then null.
	t.Run("served_at_restart", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, true)
		bucket.markServed(t)
		restarted := restoredStack(t, database, bucket.read).restart(t)
		requireTurnOnRecord(t, database, true, "after the restart's start")
		frame, remover := stepFrame(t, restarted)
		frame.requireRemovalAsksCatchUp(t, "after the restart", remover)
		requireHealthz(t, "after the restart", turnOnHealthz(t, restarted.latch, database), true)
		requireServedRead(t, "after the restart", restarted.latch, database, "", time.Time{})
	})

	// (2) The key is present and the process runs on: its next tick writes the record, a removal
	// then asks catch-up, and served_read is then null.
	t.Run("served_within_a_tick", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, true)
		bucket.markServed(t)
		process := restoredStack(t, database, bucket.read)
		frame, remover := stepFrame(t, process)
		process.tick(t)
		requireTurnOnRecord(t, database, true, "after the tick")
		frame.requireRemovalAsksCatchUp(t, "after the tick", remover)
		requireServedRead(t, "after the tick", process.latch, database, "", time.Time{})
	})

	// (3) No bucket exists: neither the restart nor a tick writes the record, and a removal answers
	// as at main, 204 with the follow gone.
	t.Run("no_bucket", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, false)
		restarted := restoredStack(t, database, bucket.read).restart(t)
		requireTurnOnRecord(t, database, false, "after the restart with no bucket")
		restarted.tick(t)
		requireTurnOnRecord(t, database, false, "after a tick with no bucket")
		frame, remover := stepFrame(t, restarted)
		frame.requireRemovalAsAtMainAskingNothing(t, "with no bucket", remover)
	})

	// (4) The read fails at the restart, the NATS server being stopped: a removal answers as at main,
	// never 503, and served_read reports read_failed at the start's time on the latch's clock. Once
	// the server is started again and the read answers, the next tick writes the record.
	t.Run("read_fails_then_served", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, true)
		bucket.markServed(t)
		process := restoredStack(t, database, bucket.read)
		bucket.server.Stop(t)
		restarted := process.restart(t)
		requireTurnOnRecord(t, database, false, "after the restart with NATS stopped")
		frame, remover := stepFrame(t, restarted)
		frame.requireRemovalAsAtMainAskingNothing(t, "while NATS is stopped", remover)
		requireServedRead(t, "while NATS is stopped", restarted.latch, database, "read_failed", restarted.fake.Now())

		bucket.server.Start(t)
		if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			served, err := bucket.read.ReadServed(ctx)
			return err == nil && served
		}) {
			t.Fatal("the read of catch-up's served key did not answer served within 10 s of the NATS server's start")
		}
		restarted.tick(t)
		requireTurnOnRecord(t, database, true, "after a tick once the read answers")
		frame.requireRemovalAsksCatchUp(t, "once the read answered", remover)
		requireServedRead(t, "once the read answered", restarted.latch, database, "", time.Time{})
	})

	// (5) The bucket holds no served key, and in a second row a delete marker is the key's last
	// entry: neither the restart nor a tick writes the record, and served_read reports absent.
	for _, row := range []struct {
		name   string
		marked bool
	}{{"no_key", false}, {"delete_marker", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			bucket := startCatchupBucket(t, true)
			if row.marked {
				bucket.markServed(t)
				if err := bucket.kv.Delete(listenerwire.CatchupServedKey); err != nil {
					t.Fatalf("put a delete marker on the served key: %v", err)
				}
			}
			restarted := restoredStack(t, database, bucket.read).restart(t)
			requireTurnOnRecord(t, database, false, "after the restart")
			requireServedRead(t, "after the restart", restarted.latch, database, "absent", restarted.fake.Now())
			restarted.tick(t)
			requireTurnOnRecord(t, database, false, "after a tick")
			requireServedRead(t, "after a tick", restarted.latch, database, "absent", restarted.fake.Now())
			frame, remover := stepFrame(t, restarted)
			frame.requireRemovalAsAtMainAskingNothing(t, "with no served key", remover)
		})
	}

	// (6) A read that answers nothing until its context ends holds the start for the read's bound
	// alone: Start returns within 3 s, served_read reports read_failed, and a removal answers as at
	// main. Neither this nor its parent runs in parallel, so no test beside it loads the machine.
	t.Run("read_hangs", func(t *testing.T) {
		database := storetest.Open(t)
		seedRecording(t, database, time.Hour, time.Hour, time.Minute)
		writeTurnOnRecord(t, database)
		restoreBeforeTheTurnOn(t, database)
		insertLiveProcess(t, database, "'on'")
		fake := clocktest.New(time.Date(2026, time.December, 21, 9, 0, 0, 0, time.UTC))
		latch := NewLatch(database.Pool, true, true, turnOnRecordCommit, fake, hangingRead{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := make(chan error, 1)
		began := time.Now()
		go func() {
			_, err := latch.Start(ctx)
			started <- err
		}()
		err, returned := testwait.Within(started, 5*time.Second)
		took := time.Since(began)
		if !returned {
			cancel()
			<-started
			t.Fatalf("Start beside a read that never answers had not returned after %s, want it within 3 s", took)
		}
		if err != nil || took >= 3*time.Second {
			t.Fatalf("Start beside a read that never answers returned %v after %s, want no error within 3 s", err, took)
		}
		requireSetting(t, latch, database, true)
		requireTurnOnRecord(t, database, false, "after a read that never answered")
		requireServedRead(t, "after a read that never answered", latch, database, "read_failed", fake.Now())
		remover := &fakeRemoval{}
		newLatchFrameWith(t, database, database, latch, remover).requireRemovalAsAtMainAskingNothing(t, "after a read that never answered", remover)
	})

	// (7) The value is off and the key is present, with no turn-on record: neither the start nor a
	// tick writes the turn-on record or the turn-off record, and served_read is null.
	t.Run("value_off", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, true)
		bucket.markServed(t)
		seedRecording(t, database, time.Hour, time.Hour, time.Minute)
		writeTurnOnRecord(t, database)
		restoreBeforeTheTurnOn(t, database)
		process := startRepairProcess(t, database, database, latchOptions{inboxPrefixSet: true, served: bucket.read, start: true})
		process.tick(t)
		requireTurnOnRecord(t, database, false, "with the value off")
		if turnOffRecorded(t, database) {
			t.Fatal("a process whose value is off wrote the turn-off record with no turn-on record")
		}
		requireServedRead(t, "with the value off", process.latch, database, "", time.Time{})
	})

	// (8) The key is present and a live process below the step's protocol is registered: the
	// write's own read of the fleet refuses it, no record is written, and pending names that
	// process alone.
	t.Run("below_protocol", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, true)
		bucket.markServed(t)
		process := restoredStack(t, database, bucket.read)
		instance := uuid.NewString()
		if err := registerOlderBuild(t.Context(), database.Pool, instance); err != nil {
			t.Fatalf("register an older build: %v", err)
		}
		row, _ := readRegisteredRow(t, database, instance)
		process.tick(t)
		requireTurnOnRecord(t, database, false, "beside a live older row")
		requireHealthz(t, "beside a live older row", turnOnHealthz(t, process.latch, database), false, pendingProcess(instance, row.HeartbeatAt))
		requireNoRecordBesideALiveOlderRow(t, database)
	})

	// (9) The record is present, and a second process whose value is off runs beside the one whose
	// value is on: its tick writes the turn-off record, /healthz reports it present, and while both
	// records exist the step is on and a removal asks catch-up. In turn_off_write_fails that write
	// fails, and /healthz reports the record absent. In turn_off, every process is rolled to the
	// value off and the turn-off command deletes the turn-on record; then the value is turned on
	// again with the key present, and the record stays unwritten until the turn-on's facts hold,
	// when it is written, the turn-off record is gone, /healthz reports the step on and a removal
	// asks catch-up.
	for _, row := range []struct {
		name       string
		writeFails bool
	}{{"turn_off", false}, {"turn_off_write_fails", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			bucket := startCatchupBucket(t, true)
			bucket.markServed(t)
			seedRecording(t, database, time.Hour, time.Hour, time.Minute)
			writeTurnOnRecord(t, database)
			on := startRepairProcess(t, database, database, latchOptions{setting: true, inboxPrefixSet: true, served: bucket.read, start: true})
			offStore := database
			if row.writeFails {
				offStore = storeOfRoleWithout(t, database, "insert on native_removal_turn_off")
			}
			off := startRepairProcess(t, database, offStore, latchOptions{inboxPrefixSet: true, served: bucket.read})
			off.tick(t)
			requireTurnOffRecord(t, database, off.latch, !row.writeFails, "after the tick of the process whose value is off")
			requireTurnOffRecord(t, database, on.latch, !row.writeFails, "after the tick of the process whose value is off")
			requireHealthz(t, "beside the process whose value is off", turnOnHealthz(t, on.latch, database), true)
			frame, remover := stepFrame(t, on)
			frame.requireRemovalAsksCatchUp(t, "beside the process whose value is off", remover)
			if row.writeFails {
				return
			}

			on.stop()
			on.deregister(t)
			if _, err := TurnOffNativeRemoval(t.Context(), database.Pool, turnOffApproval); err != nil {
				t.Fatalf("the turn-off command once every process reports the value off: %v", err)
			}
			requireTurnOnRecord(t, database, false, "after the turn-off command")
			off.stop()
			off.deregister(t)

			seedRecordingAt(t, database, turnOnWriteAt.Add(-time.Hour), turnOnWriteAt.Add(-time.Hour), turnOnWriteAt.Add(-time.Minute))
			again := startRepairProcess(t, database, database, latchOptions{setting: true, inboxPrefixSet: true, served: bucket.read, start: true, at: &turnOnWriteAt})
			requireTurnOnRecord(t, database, false, "after the start beside the turn-off record")
			requireServedRead(t, "after the start beside the turn-off record", again.latch, database, "", time.Time{})
			again.tick(t)
			requireTurnOnRecord(t, database, false, "after a tick while the turn-on's facts do not hold")
			seedFactsHeldAt(t, database, turnOnWriteAt)
			again.tick(t)
			requireTurnOnRecord(t, database, true, "after a tick once the turn-on's facts hold")
			requireTurnOffRecord(t, database, again.latch, false, "after the turn-on record's write")
			requireHealthz(t, "after the turn-on record's write", turnOnHealthz(t, again.latch, database), true)
			frame.requireRemovalAsksCatchUp(t, "after the turn-on record's write", remover)
		})
	}

	// (10) NATS is down at the start and comes up with no restart. The read starts with no
	// connection, as a connect that failed at the start leaves it, and the start's read starts a
	// connect that waits on the stopped server, which holds the start for the read's bound alone:
	// Start returns within 3 s and served_read reports read_failed. Once that connect has given up
	// and the server is up again, the first tick connects, reads catch-up's marker and writes the
	// record, so within one sweep interval of the server's start. Not parallel, as read_hangs.
	t.Run("nats_up_without_restart", func(t *testing.T) {
		database := storetest.Open(t)
		bucket := startCatchupBucket(t, true)
		bucket.markServed(t)
		seedRecording(t, database, time.Hour, time.Hour, time.Minute)
		writeTurnOnRecord(t, database)
		restoreBeforeTheTurnOn(t, database)
		bucket.server.Stop(t)
		connects := &connectCount{url: bucket.url}
		read := newServedRead(t, connects.connect)
		began := time.Now()
		process := startRepairProcess(t, database, database, latchOptions{setting: true, inboxPrefixSet: true, served: read, start: true})
		if took := time.Since(began); took >= 3*time.Second {
			t.Fatalf("a start whose read waits on a connect to a stopped NATS server took %s, want it within 3 s", took)
		}
		requireTurnOnRecord(t, database, false, "at a start with NATS stopped")
		requireServedRead(t, "at a start with NATS stopped", process.latch, database, "read_failed", process.fake.Now())
		if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool { return connects.running.Load() == 0 }) {
			t.Fatal("the connect the start's read began was still running 30 s later")
		}

		bucket.server.Start(t)
		frame, remover := stepFrame(t, process)
		process.tick(t)
		requireTurnOnRecord(t, database, true, "after the first tick once NATS is up")
		frame.requireRemovalAsksCatchUp(t, "after the first tick once NATS is up", remover)
		requireServedRead(t, "after the first tick once NATS is up", process.latch, database, "", time.Time{})
	})
}
