package dedupe

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	testDurable       = "listener-box-a"
	testTakeoverAfter = 35 * time.Second
)

func openTestBucket(t *testing.T) bus.KeyValue {
	t.Helper()
	return openTestBucketOn(t, testnats.URL(t), 1)
}

func openTestBucketOn(t *testing.T, url string, replicas int) bus.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{
		Bucket:   bus.ListenerStateBucket,
		History:  1,
		TTL:      10 * time.Minute,
		Storage:  nats.FileStorage,
		Replicas: replicas,
	})
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	return kv
}

func newTestKV(kv bus.KeyValue, boot string, clock *testClock) *KV {
	return NewKV(fixedBucket(kv), KVConfig{Durable: testDurable, Boot: boot, TakeoverAfter: testTakeoverAfter, Now: clock.Now})
}

func fixedBucket(kv bus.KeyValue) func() bus.KeyValue {
	return func() bus.KeyValue { return kv }
}

func readRecord(t *testing.T, kv bus.KeyValue, key string) kvRecord {
	t.Helper()
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	var record kvRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode %s = %q: %v", key, entry.Value(), err)
	}
	return record
}

func TestKV_AFirstAttemptCreatesAnAttemptedRecordUnderTheMachinesDurable(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	ledger := newTestKV(kv, "boot-a", clock)

	mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)
	key := ledger.Key("publish.abc", "ses_target")
	if !regexp.MustCompile(`^delivery\.listener-box-a\.[0-9a-f]{32}\.ses_target$`).MatchString(key) {
		t.Fatalf("ledger key = %q, want delivery.<durable>.<32 hex>.<session id>", key)
	}
	record := readRecord(t, kv, key)
	if record.State != stateAttempted || record.Boot != "boot-a" {
		t.Fatalf("record = %+v, want attempted by boot-a", record)
	}
}

func TestKV_ASessionIDThatIsNoKeyTokenIsEncoded(t *testing.T) {
	kv := openTestBucket(t)
	ledger := newTestKV(kv, "boot-a", newTestClock())
	for _, sessionID := range []string{"ses:colon", "ses.dotted.id", "ses with space", string(make([]byte, 200))} {
		mustAttempt(t, ledger, "publish.abc", sessionID, Proceed)
		mustAttempt(t, ledger, "publish.abc", sessionID, InFlight)
		if key := ledger.Key("publish.abc", sessionID); !regexp.MustCompile(`^delivery\.listener-box-a\.[0-9a-f]{32}\.=[0-9a-f]{32}$`).MatchString(key) {
			t.Fatalf("ledger key of %q = %q, want its session token hashed", sessionID, key)
		}
	}
	if ledger.Key("publish.abc", "ses:colon") == ledger.Key("publish.abc", "ses.dotted.id") {
		t.Fatal("two session ids share a ledger key")
	}
}

func TestKV_ADeliveredRecordIsSkippedByEveryBootUntilDeliveredAge(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	b := newTestKV(kv, "boot-b", clock)

	if err := a.Record(mustAttempt(t, a, "publish.abc", "ses_target", Proceed)); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if record := readRecord(t, kv, a.Key("publish.abc", "ses_target")); record.State != stateDelivered || record.Boot != "boot-a" {
		t.Fatalf("record after Record = %+v, want delivered by boot-a", record)
	}
	mustAttempt(t, a, "publish.abc", "ses_target", Delivered)
	mustAttempt(t, b, "publish.abc", "ses_target", Delivered)
	mustAttempt(t, b, "publish.abc", "ses_other", Proceed)

	clock.Advance(DeliveredAge + 5*time.Second)
	mustAttempt(t, b, "publish.abc", "ses_target", Proceed)
	if record := readRecord(t, kv, a.Key("publish.abc", "ses_target")); record.State != stateAttempted || record.Boot != "boot-b" {
		t.Fatalf("record after the take-over = %+v, want attempted by boot-b", record)
	}
}

// This process's attempt that nothing has settled is its delivery still running: InFlight until it
// is TakeoverAfter old, the longest a delivery takes and a margin, and taken over after that, as
// another boot's would be.
func TestKV_ThisProcesssUnsettledAttemptIsInFlightUntilTakeoverAfter(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)

	mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
	mustAttempt(t, a, "publish.abc", "ses_target", InFlight)
	clock.Advance(testTakeoverAfter - time.Second)
	mustAttempt(t, a, "publish.abc", "ses_target", InFlight)
	clock.Advance(2 * time.Second)
	mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
}

type faultyKV struct {
	nats.KeyValue
	lostCreateReply, failWrite, failDelete bool
}

func (f faultyKV) Create(key string, value []byte) (uint64, error) {
	revision, err := f.KeyValue.Create(key, value)
	if err == nil && f.lostCreateReply {
		return 0, nats.ErrTimeout
	}
	return revision, err
}

func (f faultyKV) Put(key string, value []byte) (uint64, error) {
	if f.failWrite {
		return 0, nats.ErrTimeout
	}
	return f.KeyValue.Put(key, value)
}

func (f faultyKV) Update(key string, value []byte, last uint64) (uint64, error) {
	if f.failWrite {
		return 0, nats.ErrTimeout
	}
	return f.KeyValue.Update(key, value, last)
}

func (f faultyKV) Delete(key string, opts ...nats.DeleteOpt) error {
	if f.failDelete {
		return nats.ErrTimeout
	}
	return f.KeyValue.Delete(key, opts...)
}

// A create the bucket stored but whose reply was lost leaves an attempted record of this boot that
// no delivery of this process is behind: the retry takes it over and proceeds, rather than
// skipping as in flight a pair nothing is delivering.
func TestKV_ARetryAfterACreateWhoseReplyWasLostProceeds(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	ledger := newTestKV(bus.NewKeyValue(faultyKV{KeyValue: kv.Legacy(), lostCreateReply: true}, kv.WatchHandle(), kv.Streams()), "boot-a", clock)

	if _, err := ledger.Attempt("publish.abc", "ses_target"); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Attempt whose create reply was lost: %v, want nats.ErrTimeout", err)
	}
	if record := readRecord(t, kv, ledger.Key("publish.abc", "ses_target")); record.State != stateAttempted || record.Boot != "boot-a" {
		t.Fatalf("record the lost create stored = %+v, want attempted by boot-a", record)
	}
	mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)
	mustAttempt(t, ledger, "publish.abc", "ses_target", InFlight)
}

// A clear the bucket refuses leaves the attempted record of this boot in place, but the attempt is
// given up all the same: the next attempt for the pair takes the record over and proceeds.
func TestKV_AnAttemptWhoseClearFailedIsTakenOverByTheNextAttempt(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	ledger := newTestKV(bus.NewKeyValue(faultyKV{KeyValue: kv.Legacy(), failDelete: true}, kv.WatchHandle(), kv.Streams()), "boot-a", clock)

	first := mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)
	if err := ledger.Clear(first); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Clear on a bucket that refuses deletes: %v, want nats.ErrTimeout", err)
	}
	retry := mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)
	if retry.revision <= first.revision {
		t.Fatalf("the retry's revision %d does not replace the uncleared attempt's %d", retry.revision, first.revision)
	}
	mustAttempt(t, ledger, "publish.abc", "ses_target", InFlight)
}

