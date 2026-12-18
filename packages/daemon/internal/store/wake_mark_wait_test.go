package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// markWhileAWriteHolds runs mark while write, run in a transaction of its own, holds every lock it
// took: it waits until mark's own connection waits on the write's (pg_blocking_pids), then commits
// write, and answers mark's error. mark runs on a pool of one connection over config, st's own
// pool's where config is nil, so the connection its statements wait on is the one the wait reads.
// what names mark in the waits' failures. A write that fails, or that ends before it holds its
// locks, fails the test.
func markWhileAWriteHolds(t *testing.T, st *Store, what string, config *pgxpool.Config, write func(context.Context, pgx.Tx) error, mark func(*Pool) error) error {
	t.Helper()
	ctx := testwait.Context(t)
	if config == nil {
		config = st.Pool().Config()
	}
	config = config.Copy()
	config.MaxConns, config.MinConns = 1, 0
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the pool of one connection %s runs on: %v", what, err)
	}
	t.Cleanup(raw.Close)
	var marking int32
	if err := raw.QueryRow(ctx, `select pg_backend_pid()`).Scan(&marking); err != nil {
		t.Fatalf("read the backend of %s's connection: %v", what, err)
	}

	backends := make(chan int32, 1)
	release := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		ended <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var backend int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
				return err
			}
			if err := write(ctx, tx); err != nil {
				return err
			}
			backends <- backend
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var holding int32
	select {
	case holding = <-backends:
	case err := <-ended:
		t.Fatalf("the held write ended before it held its locks: %v", err)
	}
	marked := make(chan error, 1)
	go func() { marked <- mark(NewPool(raw)) }()
	testwait.Eventually(t, what+" to wait on the held write", func() bool {
		var waiting bool
		err := st.Pool().QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1::int))`, marking, holding).Scan(&waiting)
		return err == nil && waiting
	})
	close(release)
	if err := testwait.Receive(t, "the held write's commit", ended); err != nil {
		t.Fatalf("commit the held write: %v", err)
	}
	return testwait.Receive(t, what+"'s answer", marked)
}

// A message mark answers the mark that stands once its update has ended, read after that update
// (MarkClaimMessageTx), never the claim as it stood when the update began. Here the claim holds a
// standing mark, and the machine's write that retires the claim holds the claim's row while a mark
// at an earlier time, which would replace the standing one, waits on it. The retirement clears the
// mark, and the waiting update, which reads the row again once the retirement commits, writes
// nothing to a retired claim. The mark then answers none, as the claim holds none. Its caller tells
// the claim's machine the mark it answers (supervise.MessageMarked), and a retired claim told the
// cleared mark would put its next run's first wake in the message queue. A read in the update's
// own statement would answer the cleared mark, since it reads the rows as they stood when the
// statement began, before the retirement committed.
func TestAMessageMarkThatWaitsOnTheClaimsRetirementAnswersNoMark(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	turn := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	c.LastTurnStart = turn
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	standing := turn.Add(2 * time.Minute)
	if got, err := MarkClaimMessage(ctx, st.Pool(), c.Token, standing); err != nil || !got.Equal(standing) {
		t.Fatalf("the first mark answers %s, %v; want the mark it wrote, %s", got, err, standing)
	}

	// The state an earlier release stored for a retired claim, which the claims table still admits
	// and which the mark's statement still names (MarkClaimMessageTx); no claim of this release takes
	// it.
	retired := supervise.ClaimState("retired")
	c.State = retired
	var mark time.Time
	err := markWhileAWriteHolds(t, st, "the earlier mark", nil, func(ctx context.Context, tx pgx.Tx) error {
		return st.PutClaimTx(ctx, tx, c)
	}, func(pool *Pool) error {
		var err error
		mark, err = MarkClaimMessage(ctx, pool, c.Token, turn.Add(time.Minute))
		return err
	})
	if err != nil || !mark.IsZero() {
		t.Fatalf("the mark that waited on the retirement answers %s, %v; want no mark: the claim retired, and a retired claim holds none",
			mark, err)
	}
	claims, err := everyStoredClaim(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if got := claims[0]; got.State != retired || !got.MessageMarkAt.IsZero() {
		t.Fatalf("the claim is %s holding mark %s; want it retired holding none", got.State, got.MessageMarkAt)
	}
}

// A sign-off mark answers the mark the claim holds once its update has ended, read after that
// update (markClaimSignOffTx). Here the claim holds the mark of start row 45, and the mark of row 47
// holds the claim's row while the mark of row 46 waits on it. Once row 47's mark commits, row 46's
// update reads the row again, finds a newer row's mark and writes nothing, and answers row 47's
// mark, the one the claim holds. A read in the update's own statement would answer row 45's mark,
// which the claim no longer holds.
func TestASignOffMarkThatWaitsOnANewerMarkAnswersTheNewerMark(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-merger")
	c.Role = claim.RoleMerger
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	if got, err := MarkClaimSignOff(ctx, st.Pool(), c.Token, 45, at, 145); err != nil || got.Row != 45 {
		t.Fatalf("the mark of row 45 answers %+v, %v; want the mark it wrote", got, err)
	}

	newerAt := at.Add(2 * time.Minute)
	var mark supervise.SignOffMarked
	err := markWhileAWriteHolds(t, st, "the mark of row 46", nil, func(ctx context.Context, tx pgx.Tx) error {
		_, err := markClaimSignOffTx(ctx, tx, c.Token, 47, newerAt, 147)
		return err
	}, func(pool *Pool) error {
		var err error
		mark, err = MarkClaimSignOff(ctx, pool, c.Token, 46, at.Add(time.Minute), 146)
		return err
	})
	if err != nil || mark.Claim != c.Token || mark.Row != 47 || !mark.At.Equal(newerAt) || mark.Entry != 147 {
		t.Fatalf("the mark of row 46 that waited on row 47's answers %+v, %v; want the mark the claim holds, row 47's at %s of entry 147",
			mark, err, newerAt)
	}
}

// MarkClaimMessage and MarkClaimSignOff each run their update and its read in a transaction that
// names read committed, whatever level the database gives a transaction that names none
// (default_transaction_isolation): at repeatable read an update that waited on another
// transaction's write of the claim fails to serialize once that write commits. Here every
// transaction that names no level runs at repeatable read, and each mark waits on a machine's write
// of its claim, which then commits: each mark writes, and answers the mark it wrote.
func TestAMarkOfAClaimRunsAtReadCommittedWhateverTheDatabasesDefault(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	repeatable := st.Pool().Config()
	repeatable.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

	// aMachinesWriteOf stores c and answers a machine's write of it that changes its row: the write
	// each mark waits on.
	aMachinesWriteOf := func(c supervise.Claim) func(context.Context, pgx.Tx) error {
		t.Helper()
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		c.LastTurnStart = at.Add(-time.Hour)
		return func(ctx context.Context, tx pgx.Tx) error { return st.PutClaimTx(ctx, tx, c) }
	}
	// atRepeatableRead answers an error where pool's transactions do not default to repeatable
	// read, which would leave this test proving nothing.
	atRepeatableRead := func(pool *Pool) error {
		var level string
		if err := pool.QueryRow(ctx, `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
			return fmt.Errorf("the pool's transactions run at %q, %v; want repeatable read, or this test proves nothing", level, err)
		}
		return nil
	}

	worker := tmuxClaim("legion-LEGION-209-implementer")
	var message time.Time
	if err := markWhileAWriteHolds(t, st, "the message mark", repeatable, aMachinesWriteOf(worker), func(pool *Pool) error {
		if err := atRepeatableRead(pool); err != nil {
			return err
		}
		var err error
		message, err = MarkClaimMessage(ctx, pool, worker.Token, at)
		return err
	}); err != nil || !message.Equal(at) {
		t.Fatalf("the message mark answers %s, %v; want the mark it wrote, %s", message, err, at)
	}

	merger := tmuxClaim("legion-LEGION-209-merger")
	merger.Role = claim.RoleMerger
	var signOff supervise.SignOffMarked
	if err := markWhileAWriteHolds(t, st, "the sign-off mark", repeatable, aMachinesWriteOf(merger), func(pool *Pool) error {
		if err := atRepeatableRead(pool); err != nil {
			return err
		}
		var err error
		signOff, err = MarkClaimSignOff(ctx, pool, merger.Token, 41, at, 141)
		return err
	}); err != nil || signOff.Row != 41 || !signOff.At.Equal(at) || signOff.Entry != 141 {
		t.Fatalf("the sign-off mark answers %+v, %v; want the mark it wrote, row 41 at %s of entry 141", signOff, err, at)
	}
}
