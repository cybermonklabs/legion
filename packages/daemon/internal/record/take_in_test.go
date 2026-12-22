package record_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTakeoverReservationDoesNotHoldExecution(t *testing.T) {
	t.Parallel()
	ctx, st, records := context.Background(), migratedStore(t), record.NewStore()
	issue := issueFixture("LEGION-208")
	operation := "840d71c8-24e5-49ba-bfe0-cb361505930a"
	ack := record.TakeoverAcknowledgement{Operation: operation, Issue: issue.Key, Tree: "LEGION-209", Revision: 3, Session: "old-manager"}
	take := record.TakeIn{Operation: operation, Issue: issue.Key, Issues: []string{issue.Key}, Tree: ack.Tree,
		Kind: record.TakeInKindTakeover, State: record.TakeInPending, Revision: 3, Acknowledged: []string{ack.Session}}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Implementing)
		must(t, record.PutTakeoverAcknowledgement(ctx, tx, ack))
		other := ack
		other.Session = "another-old-manager"
		must(t, record.PutTakeoverAcknowledgement(ctx, tx, other))
		must(t, record.PutTakeoverAcknowledgement(ctx, tx, ack))
		acknowledgements, err := record.TakeoverAcknowledgements(ctx, tx, operation)
		must(t, err)
		if !reflect.DeepEqual(acknowledgements, []record.TakeoverAcknowledgement{other, ack}) {
			t.Fatalf("takeover acknowledgements = %+v, want %+v and %+v", acknowledgements, other, ack)
		}
		got, err := records.TakeIn(ctx, tx, operation)
		must(t, err)
		if got != nil {
			t.Fatalf("acknowledgements reserved a take-in: %+v", got)
		}
		pending, err := treelifecycle.TakingIn(ctx, tx, take.Issues)
		must(t, err)
		if pending != "" {
			t.Fatalf("acknowledgement reserved the issue for %q", pending)
		}

		take.Session = "new-manager"
		take.Issues = append(take.Issues, "LEGION-210")
		must(t, records.PutTakeIn(ctx, tx, take))
		got, err = records.TakeIn(ctx, tx, operation)
		must(t, err)
		if !reflect.DeepEqual(got, &take) {
			t.Fatalf("pending takeover = %+v, want %+v", got, take)
		}
		for _, key := range take.Issues {
			pending, err := treelifecycle.TakingIn(ctx, tx, []string{key})
			must(t, err)
			if pending != take.Tree {
				t.Fatalf("competing takers of %s see %q, want %q", key, pending, take.Tree)
			}
		}
		must(t, treelifecycle.CheckTakeIn(ctx, tx, issue.Key, issue.Tree))
		held, _, err := records.TakeInHolds(ctx, tx, []record.Issue{issue})
		must(t, err)
		if len(held) != 0 {
			t.Fatalf("pending takeover held execution: %v", held)
		}

		take.State = record.TakeInTaken
		take.Issues = []string{issue.Key, "LEGION-211"}
		must(t, records.SettleTakeIn(ctx, tx, take, map[string]uint64{issue.Key: issue.Generation}))
		revision, err := records.ManagementRevision(ctx, tx, issue.Key)
		must(t, err)
		if revision != 1 {
			t.Fatalf("management revision after one settled takeover = %d, want 1", revision)
		}
		for key, want := range map[string]uint64{"LEGION-210": 0, "LEGION-211": 1} {
			got, err := records.ManagementRevision(ctx, tx, key)
			must(t, err)
			if got != want {
				t.Fatalf("management revision of %s = %d, want %d from the receipt's issue set", key, got, want)
			}
		}
		inTakingTree := issue
		inTakingTree.Tree = take.Tree
		takenIn, err := records.TakenIn(ctx, tx, inTakingTree)
		must(t, err)
		if takenIn {
			t.Fatal("settled takeover made the existing execution wait for a take-in plan")
		}

		takeIn := record.TakeIn{Operation: "aef792e4-f85c-4e37-a741-1c37ddc25902", Issue: issue.Key,
			Issues: []string{issue.Key}, Tree: take.Tree, Parent: take.Tree, Session: take.Session}
		must(t, records.PutTakeIn(ctx, tx, takeIn))
		if err := treelifecycle.CheckTakeIn(ctx, tx, issue.Key, issue.Tree); err == nil {
			t.Fatal("an ordinary take-in did not hold execution")
		}
	})
}

func TestKeptParentTakeoverRetainsTheMovedIssueAndItsSessionFence(t *testing.T) {
	t.Parallel()
	ctx, st, records := t.Context(), migratedStore(t), record.NewStore()
	issue := issueFixture("LEGION-208")
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Implementing)
		first := record.Manager{Tree: "LEGION-209", Parent: "LEGION-209",
			Operation: "840d71c8-24e5-49ba-bfe0-cb361505930a", EndingSession: "old-manager"}
		second := record.Manager{Tree: "LEGION-210", Operation: "aef792e4-f85c-4e37-a741-1c37ddc25902"}
		must(t, records.PutIssueManager(ctx, tx, issue.Key, first))
		must(t, records.PutIssueManager(ctx, tx, issue.Key, second))
		got, err := records.Issue(ctx, tx, issue.Key)
		must(t, err)
		if got == nil || got.Managing != second.Tree || !got.ManagedAway {
			t.Fatalf("after a takeover keeping the moved parent, got %+v; want new manager %s outside the old tree", got, second.Tree)
		}
		ends, err := record.TakeoverSessionEnding(ctx, tx, issue.Key, "old-manager")
		must(t, err)
		if !ends {
			t.Fatal("the old session can be restarted while its end is pending")
		}
		ends, err = record.TakeoverSessionEnding(ctx, tx, issue.Key, "replacement")
		must(t, err)
		if ends {
			t.Fatal("the old session fence also blocked a replacement")
		}
	})
}