// A clear that loses to a write of its record still being replicated, on a bucket of three copies,
// is the refused delete Clear's doc describes, as one that loses to a write already stored is: the
// bucket answers it 10164, which nats.ErrKeyExists does not match. Clear reports no error, the
// record stays, and this process's next Attempt for the pair takes the record over.
func TestKV_AClearThatLosesToAReplicatingWriteLeavesTheRecordForTheNextAttempt(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	kv := openTestBucketOn(t, cluster.Servers[0].URL(), 3)
	cluster.MoveStreamLeader(t, "KV_"+bus.ListenerStateBucket, 0)
	ledger := newTestKV(kv, "boot-a", newTestClock())

	attempt := mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)
	race := cluster.RaceKeyValue(t, kv.Legacy(), 1)
	ledger.bucket = fixedBucket(bus.NewKeyValue(race, kv.WatchHandle(), kv.Streams()))

	if err := ledger.Clear(attempt); err != nil {
		t.Fatalf("Clear that lost to a replicating write: %v, want no error", err)
	}
	if race.Lost() != 1 {
		t.Fatalf("%d deletes lost the race, want 1", race.Lost())
	}
	cluster.AwaitReplicated(t, "KV_"+bus.ListenerStateBucket)
	if record := readRecord(t, kv, ledger.Key("publish.abc", "ses_target")); record.State != stateAttempted || record.Boot != "boot-a" {
		t.Fatalf("record after the lost clear = %+v, want boot-a's attempted record kept", record)
	}
	mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)
}

func leaderReadBucket(t *testing.T, cluster *testnats.Cluster, kv bus.KeyValue) bus.KeyValue {
	t.Helper()
	js, err := kv.Streams().Conn().JetStream(nats.MaxWait(2 * time.Second))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := "KV_" + kv.Bucket()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	undirected := info.Config
	undirected.AllowDirect = false
	testnats.UpdateStream(t, js, undirected)
	cluster.MoveStreamLeader(t, stream, 0)
	legacy, err := js.KeyValue(kv.Bucket())
	if err != nil {
		t.Fatalf("open the bucket with no direct gets: %v", err)
	}
	return bus.NewKeyValue(legacy, kv.WatchHandle(), kv.Streams())
}

// An Attempt whose Create over a cleared record loses to a write of the key still being replicated,
// on a bucket of three copies, is a lost race like any other. A clear leaves a delete marker, and
// nats.go's Create sends its write again at the marker's revision and returns that write's 10164
// as it is, which neither nats.ErrKeyExists nor nats.ErrKeyRevisionMismatch wraps. The Attempt
// reads the key again, finds it still cleared, writes this boot's record and proceeds.
func TestKV_AnAttemptOverAClearedRecordThatLosesToAReplicatingWriteProceeds(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	kv := leaderReadBucket(t, cluster, openTestBucketOn(t, cluster.Servers[0].URL(), 3))
	ledger := newTestKV(kv, "boot-a", newTestClock())

	if err := ledger.Clear(mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	cluster.AwaitReplicated(t, "KV_"+bus.ListenerStateBucket)
	race := cluster.RaceKeyValue(t, kv.Legacy(), 1)
	ledger.bucket = fixedBucket(bus.NewKeyValue(race, kv.WatchHandle(), kv.Streams()))

	retry, err := ledger.Attempt("publish.abc", "ses_target")
	if err != nil || retry.Verdict != Proceed {
		t.Fatalf("Attempt over the cleared record that lost to a replicating write = %v, %v; want Proceed and no error", retry.Verdict, err)
	}
	if race.Lost() != 1 {
		t.Fatalf("%d creates lost the race, want 1", race.Lost())
	}
	if record := readRecord(t, kv, ledger.Key("publish.abc", "ses_target")); record.State != stateAttempted || record.Boot != "boot-a" {
		t.Fatalf("record after the retry = %+v, want boot-a's attempted record", record)
	}
}

// A delivery whose outcome never came back is kept: the pair is InFlight until the attempt is
// AttemptedAge old, well past the takeover age, and taken over after that.
func TestKV_AKeptAttemptIsInFlightUntilAttemptedAge(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)

	a.Keep(mustAttempt(t, a, "publish.abc", "ses_target", Proceed))
	clock.Advance(testTakeoverAfter + time.Second)
	mustAttempt(t, a, "publish.abc", "ses_target", InFlight)
	clock.Advance(AttemptedAge - testTakeoverAfter - 2*time.Second)
	mustAttempt(t, a, "publish.abc", "ses_target", InFlight)
	clock.Advance(2 * time.Second)
	mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
}

// A delivery whose delivered record the bucket refuses was delivered all the same: the attempt is
// kept, and a repeat within AttemptedAge is not delivered again.
func TestKV_ADeliveryWhoseRecordFailedIsKept(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	ledger := newTestKV(bus.NewKeyValue(faultyKV{KeyValue: kv.Legacy(), failWrite: true}, kv.WatchHandle(), kv.Streams()), "boot-a", clock)

	if err := ledger.Record(mustAttempt(t, ledger, "publish.abc", "ses_target", Proceed)); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Record on a bucket that refuses writes: %v, want nats.ErrTimeout", err)
	}
	clock.Advance(testTakeoverAfter + time.Second)
	mustAttempt(t, ledger, "publish.abc", "ses_target", InFlight)
}

// What this process holds of its own attempts is swept out once they are past every age they hold
// for, so it stays as small as the attempts of the last AttemptedAge.
func TestKV_AWriteSweepsTheAttemptsThisProcessHoldsPastTheirAge(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)

	mustAttempt(t, a, "publish.unsettled", "ses_target", Proceed)
	a.Keep(mustAttempt(t, a, "publish.kept", "ses_target", Proceed))
	clock.Advance(AttemptedAge + sweepEvery)
	mustAttempt(t, a, "publish.fresh", "ses_target", Proceed)
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.held[Key{DedupeKey: "publish.fresh", SessionID: "ses_target"}]; !ok || len(a.held) != 1 {
		t.Fatalf("attempts held after the sweep = %v, want only the fresh one", a.held)
	}
}

// Attempts of one process for one pair run one after the other: exactly one proceeds, and every
// other finds that attempt held.
func TestKV_ConcurrentAttemptsOfOneProcessProceedOnce(t *testing.T) {
	kv := openTestBucket(t)
	a := newTestKV(kv, "boot-a", newTestClock())
	verdicts := make(chan Verdict, 20)
	var wg sync.WaitGroup
	for range cap(verdicts) {
		wg.Go(func() {
			attempt, err := a.Attempt("publish.abc", "ses_target")
			if err != nil {
				t.Errorf("Attempt: %v", err)
			}
			verdicts <- attempt.Verdict
		})
	}
	wg.Wait()
	close(verdicts)
	counts := map[Verdict]int{}
	for verdict := range verdicts {
		counts[verdict]++
	}
	if counts[Proceed] != 1 || counts[InFlight] != cap(verdicts)-1 {
		t.Fatalf("verdicts = %v, want one proceed and the rest in flight", counts)
	}
}

