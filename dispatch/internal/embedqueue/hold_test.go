package embedqueue

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"math"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/embed"
	"github.com/cybermonklabs/legion/dispatch/internal/embed/embedtest"
	"github.com/cybermonklabs/legion/dispatch/internal/retry"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func queueTestWindow(t *testing.T, db *store.Store, id, text string) {
	t.Helper()
	mustExec(t, db.Pool, `select embedding_windows_enqueue('document_block', split_part($1, '#', 1),
		jsonb_build_array(jsonb_build_object('suffix', split_part($1, '#', 2), 'text', $2::text, 'covers', array['b1'])))`, id, text)
}

func TestTheQueueEmbedsOnlyUnderItsHold(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			db := storetest.Open(t)
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			queueTestWindow(t, db, "held#1", "One owed window")
			model := newPlaceEmbedder(configuredIdentity)
			deps, hold := takeTestQueue(t, Deps{Store: db, Embedder: model})
			if n, _, _, _, err := ProcessBatch(t.Context(), deps); err != nil || n != 0 || len(model.calls) != 0 {
				t.Fatalf("with the gate off: %d stored, %d model calls, %v", n, len(model.calls), err)
			}
			activateTestQueue(t, db)
			other := deps
			other.Holder = uuid.New()
			if n, _, _, _, err := ProcessBatch(t.Context(), other); !errors.Is(err, duty.ErrHoldLost) || n != 0 || len(model.calls) != 0 {
				t.Fatalf("without its own hold: %d stored, %d calls, %v", n, len(model.calls), err)
			}
			releaseTestQueue(t, hold)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			embedded := make(chan string, 1)
			modelCall := &oneTextEmbedder{call: func(text string) ([][]float32, error) {
				var holder uuid.UUID
				err := db.Pool.QueryRow(ctx, `select holder from duty_holds where name=$1 and expires_at > now()`, HoldName).Scan(&holder)
				if err != nil || holder == uuid.Nil {
					return nil, errors.New("model called without a live queue hold")
				}
				embedded <- text
				return fakeVectors(1), nil
			}}
			go func() {
				defer close(done)
				Run(ctx, Deps{Store: db, Embedder: modelCall, Leases: deps.Leases})
			}()
			defer func() { cancel(); testwait.Receive(t, "the holder to stop", done) }()
			if got := testwait.Receive(t, "a call made under the queue hold", embedded); got != "One owed window" {
				t.Fatalf("model received %q", got)
			}
			testwait.Eventually(t, "the held model result to be stored", func() bool { return pendingCount(t, db) == 0 })
		})
	}
}

type oneTextEmbedder struct {
	bedrockShaped
	call func(string) ([][]float32, error)
}

func (m *oneTextEmbedder) Limits() embed.Limits {
	limits := m.bedrockShaped.Limits()
	limits.MaxBatchTexts = 1
	return limits
}

func (m *oneTextEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	return m.call(texts[0])
}

func TestATakeoverWhileABatchIsOutstandingStoresEachResultOnce(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			for _, successorFirst := range []bool{false, true} {
				name := "former finishes first"
				if successorFirst {
					name = "successor stores first"
				}
				t.Run(name, func(t *testing.T) {
					takeoverStoresEachResultOnce(t, schema, successorFirst)
				})
			}
		})
	}
}

func takeoverStoresEachResultOnce(t *testing.T, schema string, successorFirst bool) {
	db := storetest.Open(t)
	if schema == "contract" {
		mustExec(t, db.Pool, kepttriggers.DropSQL)
	}
	activateTestQueue(t, db)
	queueTestWindow(t, db, "takeover#1", "late success")
	queueTestWindow(t, db, "takeover#2", "late failure")
	queueTestWindow(t, db, "takeover#3", "not yet taken")
	storetest.WitnessVectorWrites(t, db)
	started := make(chan string, 3)
	finish := make(chan struct{})
	former := &oneTextEmbedder{call: func(text string) ([][]float32, error) {
		started <- text
		<-finish
		if text == "late failure" {
			return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
		}
		return fakeVectors(1), nil
	}}
	deps, first := takeTestQueue(t, Deps{Store: db, Embedder: former})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var formerErr error
	go func() {
		defer close(done)
		formerErr = scan(ctx, deps)
	}()
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
		cancel()
		testwait.ReceiveInCleanup(t, "the former holder's outstanding batches to stop", done)
	}()
	a := testwait.Receive(t, "one outstanding call", started)
	b := testwait.Receive(t, "another outstanding call", started)
	if a == b || a == "not yet taken" || b == "not yet taken" {
		t.Fatalf("the two batches called for %q and %q", a, b)
	}
	if err := first.Lapse(t.Context()); err != nil {
		t.Fatal(err)
	}
	second, _ := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{}})
	storeSuccessor := func() {
		t.Helper()
		if n, failed, _, _, err := ProcessBatch(t.Context(), second); err != nil || n != 3 || failed != 0 {
			t.Fatalf("successor stored %d, failed %d, %v", n, failed, err)
		}
	}
	requireSingleStores := func() {
		t.Helper()
		var stores, repeated int
		var repeatedItems []string
		if err := db.Pool.QueryRow(t.Context(), `select count(*), count(*)-count(distinct id),
			array(select id from vector_writes where embedded group by id having count(*) > 1 order by id) from vector_writes where embedded`).
			Scan(&stores, &repeated, &repeatedItems); err != nil {
			t.Fatal(err)
		}
		if stores != 3 || repeated != 0 {
			t.Fatalf("want one store per item, got %d stores, %d repeats of %v", stores, repeated, repeatedItems)
		}
	}
	if successorFirst {
		storeSuccessor()
		requireSingleStores()
		t.Log("successor committed one store of each item while both former calls remain blocked")
	}
	close(finish)
	testwait.Receive(t, "the former holder's outstanding batches to finish", done)
	if successorFirst {
		requireSingleStores()
	}
	if !errors.Is(formerErr, duty.ErrHoldLost) {
		t.Fatalf("former holder accepted a late result: %v", formerErr)
	}
	if !successorFirst {
		var stores, attempts int
		if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from vector_writes where embedded),
			(select coalesce(sum(attempt_count),0) from embedding_queue)`).Scan(&stores, &attempts); err != nil || stores != 0 || attempts != 0 || pendingCount(t, db) != 3 {
			t.Fatalf("former holder left %d stores and %d attempts: %v", stores, attempts, err)
		}
		storeSuccessor()
	}
	requireSingleStores()
	var attempts int
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(sum(attempt_count),0) from embedding_queue`).Scan(&attempts); err != nil || attempts != 0 || pendingCount(t, db) != 0 {
		t.Fatalf("takeover left %d attempts and %d still queued: %v", attempts, pendingCount(t, db), err)
	}
}

