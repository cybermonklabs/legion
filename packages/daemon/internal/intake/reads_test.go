package intake

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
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

type needingHandler struct {
	keys     []record.LaunchKey
	always   bool
	attempts int
	reads    [][]record.LaunchKey
}

type neededMark struct{}

func (h *needingHandler) read(ctx context.Context, keys []record.LaunchKey) context.Context {
	h.reads = append(h.reads, keys)
	return context.WithValue(ctx, neededMark{}, true)
}

func (h *needingHandler) Apply(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
	h.attempts++
	if read, _ := ctx.Value(neededMark{}).(bool); !read || h.always {
		return Result{}, NeedReads(h.keys, h.read)
	}
	return Result{}, nil
}

func TestAnAttemptThatNeedsReadsReadsThemAndRunsAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	keys := []record.LaunchKey{{Claim: "legion-legion-legion-208-architect", Generation: 2}}
	fact := DispatchConsumerPosition{AckFloorStream: 1}
	t.Run("a fact reads the keys its attempt names and runs it again", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t))
		handler := &needingHandler{keys: keys}
		if _, err := ApplyFact(ctx, pool, "test", "needs-reads", fact, handler); err != nil {
			t.Fatalf("ApplyFact of a fact whose first attempt needs reads: %v", err)
		}
		if handler.attempts != 2 || !reflect.DeepEqual(handler.reads, [][]record.LaunchKey{keys}) {
			t.Fatalf("the fact ran %d attempts and read %v, want 2 attempts and one read of %v", handler.attempts, handler.reads, keys)
		}
	})
	t.Run("a fact applied on ReadFirst's context reads them too", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t))
		reader, handler := &carryingReader{}, &needingHandler{keys: keys}
		read := ReadFirst(ctx, pool, fact, reader, handler)
		if _, err := ApplyFact(read, pool, "test", "read-first-needs-reads", fact, reader, handler); err != nil {
			t.Fatalf("ApplyFact on ReadFirst's context of a fact whose first attempt needs reads: %v", err)
		}
		if reader.reads != 1 || handler.attempts != 2 || !reflect.DeepEqual(handler.reads, [][]record.LaunchKey{keys}) {
			t.Fatalf("the fact ran ReadFact %d times, %d attempts and read %v, want ReadFirst's one ReadFact, 2 attempts and one read of %v",
				reader.reads, handler.attempts, handler.reads, keys)
		}
	})
	t.Run("a key already read is not read again", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t))
		handler := &needingHandler{keys: keys, always: true}
		_, err := ApplyFact(ctx, pool, "test", "needs-reads-again", fact, handler)
		var needed *ReadsNeeded
		if !errors.As(err, &needed) || !reflect.DeepEqual(needed.Keys, keys) {
			t.Fatalf("ApplyFact of a fact that needs a key it read already = %v, want its ReadsNeeded of %v", err, keys)
		}
		if handler.attempts != 2 || len(handler.reads) != 1 {
			t.Fatalf("the fact ran %d attempts and read %v, want 2 attempts and one read", handler.attempts, handler.reads)
		}
	})
	t.Run("a fact inside an open transaction reads nothing and returns it", func(t *testing.T) {
		t.Parallel()
		pool := testpg.ForProject(migratedPool(t))
		handler := &needingHandler{keys: keys}
		err := store.TransactScoped(ctx, pool, "the open transaction", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
			_, err := ApplyFact(ctx, pool, "test", "joined-needs-reads", fact, handler)
			return err
		})
		var needed *ReadsNeeded
		if !errors.As(err, &needed) {
			t.Fatalf("a joined fact whose attempt needs reads = %v, want its ReadsNeeded returned to the open transaction", err)
		}
		if handler.attempts != 1 || len(handler.reads) != 0 {
			t.Fatalf("the joined fact ran %d attempts and read %v, want one attempt and no read", handler.attempts, handler.reads)
		}
	})
}