func TestKV_AnotherBootsYoungAttemptIsDeferredUntilItCanBeTakenOver(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	b := newTestKV(kv, "boot-b", clock)

	mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
	clock.Advance(10 * time.Second)
	deferred := mustAttempt(t, b, "publish.abc", "ses_target", Deferred)
	if want := testTakeoverAfter - 10*time.Second; deferred.RetryIn < want-time.Second || deferred.RetryIn > want+5*time.Second {
		t.Fatalf("RetryIn = %s, want about %s: the time until boot-a's attempt is %s old", deferred.RetryIn, want, testTakeoverAfter)
	}
	if err := b.Clear(deferred); err != nil {
		t.Fatalf("Clear of a deferred answer: %v", err)
	}
	if record := readRecord(t, kv, a.Key("publish.abc", "ses_target")); record.Boot != "boot-a" {
		t.Fatalf("a deferred answer changed the record: %+v", record)
	}
}

func TestKV_AGoneBootsYoungAttemptIsTakenOverAtOnce(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	gone := map[string]bool{}
	b := NewKV(fixedBucket(kv), KVConfig{Durable: testDurable, Boot: "boot-b", TakeoverAfter: testTakeoverAfter, Now: clock.Now,
		GoneBoot: func(boot string) (bool, time.Duration) { return gone[boot], 0 }})

	mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
	key := a.Key("publish.abc", "ses_target")
	before, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	clock.Advance(time.Second)
	mustAttempt(t, b, "publish.abc", "ses_target", Deferred)

	gone["boot-a"] = true
	taken := mustAttempt(t, b, "publish.abc", "ses_target", Proceed)
	after, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	if after.Revision() <= before.Revision() || taken.revision != after.Revision() {
		t.Fatalf("revision after the take-over = %d (attempt's %d), want past boot-a's %d and the attempt's own",
			after.Revision(), taken.revision, before.Revision())
	}
	if record := readRecord(t, kv, key); record.State != stateAttempted || record.Boot != "boot-b" {
		t.Fatalf("record after the take-over = %+v, want attempted by boot-b", record)
	}
	mustAttempt(t, b, "publish.abc", "ses_target", InFlight)
}

// A gone boot that is still settling the push it had in hand holds its attempt: the ledger defers
// the pair, with the settling time left as RetryIn, until GoneBoot reports that boot settles
// nothing more. That is what keeps the pod taking a released lease over from pushing a message
// the pod before it may already have delivered.
func TestKV_AGoneBootStillSettlingHoldsItsAttempt(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	settling := 2 * time.Second
	b := NewKV(fixedBucket(kv), KVConfig{Durable: testDurable, Boot: "boot-b", TakeoverAfter: testTakeoverAfter, Now: clock.Now,
		GoneBoot: func(boot string) (bool, time.Duration) { return boot == "boot-a", settling }})

	attempt := mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
	deferred := mustAttempt(t, b, "publish.abc", "ses_target", Deferred)
	if deferred.RetryIn != settling {
		t.Fatalf("RetryIn = %s, want the %s boot-a has left to settle", deferred.RetryIn, settling)
	}
	if record := readRecord(t, kv, a.Key("publish.abc", "ses_target")); record.Boot != "boot-a" {
		t.Fatalf("the deferred answer changed the record: %+v", record)
	}

	if err := a.Record(attempt); err != nil {
		t.Fatalf("Record: %v", err)
	}
	mustAttempt(t, b, "publish.abc", "ses_target", Delivered)

	mustAttempt(t, a, "publish.def", "ses_target", Proceed)
	mustAttempt(t, b, "publish.def", "ses_target", Deferred)
	settling = 0
	mustAttempt(t, b, "publish.def", "ses_target", Proceed)
}

func TestKV_AnotherBootsOldAttemptIsTakenOverAndItsClearLeavesTheNewOne(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	b := newTestKV(kv, "boot-b", clock)

	stale := mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
	clock.Advance(testTakeoverAfter + 5*time.Second)
	taken := mustAttempt(t, b, "publish.abc", "ses_target", Proceed)
	key := a.Key("publish.abc", "ses_target")
	if record := readRecord(t, kv, key); record.State != stateAttempted || record.Boot != "boot-b" {
		t.Fatalf("record after the take-over = %+v, want attempted by boot-b", record)
	}

	if err := a.Clear(stale); err != nil {
		t.Fatalf("Clear of the replaced attempt: %v", err)
	}
	if record := readRecord(t, kv, key); record.Boot != "boot-b" {
		t.Fatalf("the replaced attempt's clear removed boot-b's record: %+v", record)
	}
	mustAttempt(t, b, "publish.abc", "ses_target", InFlight)

	if err := b.Record(taken); err != nil {
		t.Fatalf("Record: %v", err)
	}
	mustAttempt(t, a, "publish.abc", "ses_target", Delivered)
}

func TestKV_ClearLetsTheNextAttemptProceed(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	b := newTestKV(kv, "boot-b", clock)

	attempt := mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
	if err := a.Clear(attempt); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, err := kv.Get(a.Key("publish.abc", "ses_target")); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read after Clear: %v, want the key gone", err)
	}
	retry := mustAttempt(t, b, "publish.abc", "ses_target", Proceed)

	if err := b.Record(retry); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := b.Clear(retry); err != nil {
		t.Fatalf("Clear after Record: %v", err)
	}
	mustAttempt(t, a, "publish.abc", "ses_target", Delivered)
}

// A record carrying a field this build does not know still decodes: encoding/json ignores a
// field the struct has not got, so the record reads as the attempted record of another boot it
// is, and is taken over at TakeoverAfter like any other.
func TestKV_ARecordCarryingAnUnknownFieldStillDecodes(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	b := newTestKV(kv, "boot-b", clock)
	key := b.Key("publish.abc", "ses_target")
	if _, err := kv.Create(key, []byte(`{"state":"attempted","boot":"boot-a","at":1,"unknown_field":true}`)); err != nil {
		t.Fatalf("write a record carrying a field this build does not know: %v", err)
	}
	if record := readRecord(t, kv, key); record.State != stateAttempted || record.Boot != "boot-a" {
		t.Fatalf("record = %+v, want boot-a's attempted record", record)
	}
	mustAttempt(t, b, "publish.abc", "ses_target", Deferred)
	clock.Advance(testTakeoverAfter + 5*time.Second)
	mustAttempt(t, b, "publish.abc", "ses_target", Proceed)
}

