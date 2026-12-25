package intake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type probeHandler struct {
	probe   func(ctx context.Context) (bool, error)
	inApply bool
	read    []probed
	applied []probed
}

type probed struct {
	got bool
	err error
}

func (h *probeHandler) ReadFact(ctx context.Context, _ store.TxPool, _ Fact) context.Context {
	got, err := h.probe(ctx)
	h.read = append(h.read, probed{got: got, err: err})
	return ctx
}

func (h *probeHandler) Apply(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
	if h.inApply {
		got, err := h.probe(ctx)
		h.applied = append(h.applied, probed{got: got, err: err})
	}
	return Result{}, nil
}

func tryFactLock(ctx context.Context, raw *pgxpool.Pool) (bool, error) {
	conn, err := raw.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, "select pg_try_advisory_lock(hashtext('legion.apply_fact'))").Scan(&got); err != nil {
		return false, err
	}
	if got {
		if _, err := conn.Exec(ctx, "select pg_advisory_unlock(hashtext('legion.apply_fact'))"); err != nil {
			return true, err
		}
	}
	return got, nil
}

const turnGuard = 500 * time.Millisecond

func applyProbing(t *testing.T, pool store.TxPool, eventID string, probe func(ctx context.Context) (bool, error), inApply bool) *probeHandler {
	t.Helper()
	handler := &probeHandler{probe: probe, inApply: inApply}
	if _, err := ApplyFact(context.Background(), pool, "test", eventID, DispatchConsumerPosition{AckFloorStream: 1}, handler); err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	return handler
}

func TestApplyFactReadsBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("the fact lock", func(t *testing.T) {
		t.Parallel()
		raw := migratedPool(t)
		pool := testpg.ForProject(raw)
		lock := func(ctx context.Context) (bool, error) { return tryFactLock(ctx, raw) }
		handler := applyProbing(t, pool, "lock-in-read", lock, false)
		if len(handler.read) != 1 {
			t.Fatalf("ApplyFact ran ReadFact %d times, want once, before the fact's transaction", len(handler.read))
		}
		if got := handler.read[0]; !got.got || got.err != nil {
			t.Fatalf("inside ReadFact another connection got the fact lock %t (%v), want true: the read ran under the fact lock", got.got, got.err)
		}
		t.Run("control: the same probe inside the transaction", func(t *testing.T) {
			handler := applyProbing(t, pool, "lock-in-apply", lock, true)
			if len(handler.applied) != 1 || handler.applied[0].err != nil || handler.applied[0].got {
				t.Fatalf("inside the fact's transaction the probe got %+v, want one run that did not get the fact lock", handler.applied)
			}
		})
	})
	t.Run("the pool's turn", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t)).(*store.Pool)
		takeTurn := func(ctx context.Context) (bool, error) {
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnGuard)
			defer cancel()
			release, err := pool.FactGate(bounded, true)
			if err != nil {
				return false, err
			}
			release()
			return true, nil
		}
		handler := applyProbing(t, pool, "turn-in-read", takeTurn, false)
		if len(handler.read) != 1 {
			t.Fatalf("ApplyFact ran ReadFact %d times, want once, before the fact took its pool's turn", len(handler.read))
		}
		if got := handler.read[0]; !got.got || got.err != nil {
			t.Fatalf("inside ReadFact the pool's turn was taken %t (%v), want true: the read ran while the fact held the turn", got.got, got.err)
		}
		t.Run("control: the same probe inside the transaction", func(t *testing.T) {
			handler := applyProbing(t, pool, "turn-in-apply", takeTurn, true)
			if len(handler.applied) != 1 || handler.applied[0].got || !errors.Is(handler.applied[0].err, context.DeadlineExceeded) {
				t.Fatalf("inside the fact's transaction the probe got %+v, want one run that waited out its guard of %s for the turn", handler.applied, turnGuard)
			}
		})
	})
	t.Run("a fact inside an open transaction reads nothing", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t))
		handler := &probeHandler{probe: func(context.Context) (bool, error) { return true, nil }}
		if err := store.TransactScoped(ctx, pool, "the open transaction", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
			_, err := ApplyFact(ctx, pool, "test", "joined", DispatchConsumerPosition{AckFloorStream: 1}, handler)
			return err
		}); err != nil {
			t.Fatalf("ApplyFact inside an open transaction: %v", err)
		}
		if len(handler.read) != 0 {
			t.Fatalf("ApplyFact inside an open transaction ran ReadFact %d times, want none: a read there runs inside that transaction", len(handler.read))
		}
	})
	t.Run("applies on what ReadFirst read read nothing again", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t))
		handler := &carryingReader{}
		fact := DispatchConsumerPosition{AckFloorStream: 1}
		read := ReadFirst(ctx, pool, fact, handler)
		for _, id := range []string{"read-first-1", "read-first-2"} {
			if _, err := ApplyFact(read, pool, "test", id, fact, handler); err != nil {
				t.Fatalf("ApplyFact %s: %v", id, err)
			}
		}
		if handler.reads != 1 || handler.sawRead != 2 {
			t.Fatalf("two applies on ReadFirst's context ran ReadFact %d times and saw its read %d times, want 1 and 2", handler.reads, handler.sawRead)
		}
		t.Run("control: two applies on a plain context read twice", func(t *testing.T) {
			plain := &carryingReader{}
			for _, id := range []string{"plain-1", "plain-2"} {
				if _, err := ApplyFact(ctx, pool, "test", id, fact, plain); err != nil {
					t.Fatalf("ApplyFact %s: %v", id, err)
				}
			}
			if plain.reads != 2 || plain.sawRead != 2 {
				t.Fatalf("two applies on a plain context ran ReadFact %d times and saw a read %d times, want 2 and 2", plain.reads, plain.sawRead)
			}
		})
	})
}

