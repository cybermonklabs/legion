package cistore

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type staleOnceKV struct {
	natsgo.KeyValue
	key string

	mu     sync.Mutex
	stale  natsgo.KeyValueEntry
	armed  bool
	served int
}

func (kv *staleOnceKV) arm(stale natsgo.KeyValueEntry) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	kv.stale, kv.armed = stale, true
}

func (kv *staleOnceKV) staleReads() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.served
}

func (kv *staleOnceKV) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	if key == kv.key && kv.armed {
		kv.armed = false
		kv.served++
		stale := kv.stale
		kv.mu.Unlock()
		return stale, nil
	}
	kv.mu.Unlock()
	return kv.KeyValue.Get(key)
}

type legacyEntry struct{ jetstream.KeyValueEntry }

func (e legacyEntry) Operation() natsgo.KeyValueOp {
	return natsgo.KeyValueOp(e.KeyValueEntry.Operation())
}

func passMinutes(z *summarizer, pub Publisher, logger *logging.Logger, fake *clocktest.Fake, n int) {
	start := fake.Now()
	for i := range n {
		fake.Set(start.Add(time.Duration(i) * time.Minute))
		z.pass(context.Background(), pub, logger, fake.Now().UnixMilli())
	}
}

// If this test fails because it is brittle, delete it.
func TestASettlementWhoseMarkReadsACopyBehindIsPublishedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stale bool
	}{
		{"the mark's read answered by a copy behind the claim", true},
		{"control: the mark's read answered by a current copy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := standingFake()
			store := openStore(t, conn, WithClock(stampsOn(t, fake)))
			const (
				owner  = "example-org"
				repo   = "example-repo"
				number = "42"
				sha    = "abcdef1234567890abcdef1234567890abcdef12"
			)
			if err := recordCheck(store, owner, repo, number, sha, "build", "906", "https://example.test/906", "completed", "success", "2026-11-22T19:50:00Z"); err != nil {
				t.Fatalf("record a finished check: %v", err)
			}
			waitCacheChecks(t, store, owner, repo, number, sha, 1)
			setLastEventAt(t, store, owner, repo, number, sha, 0)
			key := Key(owner, repo, number, sha)
			original := store.watcher.KV()
			read, err := original.WatchHandle().Get(testnats.Context(t), key)
			if err != nil {
				t.Fatalf("read the unclaimed record: %v", err)
			}
			unclaimed := legacyEntry{read}
			kv := &staleOnceKV{KeyValue: original.Legacy(), key: key}
			useKV(t, store, kv)
			t.Cleanup(func() { useKV(t, store, original.Legacy()) })
			var armed sync.Once
			pub := &recPub{onPublish: func(contracts.Envelope) {
				if tc.stale {
					armed.Do(func() { kv.arm(unclaimed) })
				}
			}}
			z := testSummarizer(store, time.Second)
			passMinutes(z, pub, logging.New("test"), fake, 4)
			if got := pub.count(); got != 1 {
				t.Fatalf("the head was published %d times, want once", got)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.stale]; kv.staleReads() != want {
				t.Fatalf("the stale copy answered %d reads, want %d", kv.staleReads(), want)
			}
			st := getState(t, store, owner, repo, number, sha)
			if !st.SettledEmitted || st.EmittedCount != 1 || st.Claim != nil {
				t.Fatalf("the record after its settlement is %+v, want it settled once with no claim", st)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAMarkThatFindsNoClaimOnTheLeaderIsLogged(t *testing.T) {
	t.Parallel()
	const notMarked = "checks settlement not marked"
	for _, tc := range []struct {
		name      string
		reclaimed bool
	}{
		{"another listener reclaimed the claim before the mark", true},
		{"control: the claim stands when the mark reads it", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			store := openStore(t, conn)
			h := head{owner: "example-org", repo: "example-repo", number: "42", sha: "3333333333333333333333333333333333333333"}
			if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "909", "https://example.test/909", "completed", "success", "2026-11-22T19:52:00Z"); err != nil {
				t.Fatalf("record a finished check: %v", err)
			}
			waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 1)
			setLastEventAt(t, store, h.owner, h.repo, h.number, h.sha, 0)
			generation := getState(t, store, h.owner, h.repo, h.number, h.sha).Generation
			pub := &recPub{onPublish: func(contracts.Envelope) {
				if !tc.reclaimed {
					return
				}
				if reclaimed, err := store.ReclaimSettlement(h.key(), generation, math.MaxInt64); err != nil || !reclaimed {
					t.Errorf("reclaim the published claim = %t, %v; want it reclaimed", reclaimed, err)
				}
			}}
			var logs logtest.Buffer
			runSummaryTick(store, pub, time.Second, logging.NewWithWriter("test", &logs))
			if got := pub.count(); got != 1 {
				t.Fatalf("the head was published %d times, want once", got)
			}
			if tc.reclaimed {
				assertWarning(t, &logs, notMarked, h, map[string]any{"generation": float64(generation)})
				return
			}
			if lines := warnings(&logs, notMarked); len(lines) != 0 {
				t.Fatalf("%d lines %q where the mark applied, want none:\n%s", len(lines), notMarked, logs.String())
			}
			if st := getState(t, store, h.owner, h.repo, h.number, h.sha); !st.SettledEmitted {
				t.Fatalf("the record after its settlement is %+v, want it settled", st)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestASettlementAReArmReplacedAfterItsClaimIsNotPublishedWhileTheCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{"the check's read answered by a copy behind the re-arm", true},
		{"control: the check's read answered by a current copy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := standingFake()
			store := openStore(t, conn, WithClock(stampsOn(t, fake)))
			rearming := openStore(t, conn, WithClock(stampsOn(t, fake)))
			h := head{owner: "example-org", repo: "example-repo", number: "42", sha: "4444444444444444444444444444444444444444"}
			if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "910", "https://example.test/910", "completed", "success", "2026-11-22T19:53:00Z"); err != nil {
				t.Fatalf("record a finished check: %v", err)
			}
			waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 1)
			setLastEventAt(t, store, h.owner, h.repo, h.number, h.sha, 0)
			claimedGeneration := getState(t, store, h.owner, h.repo, h.number, h.sha).Generation
			key := h.key()
			original := store.watcher.KV()
			bucket, ctx := original.WatchHandle(), testnats.Context(t)
			kv := &staleOnceKV{key: key}
			rearmed := false
			kv.KeyValue = &interleavingKV{KeyValue: original.Legacy(), afterUpdate: func(got string, _ []byte, _ uint64) {
				if got != key || rearmed {
					return
				}
				rearmed = true
				read, err := bucket.Get(ctx, key)
				if err != nil {
					t.Errorf("read the claimed record: %v", err)
					return
				}
				claimed := legacyEntry{read}
				if err := recordCheck(rearming, h.owner, h.repo, h.number, h.sha, "lint", "911", "https://example.test/911", "completed", "success", "2026-11-22T19:54:00Z"); err != nil {
					t.Errorf("re-arm the claimed record: %v", err)
					return
				}
				if tc.behind {
					kv.arm(claimed)
				}
			}}
			useKV(t, store, kv)
			t.Cleanup(func() { useKV(t, store, original.Legacy()) })
			pub := &recPub{}
			z := testSummarizer(store, time.Second)
			passMinutes(z, pub, logging.New("test"), fake, 4)
			if !rearmed {
				t.Fatal("no claim of the head landed, so no re-arm replaced its snapshot: the row tested nothing")
			}
			if want := map[bool]int{true: 1, false: 0}[tc.behind]; kv.staleReads() != want {
				t.Fatalf("the stale copy answered %d reads, want %d", kv.staleReads(), want)
			}
			published := pub.all()
			keys := make([]string, len(published))
			for i, env := range published {
				keys[i] = env.DedupeKey
			}
			if len(published) != 1 {
				t.Fatalf("the head was published %d times %v, want once, after its re-arm", len(published), keys)
			}
			if replaced := fmt.Sprintf(".g%d", claimedGeneration); strings.HasSuffix(keys[0], replaced) {
				t.Fatalf("the head was published as %s, the snapshot its re-arm replaced (generation %d)", keys[0], claimedGeneration)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARestartPublishesNoSettlementForAHeadAlreadySettled(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	const (
		owner       = "example-org"
		repo        = "example-repo"
		number      = "42"
		settledSHA  = "1111111111111111111111111111111111111111"
		finishedSHA = "2222222222222222222222222222222222222222"
	)
	logger := logging.New("test")
	fake := standingFake()
	before := openStore(t, conn, WithClock(stampsOn(t, fake)))
	if err := recordCheck(before, owner, repo, number, settledSHA, "build", "907", "https://example.test/907", "completed", "success", "2026-11-22T19:50:00Z"); err != nil {
		t.Fatalf("record the settled head's check: %v", err)
	}
	waitCacheChecks(t, before, owner, repo, number, settledSHA, 1)
	setLastEventAt(t, before, owner, repo, number, settledSHA, 0)
	settledBy := &recPub{}
	runSummaryTick(before, settledBy, time.Second, logger)
	if got := settledBy.count(); got != 1 {
		t.Fatalf("the listener before the restart published %d settlements, want the settled head's one", got)
	}
	if st := getState(t, before, owner, repo, number, settledSHA); !st.SettledEmitted {
		t.Fatalf("the settled head's record is %+v, want it settled", st)
	}
	if err := recordCheck(before, owner, repo, number, finishedSHA, "build", "908", "https://example.test/908", "completed", "success", "2026-11-22T19:51:00Z"); err != nil {
		t.Fatalf("record the finished head's check: %v", err)
	}
	waitCacheChecks(t, before, owner, repo, number, finishedSHA, 1)
	setLastEventAt(t, before, owner, repo, number, finishedSHA, 0)
	forgetTestSummarizer(before)
	before.StopWatch()

	after := openStore(t, conn, WithClock(stampsOn(t, fake)))
	pub := &recPub{}
	z := testSummarizer(after, time.Second)
	passMinutes(z, pub, logger, fake, 3)
	published := pub.all()
	if len(published) != 1 {
		t.Fatalf("the restart published %d settlements, want only the finished head's one", len(published))
	}
	if want := "github.checks." + owner + "/" + repo + ".pr." + number + "." + finishedSHA + ".g"; len(published[0].DedupeKey) < len(want) || published[0].DedupeKey[:len(want)] != want {
		t.Fatalf("the restart published %s, want the finished head %s", published[0].DedupeKey, finishedSHA)
	}
}

func TestAHeadReadFromTheLeaderIsNotAnsweredByACopyBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		read   func(w *Writer, owner, repo, number, sha string) (HeadRecord, error)
		behind bool
	}{
		{"Writer.ReadHeadFromLeader", (*Writer).ReadHeadFromLeader, false},
		{"control: Writer.ReadHead", (*Writer).ReadHead, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			listener := openStore(t, conn)
			h := head{owner: "example-org", repo: "example-repo", number: "46", sha: "4646464646464646464646464646464646464646"}
			putRecord(t, listener, h, func(st *State) {
				st.Checks["build"] = Check{Name: "build", CheckRunID: 801, URL: "https://example-host/runs/801", Status: "in_progress", ObservedAt: "2026-11-22T01:00:00Z"}
			})
			w := dispatchWriter(t, conn)
			bucket := w.store.kv()
			running, err := bucket.WatchHandle().Get(testnats.Context(t), h.key())
			if err != nil {
				t.Fatalf("read the record that holds the run in progress: %v", err)
			}
			putRecord(t, listener, h, func(*State) {})
			copyBehind := &staleOnceKV{KeyValue: bucket.Legacy(), key: h.key()}
			copyBehind.arm(legacyEntry{running})
			handle := bus.NewKeyValue(copyBehind, bucket.WatchHandle(), bucket.Streams())
			w.store.kv = func() bus.KeyValue { return handle }
			record, err := tc.read(w, h.owner, h.repo, h.number, h.sha)
			if err != nil || !record.Found {
				t.Fatalf("the read answered %+v (%v), want the head's record", record.Carriage, err)
			}
			if record.WaitsOnAnEnd() != tc.behind {
				t.Fatalf("the record read waits on an end: %t, want %t (the bucket holds the run ended, the copy behind holds it in progress)", record.WaitsOnAnEnd(), tc.behind)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.behind]; copyBehind.staleReads() != want {
				t.Fatalf("the copy behind answered %d reads, want %d", copyBehind.staleReads(), want)
			}
		})
	}
}