// Every age is the KV timestamp's, the server's clock every pod shares, never the time a writer
// put in the value: a record an older build dated an hour back or an hour ahead holds, and stops a
// delivery or answers, for as long as its age since the bucket wrote it says.
func TestKV_AgesAreReadFromTheEntrysKVTimestamp(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	b := newTestKV(kv, "boot-b", clock)
	olderBuild := func(dedupeKey, state string, at time.Time) {
		t.Helper()
		value, _ := json.Marshal(map[string]any{"state": state, "boot": "boot-a", "at": at.UnixMilli()})
		if _, err := kv.Put(b.Key(dedupeKey, "ses_target"), value); err != nil {
			t.Fatalf("write boot-a's record of %s: %v", dedupeKey, err)
		}
	}
	olderBuild("publish.abc", stateAttempted, clock.Now().Add(-time.Hour))
	mustAttempt(t, b, "publish.abc", "ses_target", Deferred)

	rows := []struct {
		at                string
		offset            time.Duration
		delivered, answer string
	}{
		{"an hour back", -time.Hour, "publish.delivered-an-hour-back", "relay.stream.21"},
		{"an hour ahead", time.Hour, "publish.delivered-an-hour-ahead", "relay.stream.22"},
	}
	for _, row := range rows {
		olderBuild(row.delivered, stateDelivered, clock.Now().Add(row.offset))
		olderBuild(row.answer, stateDelivered, clock.Now().Add(row.offset))
	}
	judged := func(when string, verdict Verdict, answered bool) {
		t.Helper()
		for _, row := range rows {
			if attempt, err := b.Attempt(row.delivered, "ses_target"); err != nil || attempt.Verdict != verdict {
				t.Errorf("Attempt of a delivered record dated %s, %s = %s, %v; want %s", row.at, when, attempt.Verdict, err, verdict)
			}
			if got, err := b.WasAnswered(row.answer, "ses_target"); err != nil || got != answered {
				t.Errorf("WasAnswered of an answer dated %s, %s = %v, %v; want %v", row.at, when, got, err, answered)
			}
		}
	}
	judged("just written", Delivered, true)
	clock.Advance(DeliveredAge + 5*time.Second)
	judged("DeliveredAge and 5 s after its write", Proceed, false)
}

func TestKV_AWritersClockMinutesAheadOrBehindMovesNoTakeOverAndNoAnswersEnd(t *testing.T) {
	kv := openTestBucket(t)
	for _, row := range []struct {
		name string
		skew time.Duration
	}{
		{"ahead", 6 * time.Minute},
		{"behind", -6 * time.Minute},
	} {
		t.Run("a writer 6 minutes "+row.name, func(t *testing.T) {
			reader := newTestClock()
			writer := &testClock{now: reader.Now().Add(row.skew)}
			a, b := newTestKV(kv, "boot-a", writer), newTestKV(kv, "boot-b", reader)
			attempted, delivered, answered := "publish.attempted-"+row.name, "publish.delivered-"+row.name, "relay.answered-"+row.name
			mustAttempt(t, a, attempted, "ses_target", Proceed)
			if err := a.Record(mustAttempt(t, a, delivered, "ses_target", Proceed)); err != nil {
				t.Fatalf("Record: %v", err)
			}
			if err := a.Answered(answered, "ses_target"); err != nil {
				t.Fatalf("Answered: %v", err)
			}
			judged := func(key string, want Verdict, when string) {
				t.Helper()
				if attempt, err := b.Attempt(key, "ses_target"); err != nil || attempt.Verdict != want {
					t.Fatalf("boot-b's Attempt of %s %s = %s, %v; want %s", key, when, attempt.Verdict, err, want)
				}
			}
			wasAnswered := func(want bool, when string) {
				t.Helper()
				if got, err := b.WasAnswered(answered, "ses_target"); err != nil || got != want {
					t.Errorf("boot-b's WasAnswered of %s %s = %v, %v; want %v", answered, when, got, err, want)
				}
			}
			reader.Advance(testTakeoverAfter - 5*time.Second)
			judged(attempted, Deferred, "5 s before TakeoverAfter")
			reader.Advance(10 * time.Second)
			judged(attempted, Proceed, "5 s past TakeoverAfter")
			reader.Advance(DeliveredAge - testTakeoverAfter - 35*time.Second)
			wasAnswered(true, "30 s before DeliveredAge")
			judged(delivered, Delivered, "30 s before DeliveredAge")
			reader.Advance(time.Minute)
			wasAnswered(false, "30 s past DeliveredAge")
			judged(delivered, Proceed, "30 s past DeliveredAge")
		})
	}
}

func TestKV_ARecordThisBuildCannotReadIsTreatedAsAnotherBootsAttempt(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	if _, err := kv.Put(a.Key("publish.abc", "ses_target"), []byte("not json")); err != nil {
		t.Fatalf("write an unreadable record: %v", err)
	}
	mustAttempt(t, a, "publish.abc", "ses_target", Deferred)
	clock.Advance(testTakeoverAfter + 5*time.Second)
	mustAttempt(t, a, "publish.abc", "ses_target", Proceed)
}

type failingKV struct {
	nats.KeyValue
	err error
}

func (f failingKV) Create(string, []byte) (uint64, error)         { return 0, f.err }
func (f failingKV) Get(string) (nats.KeyValueEntry, error)        { return nil, f.err }
func (f failingKV) Put(string, []byte) (uint64, error)            { return 0, f.err }
func (f failingKV) Update(string, []byte, uint64) (uint64, error) { return 0, f.err }
func (f failingKV) Delete(string, ...nats.DeleteOpt) error        { return f.err }

func TestKV_ABucketThatDoesNotAnswerIsAnError(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	healthy := newTestKV(kv, "boot-a", clock)
	attempt := mustAttempt(t, healthy, "publish.abc", "ses_target", Proceed)

	ledger := newTestKV(bus.NewKeyValue(failingKV{KeyValue: kv.Legacy(), err: nats.ErrTimeout}, kv.WatchHandle(), kv.Streams()), "boot-a", clock)
	if _, err := ledger.Attempt("publish.abc", "ses_other"); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Attempt on a bucket that times out: %v, want nats.ErrTimeout", err)
	}
	if err := ledger.Record(attempt); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Record on a bucket that times out: %v, want nats.ErrTimeout", err)
	}
	if err := ledger.Clear(attempt); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Clear on a bucket that times out: %v, want nats.ErrTimeout", err)
	}
}

type writeBetweenKV struct {
	nats.KeyValue
	gets    int
	between func()
}

func (w *writeBetweenKV) Get(key string) (nats.KeyValueEntry, error) {
	w.gets++
	entry, err := w.KeyValue.Get(key)
	if between := w.between; between != nil {
		w.between = nil
		between()
	}
	return entry, err
}

