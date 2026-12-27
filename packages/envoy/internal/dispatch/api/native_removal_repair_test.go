package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type catchupBucket struct {
	server *testnats.Server
	url    string
	kv     natsgo.KeyValue
	read   *BusServedReader
}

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

type connectCount struct {
	url     string
	running atomic.Int32
}

func (c *connectCount) connect() (*envoybus.CatchupServedReader, error) {
	c.running.Add(1)
	defer c.running.Add(-1)
	return envoybus.ConnectCatchupServed("dispatch-catchup-served-test", []string{c.url}, func(string) (string, bool) { return "", false }, "")
}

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

type repairProcess struct {
	*servingLatch
	database, served *store.Store
	options          latchOptions
	instance         string
}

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

func (p *repairProcess) restart(t *testing.T) *repairProcess {
	t.Helper()
	p.stop()
	p.deregister(t)
	return startRepairProcess(t, p.database, p.served, p.options)
}

func (p *repairProcess) deregister(t *testing.T) {
	t.Helper()
	if _, err := p.database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, p.instance); err != nil {
		t.Fatalf("deregister %s: %v", p.instance, err)
	}
}

func restoredStack(t *testing.T, database *store.Store, read ServedReader) *repairProcess {
	t.Helper()
	seedRecording(t, database, time.Hour, time.Hour, time.Minute)
	writeTurnOnRecord(t, database)
	process := startRepairProcess(t, database, database, latchOptions{setting: true, inboxPrefixSet: true, served: read, start: true})
	restoreBeforeTheTurnOn(t, database)
	return process
}

func requireSetting(t *testing.T, latch *Latch, database *store.Store, setting bool) {
	t.Helper()
	if got := healthzObject(t, turnOffHealthz(t, latch, database))["setting"]; got != setting {
		t.Fatalf("/healthz of a process whose setting is %t reports the setting %v", setting, got)
	}
}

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

func (f latchFrame) requireRemovalAsksCatchUp(t *testing.T, what string, remover *unfollowResponder) {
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

func (f latchFrame) requireRemovalAsAtMainAskingNothing(t *testing.T, what string, remover *unfollowResponder) {
	t.Helper()
	f.requireRemovalAsAtMain(t, what)
	if sent := remover.sent(); len(sent) != 0 {
		t.Fatalf("%s: catch-up was sent %+v, want nothing", what, sent)
	}
}

func stepFrame(t *testing.T, process *repairProcess) (latchFrame, *unfollowResponder) {
	t.Helper()
	_, uri := testnats.Start(t)
	responder := newUnfollowResponder(t, uri)
	frame := newLatchFrameWith(t, process.database, process.served, process.latch, busNativeRemoval(t, uri, nil))
	return frame, responder
}

type hangingRead struct{}

func (hangingRead) ReadServed(ctx context.Context) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// After a restore of Dispatch's database to a time before the turn-on, on a stack whose value is on
// and whose database holds neither the turn-on record nor the turn-off record, Dispatch writes the
// record again once its read of catch-up's served key answers served, at its start or on a tick,
// with no wait of the turn-on's facts, which no row's database holds: a removal then asks catch-up.
// On any other answer it writes nothing, and the step stays off. Each row has a database
// of its own and, where it reads the key, a NATS server of its own, whose served key catch-up's
// marker is put on with a KV create.
func TestARestoredStackRelatchesOnCatchupsServedKey(t *testing.T) {
	// Not parallel: read_hangs holds Start to its 3 s bound on the wall clock, which the load of the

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
		process := &repairProcess{database: database, served: database, servingLatch: &servingLatch{latch: latch}}
		frame, remover := stepFrame(t, process)
		frame.requireRemovalAsAtMainAskingNothing(t, "after a read that never answered", remover)
	})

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