type failingReads struct {
	upkeep.Leases
	gates, identities, passed atomic.Int32
	broken                    atomic.Bool
	failed                    atomic.Int32
	hangs, identityHangs      atomic.Bool
	hung                      atomic.Int32
}

var errTestRead = errors.New("the test fails this read")

func failOnce(left *atomic.Int32) bool { return left.CompareAndSwap(1, 0) }

func (r *failingReads) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if options.AccessMode != pgx.ReadOnly {
		return r.Leases.BeginTx(ctx, options)
	}
	if r.hangs.Load() {
		r.hung.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if r.broken.Load() {
		r.failed.Add(1)
		return nil, errTestRead
	}
	if failOnce(&r.gates) {
		return nil, errTestRead
	}
	return r.Leases.BeginTx(ctx, options)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

func (r *failingReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "from embedder_active") {
		if r.identityHangs.Load() {
			r.hung.Add(1)
			<-ctx.Done()
			return failedRow{ctx.Err()}
		}
		if failOnce(&r.identities) {
			return failedRow{errTestRead}
		}
		r.passed.Add(1)
	}
	return r.Leases.QueryRow(ctx, sql, args...)
}

type contextEmbedder struct {
	bedrockShaped
	call func(context.Context) ([][]float32, error)
}

func (m *contextEmbedder) Embed(ctx context.Context, _ []string, _ embed.InputType) ([][]float32, error) {
	return m.call(ctx)
}

type flight struct {
	call   context.Context
	calls  chan context.Context
	finish chan struct{}
}

func holdWithACallInFlight(t *testing.T, deps Deps) flight {
	t.Helper()
	activateTestQueue(t, deps.Store)
	queueTestWindow(t, deps.Store, "flight#1", "One call in flight")
	f := flight{calls: make(chan context.Context, 2), finish: make(chan struct{})}
	deps.Embedder = &contextEmbedder{call: func(ctx context.Context) ([][]float32, error) {
		f.calls <- ctx
		select {
		case <-f.finish:
			return fakeVectors(1), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, deps)
	}()
	t.Cleanup(func() { cancel(); testwait.ReceiveInCleanup(t, "the holder to stop", done) })
	f.call = testwait.Receive(t, "a call made under the queue hold", f.calls)
	return f
}

func queueHolder(t *testing.T, db *store.Store) (holder uuid.UUID) {
	t.Helper()
	err := db.Pool.QueryRow(t.Context(), `select holder from duty_holds where name = $1 and expires_at > now()`, HoldName).Scan(&holder)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the queue's holder: %v", err)
	}
	return holder
}

// The holder reads the gate and the active identity each second. One failed read says nothing of either, so it must not
// end the hold: that would throw away the model calls in flight, which the next holder would pay for again.
func TestOneFailedReadOfTheGateOrTheIdentityKeepsTheHold(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	reads := &failingReads{Leases: storetest.RawLeases(t, db.Pool)}
	flight := holdWithACallInFlight(t, Deps{Store: db, Leases: reads})
	before := queueHolder(t, db)

	reads.gates.Store(1)
	reads.identities.Store(1)
	testwait.Eventually(t, "one gate read and one identity read to fail", func() bool {
		return reads.gates.Load() == 0 && reads.identities.Load() == 0
	})
	passed := reads.passed.Load()
	testwait.Eventually(t, "a later identity read to pass", func() bool { return reads.passed.Load() > passed })
	if err := context.Cause(flight.call); err != nil {
		t.Fatalf("the call in flight ended after one failed read of the gate and one of the identity: %v", err)
	}
	if after := queueHolder(t, db); after != before || before == uuid.Nil {
		t.Fatalf("the queue's holder is %v after the failed reads, want %v still", after, before)
	}
	close(flight.finish)
	testwait.Eventually(t, "the call's vector to be stored", func() bool { return pendingCount(t, db) == 0 })
	if len(flight.calls) != 0 {
		t.Fatal("the text went to the model again")
	}
}

