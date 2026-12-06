package record

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A parent's wait on its open children round-trips whole: the held start it keeps in
// awaiting_children (its phase, task, reason, when the wait began and the children that held it),
// and the mark that outlives the phase, when the last wait began. Leaving the phase takes the held
// start with it and keeps the outliving mark; a plain issue carries neither.
func TestStoreRoundTripsAParentsChildrenWait(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	waitedAt := time.Date(2026, 11, 14, 10, 0, 5, 0, time.UTC)

	waiting := issueFixture("LEGION-220")
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "merge the base and finish",
		Reason: "a child of it is open", Since: since, Children: []string{"LEGION-230", "LEGION-231"}}
	waiting.ChildrenWaitedAt = &waitedAt

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, waiting))
		got, err := records.Issue(ctx, tx, waiting.Key)
		must(t, err)
		if got.Phase != phase.AwaitingChildren {
			t.Fatalf("phase = %s, want awaiting_children", got.Phase)
		}
		if got.ChildrenWait == nil {
			t.Fatalf("the held start reads back nil, want it kept with the phase")
		}
		w := got.ChildrenWait
		if w.Start != phase.Implementing || w.Task != waiting.ChildrenWait.Task ||
			w.Reason != waiting.ChildrenWait.Reason || !w.Since.Equal(since) || !slices.Equal(w.Children, waiting.ChildrenWait.Children) {
			t.Fatalf("held start = %+v, want %+v", w, waiting.ChildrenWait)
		}
		if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waitedAt) {
			t.Fatalf("children waited at = %v, want %s", got.ChildrenWaitedAt, waitedAt)
		}
	})

	// A parent that returned from the wait keeps the outliving mark and carries no held start: the
	// return clears the held-start columns, the children among them.
	returned := waiting
	returned.Phase = phase.Implementing
	returned.ChildrenWait = nil
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, returned))
		got, err := records.Issue(ctx, tx, returned.Key)
		must(t, err)
		if got.ChildrenWait != nil {
			t.Fatalf("held start after the return = %+v, want nil", got.ChildrenWait)
		}
		if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waitedAt) {
			t.Fatalf("after the return children_waited_at = %v, want it to outlive the phase", got.ChildrenWaitedAt)
		}
	})

	plain := issueFixture("LEGION-221")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, plain))
		got, err := records.Issue(ctx, tx, plain.Key)
		must(t, err)
		if got.ChildrenWait != nil || got.ChildrenWaitedAt != nil {
			t.Fatalf("a plain issue = %+v, want no held start and no wait mark", got)
		}
	})
}

// A parent in awaiting_children holds none of the cap's slots, reads as not at work, and carries
// its run. The three reads are what admit's releaseSlots, blockers.waitsOf and the engine's close
// read of the phase, and the one thing that must be true of each is stated here.
func TestAwaitingChildrenHoldsNoSlotIsNotAtWorkAndCarriesItsRun(t *testing.T) {
	waiting := Issue{Key: "LEGION-231", Tree: "LEGION-230", Project: "LEGION", Phase: phase.AwaitingChildren,
		Status: "in_progress", Parent: ParentOf("LEGION-230")}
	if MainRule.PhaseKeepsSlot(phase.AwaitingChildren) {
		t.Errorf("PhaseKeepsSlot(awaiting_children) = true, want false: a parent waiting on its children holds no slot")
	}
	if KeepsSlot(waiting) {
		t.Errorf("KeepsSlot = true, want false: the phase keeps none of the cap's slots")
	}
	if AtWork(waiting, TreeGate{}) {
		t.Errorf("AtWork(awaiting_children) = true, want false: no worker of it has work in the phase")
	}
	if !waiting.CarriesRun() {
		t.Errorf("CarriesRun = false, want true: a parent in awaiting_children started a phase")
	}
}

