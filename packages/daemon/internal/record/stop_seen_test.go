package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The fence's own cases. They are at this level, and assert on the fence's **answer** rather than
// on an issue's end state, for a measured reason: `stopReached` on this tree does not call
// `ClaimStopSeen` yet, and even where it does, a second delivery of a stop whose first delivery
// already took the issue out of the workflow is refused by `record.InWorkflow` before the fence is
// reached. An end-state assertion would pass against a fence that was never consulted — which is
// the same shape as a decoder that was never registered.
const (
	stopSeenIssue = "A-1"
	stopSeenOther = "B-1"
	stopSeenBy    = "P2-7"
	stopSeenAlso  = "P3-9"
)

const stopSeenSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('A-1', 'A', 'TEST', 'a', 'implementing', 1, 'in_progress', 'A', 1),
	('B-1', 'B', 'TEST', 'b', 'implementing', 1, 'in_progress', 'B', 1)`

func stopSeenAt(n int) time.Time {
	return time.Date(2026, 12, 27, 12, 0, n, 0, time.UTC)
}

type stopFence struct {
	t  *testing.T
	tx pgx.Tx
	s  *Postgres
}

func (f stopFence) claim(issue, by string, seq int64) bool {
	f.t.Helper()
	took, err := f.s.ClaimStopSeen(f.t.Context(), f.tx, issue, by, seq, stopSeenAt(int(seq)))
	if err != nil {
		f.t.Fatalf("claim the stop of %s by %s at %d: %v", issue, by, seq, err)
	}
	return took
}

func (f stopFence) seen(issue string) map[string]StopSeen {
	f.t.Helper()
	got, err := f.s.StopsSeen(f.t.Context(), f.tx, issue)
	if err != nil {
		f.t.Fatalf("read the stops seen of %s: %v", issue, err)
	}
	return got
}

func withStopFence(t *testing.T, fn func(stopFence)) {
	t.Helper()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), stopSeenSeed); err != nil {
			t.Fatalf("seed the issues the fence keys on: %v", err)
		}
		fn(stopFence{t: t, tx: tx, s: NewStore()})
	})
}

// TestTheSameStopDeliveredTwiceIsClaimedOnce is REPLAY. The second delivery must be refused by the
// fence itself, not by whatever the first delivery happened to leave behind.
func TestTheSameStopDeliveredTwiceIsClaimedOnce(t *testing.T) {
	t.Parallel()
	withStopFence(t, func(f stopFence) {
		if !f.claim(stopSeenIssue, stopSeenBy, 14) {
			t.Fatal("the first delivery of the stop was not claimed")
		}
		if f.claim(stopSeenIssue, stopSeenBy, 14) {
			t.Fatal("the same stop delivered again was claimed a second time")
		}
		// The row is the first claim's, unchanged: a second claim that merely overwrote would
		// answer false here too if the answer alone were read.
		seen := f.seen(stopSeenIssue)
		if got, held := seen[stopSeenBy]; !held || got.BySeq != 14 || !got.At.Equal(stopSeenAt(14)) {
			t.Fatalf("after the replay the fence holds %+v for %s, want the first claim's sequence 14 and its own time", seen, stopSeenBy)
		}
		// The acceptance beside it: a newer stop of the same source is a new stop and is claimed.
		if !f.claim(stopSeenIssue, stopSeenBy, 15) {
			t.Fatal("a newer stop of the same source was refused: the refusal above cannot be told from a fence that refuses everything")
		}
	})
}

// TestAStopOlderThanOneAlreadySeenIsRefused is STALE-WAKE. It is the direction a zero `by_seq`
// would have corrupted: with zeros allowed, a second zero reads as not-newer and the stop is
// dropped. The decoder refuses the zero, and this is the real ordering it leaves behind.
func TestAStopOlderThanOneAlreadySeenIsRefused(t *testing.T) {
	t.Parallel()
	withStopFence(t, func(f stopFence) {
		if !f.claim(stopSeenIssue, stopSeenBy, 20) {
			t.Fatal("the stop at sequence 20 was not claimed")
		}
		for _, older := range []int64{1, 9, 19, 20} {
			if f.claim(stopSeenIssue, stopSeenBy, older) {
				t.Errorf("a stop of %s at sequence %d was claimed after one at 20", stopSeenBy, older)
			}
		}
		if seen := f.seen(stopSeenIssue)[stopSeenBy]; seen.BySeq != 20 {
			t.Fatalf("the fence holds sequence %d after the stale deliveries, want the newest it saw, 20", seen.BySeq)
		}
		if !f.claim(stopSeenIssue, stopSeenBy, 21) {
			t.Fatal("the stop at sequence 21 was refused: the refusals above cannot be told from a fence that refuses everything")
		}
	})
}

// TestTheFenceHoldsOnePairOfIssueAndSource is the boundary of what it claims, asserted so no
// reader takes it for "exactly once per issue". Two ancestors stopping one issue are two stops and
// both apply; one ancestor stopping two issues is two stops and both apply.
func TestTheFenceHoldsOnePairOfIssueAndSource(t *testing.T) {
	t.Parallel()
	withStopFence(t, func(f stopFence) {
		if !f.claim(stopSeenIssue, stopSeenBy, 5) {
			t.Fatal("the first source's stop was not claimed")
		}
		if !f.claim(stopSeenIssue, stopSeenAlso, 5) {
			t.Fatal("a second source's stop of the same issue was refused: the fence keys on the pair, not the issue")
		}
		if !f.claim(stopSeenOther, stopSeenBy, 5) {
			t.Fatal("the same source's stop of a second issue was refused: the fence keys on the pair, not the source")
		}
		// And each pair still fences on its own: the replay of one is refused while the other
		// stands, so the three claims above are not simply a fence that takes everything.
		if f.claim(stopSeenIssue, stopSeenBy, 5) {
			t.Fatal("the first pair's replay was claimed")
		}
		if seen := f.seen(stopSeenIssue); len(seen) != 2 {
			t.Fatalf("the stops seen of %s = %+v, want one for each source", stopSeenIssue, seen)
		}
	})
}

// TestAStopWithNoSourceSequenceIsRefusedRatherThanClaimed keeps the fence's own refusal of the
// zero beside the decoder's. Either alone would leave the other's absence unnoticed.
func TestAStopWithNoSourceSequenceIsRefusedRatherThanClaimed(t *testing.T) {
	t.Parallel()
	withStopFence(t, func(f stopFence) {
		for _, seq := range []int64{0, -1} {
			took, err := NewStore().ClaimStopSeen(t.Context(), f.tx, stopSeenIssue, stopSeenBy, seq, stopSeenAt(1))
			if err == nil || took {
				t.Errorf("a stop carrying sequence %d was answered (%t, %v), want a refusal with an error", seq, took, err)
			}
		}
		if seen := f.seen(stopSeenIssue); len(seen) != 0 {
			t.Fatalf("a refused claim left %+v behind, want nothing: a row written here would read as a stop already seen", seen)
		}
		if !f.claim(stopSeenIssue, stopSeenBy, 1) {
			t.Fatal("sequence 1 was refused: the refusals above cannot be told from a fence that refuses everything")
		}
	})
}

// TestASessionsLateTodoLeavesANewerStopInItsName: session S parks A-1 at 2, so A-1 holds itself in
// S's name. A stop notice of an ancestor's stop at 5 reaches A-1 first and raises the hold to 5 in
// the same name (daemon applyStopNotice, HoldStopSeq). S's todo at 4, delivered late, is older than
// that stop and must leave it; S's todo at 6 is the control and clears it (R35, R36).
func TestASessionsLateTodoLeavesANewerStopInItsName(t *testing.T) {
	t.Parallel()
	const session = "session:ses-s"
	withStopFence(t, func(f stopFence) {
		ctx := f.t.Context()
		if _, err := f.s.MarkStoppedBy(ctx, f.tx, []string{stopSeenIssue}, stopSeenIssue, session); err != nil {
			t.Fatalf("hold %s in %s's name: %v", stopSeenIssue, session, err)
		}
		for _, seq := range []int64{2, 5} {
			if _, err := f.s.HoldStopSeq(ctx, f.tx, stopSeenIssue, stopSeenIssue, seq); err != nil {
				t.Fatalf("raise the hold of %s to %d: %v", stopSeenIssue, seq, err)
			}
		}
		for _, tc := range []struct {
			todo  int64
			clear bool
		}{{todo: 4}, {todo: 6, clear: true}} {
			cleared, err := f.s.ResumeOwnStop(ctx, f.tx, stopSeenIssue, session, tc.todo)
			if err != nil {
				t.Fatalf("%s's todo at %d: %v", session, tc.todo, err)
			}
			if by, _, err := f.s.IssueStop(ctx, f.tx, stopSeenIssue); err != nil || (len(cleared) != 0) != tc.clear || (by == "") != tc.clear {
				t.Fatalf("%s's todo at %d against its stop raised to 5 cleared %v, leaving the stop of %q (%v); want it cleared %t",
					session, tc.todo, cleared, by, err, tc.clear)
			}
		}
	})
}