type carryingReader struct {
	reads, sawRead int
}

type readMark struct{}

func (h *carryingReader) ReadFact(ctx context.Context, _ store.TxPool, _ Fact) context.Context {
	h.reads++
	return context.WithValue(ctx, readMark{}, true)
}

func (h *carryingReader) Apply(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
	if marked, _ := ctx.Value(readMark{}).(bool); marked {
		h.sawRead++
	}
	return Result{}, nil
}

type readingSettlement struct {
	Handler
	read func() SettlementRead
}

func (s readingSettlement) ReadFromSettlement(context.Context) SettlementRead {
	return s.read()
}

func TestApplyFactReadsADependencyAfterRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	raw := migratedPool(t)
	pool := testpg.ForProject(raw).(*store.Pool)
	createWrites(t, raw)
	const eventID = "reads-after-rollback"
	fact := DispatchConsumerPosition{AckFloorStream: 1}
	var applies, reads, committed, stopped int
	var began time.Time
	handler := readingSettlement{Handler: handlerFunc(func(ctx context.Context, tx pgx.Tx, f Fact) (Result, error) {
		applies++
		if _, err := writeHandler("effect", nil).Apply(ctx, tx, f); err != nil {
			return Result{}, err
		}
		pg.OnCommit(ctx, func() { committed++ })
		if got, err := tryFactLock(ctx, raw); got || err != nil {
			t.Fatalf("probe inside the handler got the advisory lock %t (%v), want it held", got, err)
		}
		return Result{}, nil
	}), read: func() SettlementRead {
		if reads != 0 {
			return nil
		}
		return func(ctx context.Context, _ store.TxPool) (context.Context, func()) {
			t.Logf("first fact attempt through rollback and gate release, before reading the dependency: %s", time.Since(began))
			reads++
			if applies != 1 || committed != 0 || writeCount(t, raw) != 0 {
				t.Fatalf("before the dependency read: %d applies, %d commit hooks, %d visible writes; want 1, 0, 0",
					applies, committed, writeCount(t, raw))
			}
			marks, err := Applied(ctx, pool, "test", []string{eventID})
			if err != nil || marks[eventID] {
				t.Fatalf("before the dependency read, processed mark = %t (%v), want absent", marks[eventID], err)
			}
			if pg.CommitScoped(ctx) {
				t.Fatal("the dependency read ran in a transaction")
			}
			if got, err := tryFactLock(ctx, raw); !got || err != nil {
				t.Fatalf("the dependency read got the advisory lock %t (%v), want it released", got, err)
			}
			bounded, cancel := context.WithTimeout(ctx, turnGuard)
			defer cancel()
			release, err := pool.FactGate(bounded, true)
			if err != nil {
				t.Fatalf("the dependency read could not take the pool's fact gate: %v", err)
			}
			release()
			return ctx, func() {
				stopped++
				if applies != 2 || committed != 1 {
					t.Fatalf("the read window stopped after %d applies and %d commits, want after replay and commit", applies, committed)
				}
			}
		}
	}}
	began = time.Now()
	failure := errors.New("a later handler failed")
	if _, err := ApplyFact(ctx, pool, "test", eventID, fact, handler, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		return Result{}, failure
	})); !errors.Is(err, failure) || applies != 1 || reads != 0 || committed != 0 || writeCount(t, raw) != 0 {
		t.Fatalf("failed fact = %v, %d applies, %d dependency reads, %d commit hooks, %d writes; want the handler's error and 1, 0, 0, 0",
			err, applies, reads, committed, writeCount(t, raw))
	}
	applies = 0
	began = time.Now()
	if result, err := ApplyFact(ctx, pool, "test", eventID, fact, handler); err != nil || result.Duplicate {
		t.Fatalf("apply with the dependency: duplicate %t, error %v", result.Duplicate, err)
	}
	if result, err := ApplyFact(ctx, pool, "test", eventID, fact, handler); err != nil || !result.Duplicate {
		t.Fatalf("apply the duplicate: duplicate %t, error %v", result.Duplicate, err)
	}
	if applies != 2 || reads != 1 || committed != 1 || writeCount(t, raw) != 1 {
		t.Fatalf("after apply and duplicate: %d applies, %d dependency reads, %d commit hooks, %d writes; want 2, 1, 1, 1",
			applies, reads, committed, writeCount(t, raw))
	}
	if stopped != 1 {
		t.Fatalf("the read window closed %d times, want one", stopped)
	}
}