// The words behind a held start's cause, which the wait keeps beside its reason
// (issues.children_wait_words, ChildrenWait.Words), round-trip whole: the text, its author, the time
// of the act and the count of what the bound cut off. A wait with no words reads back with none, a
// row whose column is null, as a wait an earlier release recorded has it, reads as no words, and a
// return from the wait leaves no value behind that a later read would give.
func TestStoreRoundTripsTheWordsBehindAHeldStart(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	words := &WaitWords{Text: "re-run the checks on the merged head", WordsMeta: texts.WordsMeta{By: "architect", At: since.Add(-time.Minute), Rest: 12, More: true}}

	waiting := issueFixture("LEGION-240")
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &ChildrenWait{Start: phase.Testing, Task: "test the head", Reason: "moved back to testing by the architect, while a child is open",
		Since: since, Children: []string{"LEGION-241"}, Words: words}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, waiting))
		got, err := records.Issue(ctx, tx, waiting.Key)
		must(t, err)
		if got.ChildrenWait == nil || got.ChildrenWait.Words == nil {
			t.Fatalf("the held start reads back as %+v, want the words kept with it", got.ChildrenWait)
		}
		read := got.ChildrenWait.Words
		if read.Text != words.Text || read.By != words.By || !read.At.Equal(words.At) || read.Rest != words.Rest || read.More != words.More {
			t.Fatalf("the words read back as %+v, want %+v", read, words)
		}
	})

	// A wait with no words keeps none, and a column an earlier release left null reads as none.
	unworded := waiting
	unworded.ChildrenWait = &ChildrenWait{Start: phase.Testing, Task: "test the head", Reason: "the implementer completed implementing", Since: since}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, unworded))
		got, err := records.Issue(ctx, tx, unworded.Key)
		must(t, err)
		if got.ChildrenWait == nil || got.ChildrenWait.Words != nil {
			t.Fatalf("a wait with no words reads back as %+v, want none", got.ChildrenWait)
		}
		var stored *string
		must(t, tx.QueryRow(ctx, `select children_wait_words::text from issues where key = $1`, unworded.Key).Scan(&stored))
		if stored != nil {
			t.Fatalf("children_wait_words = %q for a wait with no words, want null", *stored)
		}
	})

	// The return writes the issue with no wait, and the column goes with it.
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, waiting))
		returned := waiting
		returned.Phase, returned.ChildrenWait = phase.Testing, nil
		must(t, records.PutIssue(ctx, tx, returned))
		var stored *string
		must(t, tx.QueryRow(ctx, `select children_wait_words::text from issues where key = $1`, waiting.Key).Scan(&stored))
		if stored != nil {
			t.Fatalf("children_wait_words = %q after the return, want null", *stored)
		}
	})
}

// A wait keeps words by the one rule for no words, texts', and drops them by that rule alone: none
// at all, no text, no cut and no mark that more follows. A body Envoy's normalizer cut to an empty
// text keeps its mark that more follows, and one whose text the bound cut to nothing keeps the
// count of what it cut, each by its author at its time.
func TestWaitWordsOfDropsWordsOnlyWhereTextsRuleSaysThereAreNone(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		words *texts.Words
		want  *WaitWords
	}{
		{name: "none at all"},
		{name: "an author and a time and nothing else", words: &texts.Words{By: "user:alice", At: at}},
		{name: "a text", words: &texts.Words{Text: "rename the widget", By: "user:alice", At: at},
			want: &WaitWords{Text: "rename the widget", WordsMeta: texts.WordsMeta{By: "user:alice", At: at}}},
		{name: "no text and the mark that more follows", words: &texts.Words{By: "user:alice", At: at, More: true},
			want: &WaitWords{WordsMeta: texts.WordsMeta{By: "user:alice", At: at, More: true}}},
		{name: "no text and the count of what was cut", words: &texts.Words{By: "user:alice", At: at, Rest: 40},
			want: &WaitWords{WordsMeta: texts.WordsMeta{By: "user:alice", At: at, Rest: 40}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := WaitWordsOf(tc.words)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("WaitWordsOf(%+v) = %+v, want %+v", tc.words, got, tc.want)
			}
			if tc.words != nil && tc.words.Empty() != (got == nil) {
				t.Fatalf("texts' rule says the words %+v are empty = %t, and the wait kept %+v", tc.words, tc.words.Empty(), got)
			}
		})
	}
}
