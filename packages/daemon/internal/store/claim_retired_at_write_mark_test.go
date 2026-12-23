package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