func TestKV_AForwardRecordedOverAnotherPodsForwardKeepsBoth(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	b := newTestKV(kv, "boot-b", clock)
	if err := b.RecordForward("publish.abc", "ses_target", Forward{Digest: "before", Holder: "ses_target", Sequence: 1}); err != nil {
		t.Fatalf("RecordForward with no record: %v", err)
	}
	if _, err := kv.Get(b.Key("publish.abc", "ses_target")); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a forward with no delivered record wrote one: %v", err)
	}
	if err := b.Record(mustAttempt(t, b, "publish.abc", "ses_target", Proceed)); err != nil {
		t.Fatalf("Record: %v", err)
	}
	ours := Forward{Digest: "\x00\xff digest of pod A", Holder: "ses_target", Sequence: 7}
	theirs := Forward{Digest: "digest of pod B", Holder: "ses_target", Sequence: 9}
	racing := &writeBetweenKV{KeyValue: kv.Legacy(), between: func() {
		if err := b.RecordForward("publish.abc", "ses_target", theirs); err != nil {
			t.Errorf("pod B's RecordForward: %v", err)
		}
	}}
	a := newTestKV(bus.NewKeyValue(racing, kv.WatchHandle(), kv.Streams()), "boot-a", clock)
	if err := a.RecordForward("publish.abc", "ses_target", ours); err != nil {
		t.Fatalf("RecordForward over pod B's write: %v", err)
	}
	if racing.gets != 2 {
		t.Fatalf("pod A read the record %d times, want twice: once before pod B's write and once after its update was refused", racing.gets)
	}
	if got := mustAttempt(t, b, "publish.abc", "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{theirs, ours}) {
		t.Fatalf("forwards = %+v, want pod B's and then pod A's", got)
	}
	ours.Sequence = 11
	if err := b.RecordForward("publish.abc", "ses_target", ours); err != nil {
		t.Fatalf("RecordForward again: %v", err)
	}
	if got := mustAttempt(t, a, "publish.abc", "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{theirs, ours}) {
		t.Fatalf("forwards = %+v, want pod B's and pod A's at its new sequence", got)
	}
}

type writeTimedKV struct {
	nats.KeyValue
	now     func() time.Time
	mu      sync.Mutex
	written map[uint64]time.Time
}

type writeTimedEntry struct {
	nats.KeyValueEntry
	created time.Time
}

func (e writeTimedEntry) Created() time.Time { return e.created }

func (w *writeTimedKV) stamped(revision uint64, err error) (uint64, error) {
	if err == nil {
		w.mu.Lock()
		w.written[revision] = w.now()
		w.mu.Unlock()
	}
	return revision, err
}

func (w *writeTimedKV) Create(key string, value []byte) (uint64, error) {
	return w.stamped(w.KeyValue.Create(key, value))
}

func (w *writeTimedKV) Put(key string, value []byte) (uint64, error) {
	return w.stamped(w.KeyValue.Put(key, value))
}

func (w *writeTimedKV) Update(key string, value []byte, last uint64) (uint64, error) {
	return w.stamped(w.KeyValue.Update(key, value, last))
}

func (w *writeTimedKV) Get(key string) (nats.KeyValueEntry, error) {
	entry, err := w.KeyValue.Get(key)
	if err != nil {
		return entry, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return writeTimedEntry{KeyValueEntry: entry, created: w.written[entry.Revision()]}, nil
}

func TestALedgersForwardRecordRestartsTheDeliveredWindow(t *testing.T) {
	kv := openTestBucket(t)
	for name, ledgerOn := range map[string]func(clock *testClock) Ledger{
		"memory": func(clock *testClock) Ledger { return newTestMemory(clock) },
		"kv": func(clock *testClock) Ledger {
			timed := &writeTimedKV{KeyValue: kv.Legacy(), now: clock.Now, written: map[uint64]time.Time{}}
			return newTestKV(bus.NewKeyValue(timed, kv.WatchHandle(), kv.Streams()), "boot-a", clock)
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			ledger := ledgerOn(clock)
			key := "publish.forwarded-" + name
			if err := ledger.Record(mustAttempt(t, ledger, key, "ses_target", Proceed)); err != nil {
				t.Fatalf("Record: %v", err)
			}
			clock.Advance(DeliveredAge - time.Second)
			forward := Forward{Digest: "digest", Holder: "ses_target", Sequence: 7}
			if err := ledger.RecordForward(key, "ses_target", forward); err != nil {
				t.Fatalf("RecordForward a second before the window ends: %v", err)
			}
			clock.Advance(2 * time.Second)
			if got := mustAttempt(t, ledger, key, "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{forward}) {
				t.Fatalf("forwards 2 s past the first window = %+v, want the one recorded", got)
			}
			clock.Advance(DeliveredAge - time.Second)
			mustAttempt(t, ledger, key, "ses_target", Proceed)
		})
	}
}

func TestKV_AnAnswerIsReadByEveryBootUntilDeliveredAgeAndAnAttemptIsNoAnswer(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	b := newTestKV(kv, "boot-b", clock)
	answered := func(ledger *KV, key, sessionID string, want bool) {
		t.Helper()
		got, err := ledger.WasAnswered(key, sessionID)
		if err != nil || got != want {
			t.Fatalf("WasAnswered(%s, %s) = %v, %v; want %v", key, sessionID, got, err, want)
		}
	}
	answered(b, "relay.stream.7", "ses_target", false)
	if err := a.Answered("relay.stream.7", "ses_target"); err != nil {
		t.Fatalf("Answered: %v", err)
	}
	if record := readRecord(t, kv, a.Key("relay.stream.7", "ses_target")); record.State != stateDelivered || record.Boot != "boot-a" {
		t.Fatalf("record after Answered = %+v, want delivered by boot-a", record)
	}
	answered(b, "relay.stream.7", "ses_target", true)
	answered(b, "relay.stream.7", "ses_other", false)
	answered(b, "relay.stream.8", "ses_target", false)
	mustAttempt(t, a, "relay.stream.9", "ses_target", Proceed)
	answered(b, "relay.stream.9", "ses_target", false)
	if _, err := kv.Put(a.Key("relay.stream.10", "ses_target"), []byte("not json")); err != nil {
		t.Fatalf("write an unreadable record: %v", err)
	}
	if got, err := b.WasAnswered("relay.stream.10", "ses_target"); got || err == nil {
		t.Fatalf("WasAnswered of a record that is not JSON = %v, %v; want false and an error", got, err)
	}
	clock.Advance(DeliveredAge + 5*time.Second)
	answered(b, "relay.stream.7", "ses_target", false)

	failing := newTestKV(bus.NewKeyValue(failingKV{KeyValue: kv.Legacy(), err: nats.ErrTimeout}, kv.WatchHandle(), kv.Streams()), "boot-a", clock)
	if err := failing.Answered("relay.stream.11", "ses_target"); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("Answered on a bucket that times out: %v, want nats.ErrTimeout", err)
	}
	if _, err := failing.WasAnswered("relay.stream.11", "ses_target"); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("WasAnswered on a bucket that times out: %v, want nats.ErrTimeout", err)
	}
}

