package store

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func retiredAtWriteMark(t *testing.T, store *Store, token claim.Token) int64 {
	t.Helper()
	var mark int64
	if err := store.Pool().QueryRow(context.Background(),
		`select retired_at_write_mark from claims where token = $1`, string(token)).Scan(&mark); err != nil {
		t.Fatalf("read the retirement mark of %s: %v", token, err)
	}
	return mark
}

func enqueueOutboxRow(t *testing.T, store *Store, issue string) int64 {
	t.Helper()
	var mark int64
	if err := store.Pool().QueryRow(context.Background(),
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"implementer","generation":4}', 0, now(), '')
		returning write_mark`, issue).Scan(&mark); err != nil {
		t.Fatalf("enqueue an outbox row of %s: %v", issue, err)
	}
	return mark
}

func TestTheRetirementMarkIsTakenWhenTheRetirementIsWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.State = supervise.StateWorking
	before := enqueueOutboxRow(t, store, c.Issue)

	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the working claim: %v", err)
	}
	if mark := retiredAtWriteMark(t, store, c.Token); mark != 0 {
		t.Fatalf("the working claim is marked at write %d, want 0: a claim that has not retired has no stop to order anything against", mark)
	}

	atTheStop := enqueueOutboxRow(t, store, c.Issue)
	if atTheStop <= before {
		t.Fatalf("the row written last is marked at write %d, want one above %d: the sequence hands its numbers out in the order the statements ask for them",
			atTheStop, before)
	}
	c.State = supervise.StateRetired
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the retired claim: %v", err)
	}
	mark := retiredAtWriteMark(t, store, c.Token)
	if mark <= atTheStop {
		t.Fatalf("the stop is marked at write %d, want one above %d, the newest write before it: every outbox write made before the retirement took its number before the retirement's own (row %d among them)",
			mark, atTheStop, before)
	}

	after := enqueueOutboxRow(t, store, c.Issue)
	if after <= mark {
		t.Fatalf("a row enqueued after the stop is marked at write %d, want one above the mark %d: both come from one sequence, which is what makes the mark a split of the outbox at the stop",
			after, mark)
	}

	c.UncertainStreak++
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the retired claim a second time: %v", err)
	}
	if again := retiredAtWriteMark(t, store, c.Token); again != mark {
		t.Fatalf("the second write of the retired claim moved the mark from write %d to write %d, want it unmoved: the stop happened once",
			mark, again)
	}

	born := tmuxClaim("legion-LEGION-209-tester")
	born.Role = claim.RoleTester
	born.State = supervise.StateRetired
	if err := store.PutClaim(ctx, born); err != nil {
		t.Fatalf("put a claim that is retired when it is first written: %v", err)
	}
	if got := retiredAtWriteMark(t, store, born.Token); got <= after {
		t.Fatalf("a claim inserted retired is marked at write %d, want one above %d, the newest write before it", got, after)
	}
}

func writeMarkSequenceAt(t *testing.T, store *Store) int64 {
	t.Helper()
	var last int64
	if err := store.Pool().QueryRow(context.Background(), `select last_value from outbox_write_mark_seq`).Scan(&last); err != nil {
		t.Fatalf("read where outbox_write_mark_seq stands: %v", err)
	}
	return last
}

func TestAGatedStoreReservesTheStopsOrderInAWriteThatReadsTheLeaderEpochFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := migratedStore(t)
	dsn := base.Pool().Config().ConnString()
	sent := &sentStatements{}
	var deposed atomic.Int32
	gated, err := OpenGated(ctx, dsn, pg.Gate{Project: testProject, Deposed: func(*pg.DeposedError) { deposed.Add(1) }}, sent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if _, err := gated.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}

	before := len(sent.statements())
	mark, err := gated.NextRetirementMark(ctx)
	if err != nil {
		t.Fatalf("reserve the stop's order on a gated store = %v, want a mark: a stop with no reserved order cannot cut an in-flight launch, and drops a start queued while it waits for the claim", err)
	}
	if at := writeMarkSequenceAt(t, base); mark <= 0 || mark != at {
		t.Fatalf("the reserved mark is %d with outbox_write_mark_seq at %d, want the sequence's own newest number", mark, at)
	}
	reserved := sent.statements()[before:]
	want := []string{"begin", "pg_advisory_xact_lock_shared(1208002", "from leader", "nextval('outbox_write_mark_seq')", "commit"}
	next := 0
	for _, sql := range reserved {
		if next < len(want) && strings.Contains(strings.ToLower(sql), want[next]) {
			next++
		}
	}
	if next != len(want) {
		t.Fatalf("the reserve sent %q; want, in this order, statements holding %q: a write takes the leader gate and reads the epoch before its body", reserved, want)
	}

	newer, err := OpenGated(ctx, dsn, pg.Gate{Project: testProject}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(newer.Close)
	if _, err := newer.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	at := writeMarkSequenceAt(t, base)
	before = len(sent.statements())
	if _, err := gated.NextRetirementMark(ctx); !errors.Is(err, pg.ErrDeposed) {
		t.Fatalf("a reserve after a newer boot took the epoch = %v, want ErrDeposed", err)
	}
	if got := writeMarkSequenceAt(t, base); got != at {
		t.Fatalf("the deposed reserve moved outbox_write_mark_seq from %d to %d, want it unmoved", at, got)
	}
	for _, sql := range sent.statements()[before:] {
		if strings.Contains(sql, "nextval") {
			t.Fatalf("the deposed reserve sent %q", sql)
		}
	}
	if n := deposed.Load(); n != 1 {
		t.Fatalf("the gated store was deposed %d times, want once", n)
	}
}