func TestAHolderThatMayNotEmbedFreesTheHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(*testing.T, *store.Store, *failingReads, *clocktest.Fake, context.Context)
		want error
	}{
		{"no read has passed for as long as a hold lives", func(t *testing.T, _ *store.Store, reads *failingReads, c *clocktest.Fake, call context.Context) {
			reads.broken.Store(true)
			testwait.Eventually(t, "two reads to fail", func() bool { return reads.failed.Load() >= 2 })
			if err := context.Cause(call); err != nil {
				t.Fatalf("the hold ended before its time was over: %v", err)
			}
			c.Advance(holdTTL)
		}, errTestRead},
		{"reads have failed for a while and the next one hangs", func(t *testing.T, _ *store.Store, reads *failingReads, c *clocktest.Fake, _ context.Context) {
			passed := c.Now()
			reads.broken.Store(true)
			testwait.Eventually(t, "a read to fail", func() bool { return reads.failed.Load() != 0 })
			c.Advance(holdTTL - time.Second)
			reads.hangs.Store(true)
			testwait.Eventually(t, "a read to hang", func() bool { return reads.hung.Load() != 0 })
			c.AwaitArmedAt(t, "the hanging read to end as long after the last one that passed as a hold lives", passed.Add(holdTTL))
			c.Advance(time.Second)
		}, context.DeadlineExceeded},
		{"the gate is off", func(t *testing.T, db *store.Store, _ *failingReads, _ *clocktest.Fake, _ context.Context) {
			mustExec(t, db.Pool, `update search_upkeep_state set marking = false, activated_at = null where id`)
		}, errQueueGateOff},
		{"another embedder is active", func(t *testing.T, db *store.Store, _ *failingReads, _ *clocktest.Fake, _ context.Context) {
			liveProcess(t, db, "another embedder", 0)
			mustExec(t, db.Pool, `update embedder_active set identity = 'another embedder'`)
		}, errIdentityInactive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			reads, c := &failingReads{Leases: storetest.RawLeases(t, db.Pool)}, newQueueClock(t, db)
			flight := holdWithACallInFlight(t, Deps{Store: db, Leases: reads, Clock: c})
			tc.end(t, db, reads, c, flight.call)
			testwait.Receive(t, "the call in flight to end with its hold", flight.call.Done())
			if err := context.Cause(flight.call); !errors.Is(err, tc.want) {
				t.Errorf("the hold ended with %v, want %v", err, tc.want)
			}
			testwait.Eventually(t, "the hold to be free", func() bool { return queueHolder(t, db) == uuid.Nil })
		})
	}
}

func TestAFirstQuestionThatHangsDoesNotKeepTheQueueFromItsHold(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	activateTestQueue(t, db)
	reads, c := &failingReads{Leases: storetest.RawLeases(t, db.Pool)}, newQueueClock(t, db)
	reads.identityHangs.Store(true)
	started := c.Now()
	runQueue(t, Deps{Store: db, Embedder: newPlaceEmbedder(configuredIdentity), Leases: reads, Clock: c})
	testwait.Eventually(t, "the first question to hang", func() bool { return reads.hung.Load() != 0 })
	c.AwaitArmedAt(t, "the first question to end", started.Add(holdTTL))
	reads.identityHangs.Store(false)
	c.Advance(holdTTL)
	c.AwaitArmedAt(t, "the next question", started.Add(holdTTL+gateInterval))
	c.Advance(gateInterval)
	testwait.Eventually(t, "the hold to be taken", func() bool { return queueHolder(t, db) != uuid.Nil })
}

func TestAHangingGateReadDoesNotHideALostHold(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	activateTestQueue(t, db)
	reads := &failingReads{Leases: storetest.RawLeases(t, db.Pool)}
	reads.hangs.Store(true)
	deps, hold := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{}, Leases: reads})
	ended := make(chan error, 1)
	go func() { ended <- runHeld(t.Context(), deps, hold) }()
	testwait.Eventually(t, "a read of the gate to hang", func() bool { return reads.hung.Load() != 0 })
	if err := hold.Lapse(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the holder to stop", ended); !errors.Is(err, duty.ErrHoldLost) {
		t.Fatalf("the holder stopped with %v, want %v", err, duty.ErrHoldLost)
	}
}