func TestKV_AnAnswerKeepsTheForwardsOfItsRecordAndAForwardKeepsTheAnswer(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a := newTestKV(kv, "boot-a", clock)
	b := newTestKV(kv, "boot-b", clock)
	forward := Forward{Digest: "digest of the forward", Holder: "ses_target", Sequence: 5}
	if err := b.Record(mustAttempt(t, b, "relay.stream.12", "ses_target", Proceed)); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := b.RecordForward("relay.stream.12", "ses_target", forward); err != nil {
		t.Fatalf("RecordForward: %v", err)
	}
	if err := a.Answered("relay.stream.12", "ses_target"); err != nil {
		t.Fatalf("Answered over a record that holds a forward: %v", err)
	}
	if record := readRecord(t, kv, a.Key("relay.stream.12", "ses_target")); record.State != stateDelivered || record.Boot != "boot-a" || !slices.Equal(record.forwards(), []Forward{forward}) {
		t.Fatalf("record after Answered = %+v, want delivered by boot-a with the forward it held", record)
	}
	if err := a.Answered("relay.stream.13", "ses_target"); err != nil {
		t.Fatalf("Answered: %v", err)
	}
	if err := b.RecordForward("relay.stream.13", "ses_target", forward); err != nil {
		t.Fatalf("RecordForward over an answer: %v", err)
	}
	if answered, err := b.WasAnswered("relay.stream.13", "ses_target"); err != nil || !answered {
		t.Fatalf("WasAnswered after RecordForward = %v, %v; want the answer kept", answered, err)
	}
	if got := mustAttempt(t, b, "relay.stream.13", "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{forward}) {
		t.Fatalf("forwards over an answer = %+v, want the one recorded", got)
	}
}

func TestKV_AForwardOrAnAnswerOnTheSameRecordRestartsTheAnswersWindow(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	timed := &writeTimedKV{KeyValue: kv.Legacy(), now: clock.Now, written: map[uint64]time.Time{}}
	ledger := newTestKV(bus.NewKeyValue(timed, kv.WatchHandle(), kv.Streams()), "boot-a", clock)
	answered := func(key string, want bool, when string) {
		t.Helper()
		if got, err := ledger.WasAnswered(key, "ses_target"); err != nil || got != want {
			t.Fatalf("WasAnswered(%s) %s = %v, %v; want %v", key, when, got, err, want)
		}
	}
	if err := ledger.Answered("relay.stream.14", "ses_target"); err != nil {
		t.Fatalf("Answered: %v", err)
	}
	if err := ledger.Record(mustAttempt(t, ledger, "relay.stream.15", "ses_target", Proceed)); err != nil {
		t.Fatalf("Record: %v", err)
	}
	clock.Advance(DeliveredAge - time.Second)
	if err := ledger.RecordForward("relay.stream.14", "ses_target", Forward{Digest: "digest", Holder: "ses_target", Sequence: 7}); err != nil {
		t.Fatalf("RecordForward a second before the answer's window ends: %v", err)
	}
	if err := ledger.Answered("relay.stream.15", "ses_target"); err != nil {
		t.Fatalf("Answered a second before the delivery's window ends: %v", err)
	}
	clock.Advance(2 * time.Second)
	answered("relay.stream.14", true, "a second after the answer's first window ended, with a forward recorded in it")
	answered("relay.stream.15", true, "a second after the delivery's window ended, with an answer recorded in it")
	clock.Advance(DeliveredAge - time.Second)
	answered("relay.stream.14", false, "a second after the window the forward restarted ended")
	answered("relay.stream.15", false, "a second after the window the answer restarted ended")
}

type stopsAfterDeliveredKV struct {
	nats.KeyValue
	stopped map[string]bool
}

func (s *stopsAfterDeliveredKV) write(key string, value []byte, write func() (uint64, error)) (uint64, error) {
	if s.stopped[key] {
		return 0, nats.ErrTimeout
	}
	revision, err := write()
	var record kvRecord
	s.stopped[key] = err == nil && json.Unmarshal(value, &record) == nil && record.State == stateDelivered
	return revision, err
}

func (s *stopsAfterDeliveredKV) Create(key string, value []byte) (uint64, error) {
	return s.write(key, value, func() (uint64, error) { return s.KeyValue.Create(key, value) })
}

func (s *stopsAfterDeliveredKV) Put(key string, value []byte) (uint64, error) {
	return s.write(key, value, func() (uint64, error) { return s.KeyValue.Put(key, value) })
}

func (s *stopsAfterDeliveredKV) Update(key string, value []byte, last uint64) (uint64, error) {
	return s.write(key, value, func() (uint64, error) { return s.KeyValue.Update(key, value, last) })
}

func TestALedgersRecordWritesTheDeliveryWithItsForwardsInOneWrite(t *testing.T) {
	kv := openTestBucket(t)
	stopping := func(clock *testClock) *KV {
		return newTestKV(bus.NewKeyValue(&stopsAfterDeliveredKV{KeyValue: kv.Legacy(), stopped: map[string]bool{}}, kv.WatchHandle(), kv.Streams()), "boot-a", clock)
	}
	ours := Forward{Digest: "\x00\xff digest of this forward", Holder: "ses_target", Sequence: 7}
	theirs := Forward{Digest: "digest of a later writer's forward", Holder: "ses_target", Sequence: 9}
	for name, pods := range map[string]func(clock *testClock) (writer, other Ledger){
		"memory": func(clock *testClock) (Ledger, Ledger) { memory := newTestMemory(clock); return memory, memory },
		"kv":     func(clock *testClock) (Ledger, Ledger) { return stopping(clock), newTestKV(kv, "boot-b", clock) },
		"joining": func(clock *testClock) (Ledger, Ledger) {
			joining := NewJoining(testTakeoverAfter)
			joining.Join(stopping(clock))
			return joining, newTestKV(kv, "boot-b", clock)
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			writer, other := pods(clock)
			key := "publish.one-write-" + name
			if err := writer.Record(mustAttempt(t, writer, key, "ses_target", Proceed), ours); err != nil {
				t.Fatalf("Record with its forward: %v", err)
			}
			if got := mustAttempt(t, other, key, "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{ours}) {
				t.Fatalf("forwards after a writer that stopped once it recorded the delivery = %+v, want the forward recorded with it", got)
			}
			key = "publish.later-writer-" + name
			first := mustAttempt(t, writer, key, "ses_target", Proceed)
			clock.Advance(testTakeoverAfter + 5*time.Second)
			if err := other.Record(mustAttempt(t, other, key, "ses_target", Proceed), theirs); err != nil {
				t.Fatalf("Record of the take-over: %v", err)
			}
			if err := writer.Record(first, ours); err != nil {
				t.Fatalf("Record after the take-over's: %v", err)
			}
			if got := mustAttempt(t, other, key, "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{theirs, ours}) {
				t.Fatalf("forwards = %+v, want the take-over's and then this writer's", got)
			}
		})
	}
}