func TestAKeptReviewCanRequestTheOuterFactsRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	raw := migratedPool(t)
	pool := testpg.ForProject(raw)
	const repo, number = "sjawhar/legion", 42
	at := time.Now().UTC()
	review := PullRequestReview{Repo: repo, Number: number, ID: 73, State: "approved", CommitID: "head-captured"}
	delivered := WithStreamPositionForTests(ctx, "LEGION", StreamPoint{Created: at, Seq: 1}, at)
	if _, err := ApplyFact(delivered, pool, "github", "review-before-recording", review); err != nil {
		t.Fatalf("keep the review: %v", err)
	}
	recordPullRequest(t, raw, "LEGION-208", number)
	createWrites(t, raw)
	var replayed, reads int
	handler := readingSettlement{Handler: handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		switch f := fact.(type) {
		case PullRequestOpened:
			return Result{}, NoteRecorded(ctx, tx, []string{f.Repo}, f.Number)
		case PullRequestReview:
			if f.ID != review.ID {
				t.Fatalf("replayed review %d, want %d", f.ID, review.ID)
			}
			replayed++
			return writeHandler("approved review", nil).Apply(ctx, tx, f)
		}
		return Result{}, nil
	}), read: func() SettlementRead {
		if replayed == 0 || reads != 0 {
			return nil
		}
		return func(ctx context.Context, _ store.TxPool) (context.Context, func()) {
			reads++
			if pg.CommitScoped(ctx) || writeCount(t, raw) != 0 {
				t.Fatal("the kept review's first attempt had not rolled back before its read")
			}
			return ctx, nil
		}
	}}
	opened := PullRequestOpened{Repo: repo, Number: number, HeadSHA: review.CommitID}
	if _, err := ApplyFact(ctx, pool, "github", "recording", opened, handler); err != nil {
		t.Fatalf("apply the recording and its kept review: %v", err)
	}
	if replayed != 2 || reads != 1 || writeCount(t, raw) != 1 {
		t.Fatalf("the kept review ran %d times, took %d reads and committed %d effects, want 2, 1, 1", replayed, reads, writeCount(t, raw))
	}
}