func TestAWriteWhoseHoldLapsesBeforeItsCommitIsRolledBack(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	activateTestQueue(t, db)
	queueTestWindow(t, db, "lapsed#1", "A text of a lost hold")
	deps, hold := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{}})
	err := deps.writeHeld(t.Context(), func(tx pgx.Tx) error {
		mustExec(t, tx, `delete from embedding_queue where id = 'lapsed#1'`)
		return hold.Lapse(t.Context())
	})
	if !errors.Is(err, duty.ErrHoldLost) {
		t.Errorf("the write whose hold lapsed before its commit returned %v, want %v", err, duty.ErrHoldLost)
	}
	if n := pendingCount(t, db); n != 1 {
		t.Errorf("%d texts are queued after that write, want the one it deleted still there", n)
	}
}

// A failure that the queue cannot write, because another transaction holds the item, waits for the next pass. Without its
// record the text would go to the model again at once, with no growing delay, and never reach the dead letter.
func TestAFailureOfAHeldItemIsRecordedBeforeItsNextModelCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		confirmed int
	}{
		{"throttled", embedtest.FakeThrottleError{Code: "ThrottlingException"}, 0},
		{"unusable vector", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			activateTestQueue(t, db)
			const title = "A title that another write holds"
			seedIssue(t, db, "KEEP", "KEEP-1", title)
			enqueueIssueFixture(t, db.Pool, "KEEP-1")
			writer, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			calls := 0
			model := &oneTextEmbedder{call: func(string) ([][]float32, error) {
				if calls++; calls > 1 {
					return fakeVectors(1), nil
				}
				if err := store.LockOwners(t.Context(), writer, store.IssueOwner("KEEP-1")); err != nil {
					t.Errorf("hold KEEP-1's owner lock: %v", err)
				}
				vectors := fakeVectors(1)
				vectors[0][0] = float32(math.NaN())
				return vectors, tc.err
			}}
			queueClock := newQueueClock(t, db)
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model, Clock: queueClock})
			pass := func(what string, wantCalls, wantAttempts, wantConfirmed int) (due time.Time) {
				t.Helper()
				if _, _, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || blocked {
					t.Fatalf("%s: blocked %t, %v", what, blocked, err)
				}
				var attempts, confirmed int
				if err := db.Pool.QueryRow(t.Context(), `select attempt_count, confirmed_failures, next_attempt_at
					from embedding_queue where kind = 'issue' and id = 'KEEP-1'`).Scan(&attempts, &confirmed, &due); err != nil {
					t.Fatal(err)
				}
				if calls != wantCalls || attempts != wantAttempts || confirmed != wantConfirmed {
					t.Fatalf("%s: %d model calls, %d attempts and %d confirmed failures on record; want %d, %d and %d",
						what, calls, attempts, confirmed, wantCalls, wantAttempts, wantConfirmed)
				}
				return due
			}
			pass("the pass whose call fails while a writer takes the issue", 1, 0, 0)
			pass("a pass while the writer still holds the issue", 1, 0, 0)
			if err := writer.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			retitle := func(to string) {
				t.Helper()
				mustExec(t, db.Pool, `update issues set title = $1 where key = 'KEEP-1'`, to)
			}
			retitle("A newer title, not queued yet")
			pass("a pass whose issue has a newer text", 1, 0, 0)
			retitle(title)
			if due, want := pass("the first pass that can record it", 1, 1, tc.confirmed), queueClock.Now().Add(retry.Delay(1)); !due.Equal(want) {
				t.Fatalf("the recorded failure falls due at %v, want %v", due, want)
			}
			forceEligible(t, db, "issue", "KEEP-1")
			if succeeded, _, _, _, err := ProcessBatch(t.Context(), deps); err != nil || succeeded != 1 || calls != 2 {
				t.Fatalf("the pass once the retry is due stored %d texts with %d model calls, %v; want 1 and 2", succeeded, calls, err)
			}
		})
	}
}

type commitAnswerLoser struct {
	net.Conn
	armed *atomic.Bool
	lost  atomic.Bool
}

func (c *commitAnswerLoser) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("Q\x00\x00\x00\x0bcommit\x00")) && c.armed.CompareAndSwap(true, false) {
		c.lost.Store(true)
	}
	return c.Conn.Write(p)
}

func (c *commitAnswerLoser) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.lost.Load() {
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestAFailureIsRecordedWhenTheWriteOfAnotherTextFails(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	activateTestQueue(t, db)
	queueTestWindow(t, db, "failed#1", "A text that the model refuses")
	queueTestWindow(t, db, "stored#1", "A text whose vector cannot be written")
	mustExec(t, db.Pool, `alter table embeddings add constraint test_no_vector check (embedding is null)`)
	model := &sequencedEmbedder{results: []bool{false, false, true, true}}
	deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model, Clock: newQueueClock(t, db)})
	if _, _, _, _, err := ProcessBatch(t.Context(), deps); err == nil || model.calls != 4 {
		t.Fatalf("the pass made %d model calls and answered %v, want both texts, each one, the canary, and the refused write", model.calls, err)
	}
	var failed, stored int
	if err := db.Pool.QueryRow(t.Context(), `select
		(select confirmed_failures from embedding_queue where id = 'failed#1'),
		(select attempt_count from embedding_queue where id = 'stored#1')`).Scan(&failed, &stored); err != nil {
		t.Fatal(err)
	}
	if failed != 1 || stored != 0 {
		t.Errorf("the queue holds %d confirmed failures of the refused text and %d attempts of the other, want 1 and 0", failed, stored)
	}
}