// A slow pod's Record with no forward, after another pod took its attempt over and recorded the
// delivery with its forward, keeps that forward: a delivered record without it lets the next pod's
// kept drain forward an unchanged repeat a second time.
func TestRVLateRecordWithNoForwardKeepsTheTakeOversForward(t *testing.T) {
	kv := openTestBucket(t)
	theirs := Forward{Digest: "digest of the take-over's forward", Holder: "ses_target", Sequence: 9}
	for name, pods := range map[string]func(clock *testClock) (slow, takeOver Ledger){
		"memory": func(clock *testClock) (Ledger, Ledger) { memory := newTestMemory(clock); return memory, memory },
		"kv": func(clock *testClock) (Ledger, Ledger) {
			return newTestKV(kv, "boot-a", clock), newTestKV(kv, "boot-b", clock)
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			slow, takeOver := pods(clock)
			key := "publish.late-record-" + name
			first := mustAttempt(t, slow, key, "ses_target", Proceed)
			clock.Advance(testTakeoverAfter + 5*time.Second)
			if err := takeOver.Record(mustAttempt(t, takeOver, key, "ses_target", Proceed), theirs); err != nil {
				t.Fatalf("Record of the take-over with its forward: %v", err)
			}
			if err := slow.Record(first); err != nil {
				t.Fatalf("the slow pod's late Record: %v", err)
			}
			if got := mustAttempt(t, takeOver, key, "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{theirs}) {
				t.Fatalf("after the slow pod's late record with no forward: forwards = %+v, want the take-over's kept", got)
			}
		})
	}
}

// A Record whose key another boot took over and cleared since finds the key gone and writes the
// delivered record with its forward again.
func TestKV_ARecordWhoseKeyWasClearedSinceWritesTheDeliveryAgain(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	slow, takeOver := newTestKV(kv, "boot-a", clock), newTestKV(kv, "boot-b", clock)
	first := mustAttempt(t, slow, "publish.abc", "ses_target", Proceed)
	clock.Advance(testTakeoverAfter + 5*time.Second)
	if err := takeOver.Clear(mustAttempt(t, takeOver, "publish.abc", "ses_target", Proceed)); err != nil {
		t.Fatalf("Clear of the take-over: %v", err)
	}
	ours := Forward{Digest: "digest of this forward", Holder: "ses_target", Sequence: 7}
	if err := slow.Record(first, ours); err != nil {
		t.Fatalf("Record after the key was cleared: %v", err)
	}
	if got := mustAttempt(t, takeOver, "publish.abc", "ses_target", Delivered).Forwards; !slices.Equal(got, []Forward{ours}) {
		t.Fatalf("forwards = %+v, want the forward recorded with the delivery", got)
	}
}

// One Record that carries more forwards than a record keeps keeps the last forwardsKept of them.
func TestALedgersRecordKeepsTheLastForwardsOfOneWrite(t *testing.T) {
	kv := openTestBucket(t)
	forwards := make([]Forward, forwardsKept+4)
	for i := range forwards {
		forwards[i] = Forward{Digest: "digest " + string(rune('a'+i)), Holder: "ses_target", Sequence: uint64(i)}
	}
	for name, ledgerOn := range map[string]func(clock *testClock) Ledger{
		"memory": func(clock *testClock) Ledger { return newTestMemory(clock) },
		"kv":     func(clock *testClock) Ledger { return newTestKV(kv, "boot-a", clock) },
	} {
		t.Run(name, func(t *testing.T) {
			ledger := ledgerOn(newTestClock())
			key := "publish.many-forwards-" + name
			if err := ledger.Record(mustAttempt(t, ledger, key, "ses_target", Proceed), forwards...); err != nil {
				t.Fatalf("Record with %d forwards: %v", len(forwards), err)
			}
			if got, want := mustAttempt(t, ledger, key, "ses_target", Delivered).Forwards, forwards[len(forwards)-forwardsKept:]; !slices.Equal(got, want) {
				t.Fatalf("forwards = %+v, want the last %d: %+v", got, forwardsKept, want)
			}
		})
	}
}

func TestALedgersTakeOverAnswersTheForwardsTheAttemptItTookOverIntended(t *testing.T) {
	kv := openTestBucket(t)
	intended := Forward{Digest: "\x00\xff digest of the stopped pod's forward", Holder: "ses_target", MsgID: "event-1:agent.ses_target"}
	ours := Forward{Digest: "digest of the take-over's forward", Holder: "ses_target", MsgID: "envoy.caller.key:agent.ses_target"}
	for name, pods := range map[string]func(clock *testClock) (stopped, taker, other Ledger){
		"memory": func(clock *testClock) (Ledger, Ledger, Ledger) {
			memory := newTestMemory(clock)
			return memory, memory, memory
		},
		"kv": func(clock *testClock) (Ledger, Ledger, Ledger) {
			return newTestKV(kv, "boot-a", clock), newTestKV(kv, "boot-b", clock), newTestKV(kv, "boot-c", newTestClock())
		},
		"joining": func(clock *testClock) (Ledger, Ledger, Ledger) {
			joining := NewJoining(testTakeoverAfter)
			joining.Join(newTestKV(kv, "boot-a", clock))
			return joining, newTestKV(kv, "boot-b", clock), newTestKV(kv, "boot-c", newTestClock())
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			stopped, taker, other := pods(clock)
			key := "publish.in-doubt-" + name
			if got := mustAttempt(t, stopped, key, "ses_target", Proceed, intended).InDoubt; len(got) != 0 {
				t.Fatalf("a first attempt has %+v in doubt, want nothing", got)
			}
			clock.Advance(testTakeoverAfter + time.Second)
			over := mustAttempt(t, taker, key, "ses_target", Proceed, ours)
			if !slices.Equal(over.InDoubt, []Forward{intended}) {
				t.Fatalf("the take-over has %+v in doubt, want the forward the attempt it took over intended", over.InDoubt)
			}
			if err := taker.Clear(over); err != nil {
				t.Fatalf("Clear of the take-over: %v", err)
			}
			again := mustAttempt(t, other, key, "ses_target", Proceed)
			if !slices.Equal(again.InDoubt, []Forward{intended, ours}) {
				t.Fatalf("another boot's attempt at once after a cleared take-over has %+v in doubt, want both intended forwards", again.InDoubt)
			}
			if err := other.Record(again); err != nil {
				t.Fatalf("Record: %v", err)
			}
			clock.Advance(DeliveredAge + time.Second)
			if got := mustAttempt(t, taker, key, "ses_target", Proceed).InDoubt; len(got) != 0 {
				t.Fatalf("an attempt over a delivered record has %+v in doubt, want nothing", got)
			}
		})
	}
}

func TestKV_AClearedRecordIsNoAnswerAndAnAnswerOverItIsOneWithNothingInDoubt(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	a, b := newTestKV(kv, "boot-a", clock), newTestKV(kv, "boot-b", clock)
	key := "relay.stream.31"
	intended := Forward{Digest: "digest of the stopped pod's forward", Holder: "ses_target", MsgID: "event-31:agent.ses_target"}
	mustAttempt(t, a, key, "ses_target", Proceed, intended)
	clock.Advance(testTakeoverAfter + time.Second)
	if err := b.Clear(mustAttempt(t, b, key, "ses_target", Proceed)); err != nil {
		t.Fatalf("Clear of the take-over: %v", err)
	}
	if record := readRecord(t, kv, a.Key(key, "ses_target")); record.State != stateCleared {
		t.Fatalf("record after the take-over's Clear = %+v, want cleared", record)
	}
	if answered, err := a.WasAnswered(key, "ses_target"); err != nil || answered {
		t.Fatalf("WasAnswered of a cleared record = %v, %v; want no answer", answered, err)
	}
	if err := a.Answered(key, "ses_target"); err != nil {
		t.Fatalf("Answered over a cleared record: %v", err)
	}
	if answered, err := b.WasAnswered(key, "ses_target"); err != nil || !answered {
		t.Fatalf("WasAnswered after an answer over a cleared record = %v, %v; want the answer", answered, err)
	}
	if got := mustAttempt(t, b, key, "ses_target", Delivered).InDoubt; len(got) != 0 {
		t.Fatalf("an attempt over the answer has %+v in doubt, want nothing", got)
	}
	clock.Advance(DeliveredAge + 5*time.Second)
	if answered, err := b.WasAnswered(key, "ses_target"); err != nil || answered {
		t.Fatalf("WasAnswered DeliveredAge and 5 s after the answer = %v, %v; want no answer", answered, err)
	}
	if got := mustAttempt(t, b, key, "ses_target", Proceed).InDoubt; len(got) != 0 {
		t.Fatalf("a take-over of the answer has %+v in doubt, want nothing: the answer replaced the cleared record", got)
	}
}