// An error of the write that records a failure does not say whether the write stands. Without its record the text goes to
// the model again at once. With a second record it would wait longer, and reach the dead letter sooner, than it should.
func TestAFailureWhoseWriteFailsIsCountedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		stands, queuedAgain bool
	}{
		{name: "the write is refused"},
		{name: "the write stands and its answer is lost", stands: true},
		{name: "the write is refused and the text is queued again", queuedAgain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			queueTestWindow(t, db, "failed#1", "A text whose call fails")
			var loseAnswer atomic.Bool
			lossy := storetest.Reopened(t, db, func(config *pgxpool.Config) {
				dial := config.ConnConfig.DialFunc
				config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					return &commitAnswerLoser{Conn: conn, armed: &loseAnswer}, err
				}
			})
			if !tc.stands {
				mustExec(t, db.Pool, `alter table embedding_queue add constraint test_no_retry check (attempt_count = 0)`)
			}
			calls := 0
			model := &contextEmbedder{call: func(context.Context) ([][]float32, error) {
				if calls++; calls > 1 {
					return fakeVectors(1), nil
				}
				loseAnswer.Store(tc.stands)
				return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
			}}
			deps, _ := takeTestQueue(t, Deps{Store: lossy, Embedder: model, Leases: storetest.RawLeases(t, db.Pool), Clock: newQueueClock(t, db)})
			type state struct{ Calls, Queued, Attempts int }
			pass := func(what string, wantBlocked bool, want state) {
				t.Helper()
				forceEligible(t, db, "document_block", "failed#1")
				if _, _, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || blocked != wantBlocked {
					t.Fatalf("%s: blocked %t, %v; want %t", what, blocked, err, wantBlocked)
				}
				got := state{Calls: calls, Queued: pendingCount(t, db)}
				if err := db.Pool.QueryRow(t.Context(), `select coalesce(sum(attempt_count), 0) from embedding_queue`).Scan(&got.Attempts); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("%s left %+v, want %+v", what, got, want)
				}
			}
			if tc.stands {
				pass("the pass that loses the write's answer", true, state{Calls: 1, Queued: 1, Attempts: 1})
				pass("the pass after it", false, state{Calls: 2})
				return
			}
			pass("the pass whose write is refused", true, state{Calls: 1, Queued: 1})
			if tc.queuedAgain {
				mustExec(t, db.Pool, `alter table embedding_queue drop constraint test_no_retry`)
				mustExec(t, db.Pool, `delete from embedding_queue`)
				queueTestWindow(t, db, "failed#1", "A text whose call fails")
				pass("the pass after the text left the queue and came back", false, state{Calls: 2})
				return
			}
			queueTestWindow(t, db, "other#1", "Another text")
			pass("a pass that cannot write the failure yet", false, state{Calls: 2, Queued: 1})
			mustExec(t, db.Pool, `alter table embedding_queue drop constraint test_no_retry`)
			pass("the first pass that can", false, state{Calls: 2, Queued: 1, Attempts: 1})
			pass("the retry", false, state{Calls: 3})
		})
	}
}

// Where the write of a failure stood and its answer was lost, the next scan can read the row from before that write.
func TestAFailureIsNotCountedAgainFromARowReadBeforeItsWrite(t *testing.T) {
	t.Parallel()
	for name, permanent := range map[string]bool{"a retry": false, "a confirmed failure": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			queueTestWindow(t, db, "failed#1", "A text whose call fails")
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{}})
			rows, _, err := scanPending(t.Context(), deps, nil, scanStart)
			if err != nil || len(rows) != 1 {
				t.Fatalf("the scan read %d rows, %v; want the one text", len(rows), err)
			}
			for range 2 {
				if _, failed := retryRows(t.Context(), deps, rows, permanent); failed {
					t.Fatal("the failure was not written")
				}
			}
			var attempts int
			if err := db.Pool.QueryRow(t.Context(), `select attempt_count from embedding_queue`).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 {
				t.Errorf("one failure counts as %d attempts, want 1", attempts)
			}
		})
	}
}

// A text that leaves the queue and comes back during its own call is a new one, with no failures yet.
func TestAFailureIsNotChargedToATextQueuedAgainDuringItsCall(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{
		"throttled":       embedtest.FakeThrottleError{Code: "ThrottlingException"},
		"unusable vector": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			queueTestWindow(t, db, "again#1", "A text queued twice")
			model := &contextEmbedder{call: func(context.Context) ([][]float32, error) {
				mustExec(t, db.Pool, `delete from embedding_queue`)
				queueTestWindow(t, db, "again#1", "A text queued twice")
				vectors := fakeVectors(1)
				vectors[0][0] = float32(math.NaN())
				return vectors, failure
			}}
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model, Clock: newQueueClock(t, db)})
			if _, _, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || blocked {
				t.Fatalf("the pass: blocked %t, %v", blocked, err)
			}
			var attempts, confirmed int
			if err := db.Pool.QueryRow(t.Context(), `select attempt_count, confirmed_failures from embedding_queue`).Scan(&attempts, &confirmed); err != nil {
				t.Fatal(err)
			}
			if attempts != 0 || confirmed != 0 {
				t.Errorf("the text queued again has %d attempts and %d confirmed failures, want none", attempts, confirmed)
			}
		})
	}
}

func TestAKeptFailureOfADeletedOrDeadItemIsForgotten(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	activateTestQueue(t, db)
	deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: newPlaceEmbedder(configuredIdentity), Clock: newQueueClock(t, db)})
	mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, dead, dead_model)
		values ('document_block', 'dead#1', 'A dead text', 'dead', true, $1)`, configuredIdentity)
	deps.unrecorded.keep([]pendingRow{
		{kind: "document_block", id: "gone#1", contentHash: "gone"},
		{kind: "document_block", id: "dead#1", contentHash: "dead"},
	}, true)
	if _, _, _, _, err := ProcessBatch(t.Context(), deps); err != nil {
		t.Fatal(err)
	}
	if len(deps.unrecorded.kept) != 0 {
		t.Errorf("the holder still keeps %v", deps.unrecorded.kept)
	}
}

// Two texts of one item can be at the model at once. When the older text fails last, the newer text's failure must stay
// kept, or the newer text goes to the model again with no record. The newer text can name the earlier time, since a text
// is queued at the time at which its writer's transaction began.
func TestALateFailureOfAnOlderTextLeavesTheNewerTextsFailureKept(t *testing.T) {
	t.Parallel()
	older := pendingRow{kind: "issue", id: "KEEP-1", contentHash: "older", pendingSince: time.Unix(2, 0)}
	newer := pendingRow{kind: "issue", id: "KEEP-1", contentHash: "newer", pendingSince: time.Unix(1, 0)}
	for name, failures := range map[string][]pendingRow{
		"the older text fails last": {newer, older},
		"the newer text fails last": {older, newer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failed := newUnrecordedFailures()
			for _, row := range failures {
				failed.keep([]pendingRow{row}, false)
			}
			if _, transient, rest := failed.split([]pendingRow{newer}); len(transient) != 1 || len(rest) != 0 {
				t.Fatalf("the newer text has %d kept failures and goes to the model %d times; want 1 and 0", len(transient), len(rest))
			}
		})
	}
}

func TestAQueuedTextAlreadyStoredIsSettledWithoutAModelCall(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		for _, state := range []struct {
			name                     string
			held, oldText, oldCovers bool
		}{
			{name: "the vector holds the queued text", held: true},
			{name: "the vector's row names another text", held: true, oldText: true},
			{name: "the vector's row names other blocks", held: true, oldCovers: true},
			{name: "control: a newer text is queued"},
		} {
			t.Run(schema+"/"+state.name, func(t *testing.T) {
				db := storetest.Open(t)
				if schema == "contract" {
					mustExec(t, db.Pool, kepttriggers.DropSQL)
				}
				stop := headCoverageWorker(t, db, nil)()
				waitForHeadCoverage(t, db)
				stop()
				const window, storedText = "settled#1", "A window its vector already holds"
				seedIssue(t, db, "SETL", "SETL-1", "An issue its vector already holds")
				saveHeadIssueVector(t, db.Pool, "SETL-1", configuredIdentity)
				headWindowVector(t, db.Pool, window, configuredIdentity, storedText, "2025-01-01")
				if state.oldText {
					mustExec(t, db.Pool, `update embeddings set text_snapshot = 'Another text', content_hash = `+contentHash("'Another text'")+`
						where (kind, id) in (('issue', 'SETL-1'), ('document_block', $1))`, window)
				}
				if state.oldCovers {
					mustExec(t, db.Pool, `update embeddings set covers = array['old-block']
						where kind = 'document_block' and id = $1`, window)
				}
				queuedText := storedText
				if !state.held {
					mustExec(t, db.Pool, `update issues set title = 'A newer title' where key = 'SETL-1'`)
					queuedText = "A newer window text"
				}
				mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key)
					select 'issue', i.key, t.text, `+contentHash("t.text")+`, i.project_key
					from issues i cross join lateral (select `+issueText+` as text) t where i.key = 'SETL-1'`)
				mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
					values ('document_block', $1, $2::text, `+contentHash("$2::text")+`)`, window, queuedText)
				if state.oldCovers {
					mustExec(t, db.Pool, `update embedding_queue set covers = array['new-block']
						where kind = 'document_block' and id = $1`, window)
				}
				storetest.WitnessVectorWrites(t, db)
				before := vectorVersions(t, db)
				model := newPlaceEmbedder(configuredIdentity)
				deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model})
				if n, failed, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || n != 2 || failed != 0 || blocked {
					t.Fatalf("the take settled or stored %d, failed %d, blocked %t: %v; want 2, 0", n, failed, blocked, err)
				}
				if queued := pendingCount(t, db); queued != 0 {
					t.Fatalf("the take left %d queue rows, want none", queued)
				}
				var stores, items, current int
				if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from vector_writes where embedded),
					(select count(distinct id) from vector_writes where embedded),
					(select count(*) from embeddings e where e.embedding is not null and e.model = $1
						and e.embedded_hash = e.content_hash and (e.kind = 'issue' and e.id = 'SETL-1'
							and e.embedded_hash = (select `+issueTextHash+` from issues i where i.key = e.id)
							and e.text_snapshot = (select `+issueText+` from issues i where i.key = e.id)
						or e.kind = 'document_block' and e.id = $2 and e.embedded_hash = `+contentHash("$3::text")+` and e.text_snapshot = $3::text))`,
					configuredIdentity, window, queuedText).Scan(&stores, &items, &current); err != nil {
					t.Fatal(err)
				}
				if current != 2 {
					t.Fatalf("%d of the 2 items hold a vector of their queued text after the take", current)
				}
				if state.held {
					wantStores := 0
					if state.oldText {
						wantStores = 2
					} else if state.oldCovers {
						wantStores = 1
					}
					if after := vectorVersions(t, db); len(model.calls) != 0 || stores != wantStores || maps.Equal(before, after) != (wantStores == 0) {
						t.Fatalf("settling called the model %d times and wrote %d vector rows, want 0 and %d; vector rows before %v, after %v",
							len(model.calls), stores, wantStores, before, after)
					}
				} else if len(model.calls) != 1 || stores != 2 || items != 2 {
					t.Fatalf("the newer texts took %d model calls and %d stores of %d items, want 1 call and one store of each of 2",
						len(model.calls), stores, items)
				}
				if state.oldCovers {
					var currentCovers bool
					if err := db.Pool.QueryRow(t.Context(), `select covers = array['new-block'] from embeddings
						where kind = 'document_block' and id = $1`, window).Scan(&currentCovers); err != nil || !currentCovers {
						t.Fatalf("the window's covers are not those of its queued text: %v", err)
					}
					after := vectorVersions(t, db)
					if before["issue/SETL-1"] != after["issue/SETL-1"] {
						t.Fatal("restoring the window's covers wrote the unchanged issue's vector row")
					}
				}
				requireHeadAnswer(t, db, "after the take")
			})
		}
	}
}