func TestALedgersTakeOverKeepsTheLastForwardsIntended(t *testing.T) {
	kv := openTestBucket(t)
	for name, ledgerOn := range map[string]func(clock *testClock) Ledger{
		"memory": func(clock *testClock) Ledger { return newTestMemory(clock) },
		"kv":     func(clock *testClock) Ledger { return newTestKV(kv, "boot-a", clock) },
	} {
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			ledger := ledgerOn(clock)
			key := "publish.many-intended-" + name
			intended := make([]Forward, forwardsKept+2)
			for i := range intended {
				intended[i] = Forward{Digest: "digest " + string(rune('a'+i)), Holder: "ses_target", MsgID: "event-" + string(rune('a'+i)) + ":agent.ses_target"}
				mustAttempt(t, ledger, key, "ses_target", Proceed, intended[i])
				clock.Advance(testTakeoverAfter + time.Second)
			}
			if got, want := mustAttempt(t, ledger, key, "ses_target", Proceed).InDoubt, intended[len(intended)-forwardsKept:]; !slices.Equal(got, want) {
				t.Fatalf("after %d take-overs the forwards in doubt are %+v, want the last %d intended: %+v", len(intended), got, forwardsKept, want)
			}
		})
	}
}

// A listener that joins the machine's lease after it started without the bucket keeps every pair
// it forwarded, attempted or kept in process before the join out of a second delivery for as long
// as that record stops one (Joining): a pair its Memory delivered, or has an attempt of in flight,
// answers from the Memory once it has joined, and the KV ledger is not written for it; an attempt
// the Memory made before the join settles in the Memory after it, and a pair the Memory holds
// nothing of is the KV ledger's, which every other boot of the machine reads. Without the Memory's
// answer the delivered pair would Proceed on the KV ledger, which holds no record of it.
func TestJoining_APairDeliveredBeforeTheJoinIsNotDeliveredAgainAfterIt(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	ledger := NewJoining(testTakeoverAfter)
	ledger.memory.now = clock.Now

	if err := ledger.Record(mustAttempt(t, ledger, "publish.delivered", "ses_target", Proceed)); err != nil {
		t.Fatalf("Record before the join: %v", err)
	}
	inFlight := mustAttempt(t, ledger, "publish.in_flight", "ses_target", Proceed)

	joined := newTestKV(kv, "boot-a", clock)
	ledger.Join(joined)
	mustAttempt(t, ledger, "publish.delivered", "ses_target", Delivered)
	mustAttempt(t, ledger, "publish.in_flight", "ses_target", InFlight)
	for _, key := range []string{"publish.delivered", "publish.in_flight"} {
		if _, err := kv.Get(joined.Key(key, "ses_target")); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the KV ledger holds a record of %s after the join: %v, want none", key, err)
		}
	}
	if err := ledger.Record(inFlight); err != nil {
		t.Fatalf("Record of the attempt made before the join: %v", err)
	}
	mustAttempt(t, ledger, "publish.in_flight", "ses_target", Delivered)

	fresh := mustAttempt(t, ledger, "publish.fresh", "ses_target", Proceed)
	if record := readRecord(t, kv, joined.Key("publish.fresh", "ses_target")); record.State != stateAttempted || record.Boot != "boot-a" {
		t.Fatalf("record of a pair first attempted after the join = %+v, want attempted by boot-a", record)
	}
	if err := ledger.Record(fresh); err != nil {
		t.Fatalf("Record after the join: %v", err)
	}
	mustAttempt(t, newTestKV(kv, "boot-b", clock), "publish.fresh", "ses_target", Delivered)

	clock.Advance(DeliveredAge + time.Second)
	mustAttempt(t, ledger, "publish.delivered", "ses_target", Proceed)
}

// After the join the Memory is reached only through held, which no Attempt writes to, so
// held sweeps the records made before the join as Attempt would: a record past the longest age it
// can hold for is gone once held is reached after it, rather than staying for the life of the
// process.
func TestJoining_HeldSweepsTheRecordsMadeBeforeTheJoinOnceTheirAgePasses(t *testing.T) {
	kv := openTestBucket(t)
	clock := newTestClock()
	ledger := NewJoining(testTakeoverAfter)
	ledger.memory.now = clock.Now

	before := Key{DedupeKey: "publish.before", SessionID: "ses_target"}
	mustAttempt(t, ledger, before.DedupeKey, before.SessionID, Proceed)

	ledger.Join(newTestKV(kv, "boot-a", clock))

	clock.Advance(max(AttemptedAge, testTakeoverAfter) + sweepEvery + time.Second)
	mustAttempt(t, ledger, "publish.after", "ses_target", Proceed)

	if _, kept := ledger.memory.records[before]; kept {
		t.Fatal("the record made before the join was not swept once held was reached past its age")
	}
}

// Join waits for an Attempt the Memory is answering, so the pair it writes is one the Memory holds
// a record of after the join: an attempt the Memory answers just before the join is not met by one
// the KV ledger answers just after it.
func TestJoining_JoinWaitsForAnAttemptTheMemoryIsAnswering(t *testing.T) {
	kv := openTestBucket(t)
	ledger := NewJoining(testTakeoverAfter)
	inside, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	ledger.memory.now = func() time.Time {
		first.Do(func() {
			close(inside)
			<-release
		})
		return time.Now()
	}
	attempted := make(chan Verdict, 1)
	go func() {
		attempt, err := ledger.Attempt("publish.abc", "ses_target")
		if err != nil {
			t.Errorf("Attempt before the join: %v", err)
		}
		attempted <- attempt.Verdict
	}()
	<-inside
	joined := make(chan struct{})
	go func() {
		ledger.Join(newTestKV(kv, "boot-a", newTestClock()))
		close(joined)
	}()
	select {
	case <-joined:
		t.Error("Join returned while an Attempt the Memory is answering had not finished")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-joined
	if verdict := <-attempted; verdict != Proceed {
		t.Fatalf("the Attempt the Memory answered = %s, want proceed", verdict)
	}
	mustAttempt(t, ledger, "publish.abc", "ses_target", InFlight)
}