func vectorVersions(t *testing.T, db *store.Store) map[string][2]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select kind||'/'||id, ctid::text, xmin::text from embeddings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := make(map[string][2]string)
	for rows.Next() {
		var key, ctid, xmin string
		if err := rows.Scan(&key, &ctid, &xmin); err != nil {
			t.Fatal(err)
		}
		got[key] = [2]string{ctid, xmin}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNoWriteOfTheQueueWritesAVectorRow(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			db := storetest.Open(t)
			seedIssue(t, db, "NOWR", "NOWR-1", "A labelled vector row")
			seedIssue(t, db, "NOWR", "NOWR-2", "The stored text before the edit")
			for _, key := range []string{"NOWR-1", "NOWR-2"} {
				embedRowAs(t, db.Pool, "issue", key, embed.BedrockModel)
			}
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			activateTestQueue(t, db)
			mustExec(t, db.Pool, `update issues set title='An edit whose model call fails' where key='NOWR-2'`)
			mustExec(t, db.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,project_key)
				select 'issue',key,title,`+contentHash("title")+`,project_key from issues where key='NOWR-2'`)
			before := vectorVersions(t, db)
			assertUnchanged := func(stage string) {
				t.Helper()
				if got := vectorVersions(t, db); !maps.Equal(got, before) {
					t.Fatalf("%s changed embeddings: before %v, after %v", stage, before, got)
				}
			}
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{err: embedtest.FakeThrottleError{Code: "ThrottlingException"}}})
			assertUnchanged("taking the hold")
			var expires time.Time
			if err := db.Pool.QueryRow(t.Context(), `select expires_at from duty_holds where name=$1`, HoldName).Scan(&expires); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the hold to renew", func() bool {
				var renewed bool
				if err := db.Pool.QueryRow(t.Context(), `select expires_at > $2 from duty_holds where name=$1`, HoldName, expires).Scan(&renewed); err != nil {
					t.Fatal(err)
				}
				return renewed
			})
			assertUnchanged("renewing the hold")
			if n, failed, blocked, throttled, err := ProcessBatch(t.Context(), deps); err != nil || n != 0 || failed != 1 || blocked || !throttled {
				t.Fatalf("failure: %d stored, %d failed, blocked %t, throttled %t, %v", n, failed, blocked, throttled, err)
			}
			assertUnchanged("a failed call")
			forceEligible(t, db, "issue", "NOWR-2")
			if n, failed, blocked, throttled, err := ProcessBatch(t.Context(), deps); err != nil || n != 0 || failed != 1 || blocked || !throttled {
				t.Fatalf("retry: %d stored, %d failed, blocked %t, throttled %t, %v", n, failed, blocked, throttled, err)
			}
			assertUnchanged("the retry of a failed call")
			mustExec(t, db.Pool, `insert into search_upkeep_counts (kind, model, matched, dead, items)
				select 'component', '', false, false, count(*) + 17 from components
				on conflict (kind, model, matched, dead) do update set items = excluded.items`)
			coverageDrift := func() int64 {
				t.Helper()
				var drift int64
				if err := db.Pool.QueryRow(t.Context(), `select
					(select items from search_upkeep_counts where kind = 'component' and model = '' and not matched and not dead)
					- (select count(*) from components)`).Scan(&drift); err != nil {
					t.Fatal(err)
				}
				return drift
			}
			if drift := coverageDrift(); drift != 17 {
				t.Fatalf("coverage repair fixture has drift %d, want 17", drift)
			}
			active, err := (CountsDeps{Store: db}).recountUpkeep(t.Context())
			if err != nil || !active {
				t.Fatalf("coverage repair returned active=%t, %v", active, err)
			}
			if drift := coverageDrift(); drift != 0 {
				t.Fatalf("coverage repair left count drift %d", drift)
			}
			assertUnchanged("repairing coverage count drift without changing text")
			clearFixtureIssueMarks(t, db)
			waitsAtItsText := func() bool {
				t.Helper()
				var waits bool
				if err := db.Pool.QueryRow(t.Context(), `select exists (
					select from embedding_queue q join issues i on i.key = q.id
					where q.kind = 'issue' and q.id = 'NOWR-2' and not q.dead
					  and q.text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))
					  and q.content_hash = `+contentHash("q.text_snapshot")+`)`).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			}
			for _, spoiled := range []struct{ state, by string }{
				{"stale", `update embedding_queue set text_snapshot = 'A text the issue no longer has',
					content_hash = ` + contentHash("'A text the issue no longer has'") + ` where kind = 'issue' and id = 'NOWR-2'`},
				{"missing", `delete from embedding_queue where kind = 'issue' and id = 'NOWR-2'`},
			} {
				mustExec(t, db.Pool, spoiled.by)
				if waitsAtItsText() {
					t.Fatalf("the %s queue row still holds the issue's text before the coverage pass", spoiled.state)
				}
				if err := Cover(t.Context(), deps); err != nil {
					t.Fatalf("the coverage pass over a %s queue row: %v", spoiled.state, err)
				}
				if !waitsAtItsText() {
					t.Fatalf("the coverage pass did not repair the %s queue row", spoiled.state)
				}
				assertUnchanged("the coverage pass's repair of a " + spoiled.state + " queue row")
			}
			mustExec(t, db.Pool, `create table vector_row_updates(kind text, id text);
				create function witness_vector_row_update() returns trigger language plpgsql as $$
				begin insert into vector_row_updates values (new.kind, new.id); return new; end $$;
				create trigger witness_vector_row_update after update on embeddings
				for each row execute function witness_vector_row_update()`)
			mustExec(t, db.Pool, `update embedding_queue set confirmed_failures=$1,next_attempt_at=now() where id='NOWR-2'`, retry.DeadLetterAttempts-1)
			rows, _, err := scanPending(t.Context(), deps, nil, scanStart)
			if err != nil || len(rows) != 1 {
				t.Fatalf("dead mark: %d rows, %v", len(rows), err)
			}
			written, failed := retryRows(t.Context(), deps, rows, true)
			if failed || len(written) != 1 || written[rows[0].key()] == 0 {
				t.Fatalf("dead mark: written %v, failed %t", written, failed)
			}
			var queuedDead bool
			var queuedModel string
			if err := db.Pool.QueryRow(t.Context(),
				`select dead, coalesce(dead_model, '') from embedding_queue where kind = 'issue' and id = 'NOWR-2'`).Scan(&queuedDead, &queuedModel); err != nil {
				t.Fatal(err)
			}
			if !queuedDead || queuedModel != deps.Embedder.Identity() {
				t.Fatalf("queue dead mark: dead=%t dead_model=%q, want true and %q", queuedDead, queuedModel, deps.Embedder.Identity())
			}
			const wantUpdates = 0
			var updates, targetUpdates int
			if err := db.Pool.QueryRow(t.Context(), `select count(*),
				count(*) filter (where kind = 'issue' and id = 'NOWR-2') from vector_row_updates`).Scan(&updates, &targetUpdates); err != nil {
				t.Fatal(err)
			}
			if updates != wantUpdates || targetUpdates != wantUpdates {
				t.Fatalf("dead mark wrote %d vector-row versions, %d for its item; want no vector-row write after the switch",
					updates, targetUpdates)
			}
			assertUnchanged("dead mark")
		})
	}
}

func TestTheQueuesReleaseBoundIsTwoSecondsUnlessShorter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero", timeout: 0, want: 2 * time.Second},
		{name: "above two seconds", timeout: 5 * time.Second, want: 2 * time.Second},
		{name: "below two seconds", timeout: 90 * time.Millisecond, want: 90 * time.Millisecond},
	} {
		if got := (Deps{ReleaseTimeout: row.timeout}).releaseBound(); got != row.want {
			t.Errorf("%s: Deps{ReleaseTimeout: %v}.releaseBound() = %v, want %v", row.name, row.timeout, got, row.want)
		}
	}
}
