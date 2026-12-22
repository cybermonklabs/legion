package intake

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// An issue fact of an issue the workflow records nothing of, at or below the applied sequence of
// that issue, is outdated, and ApplyFact answers that sequence for it (Result.OutdatedBy). An
// event is outdated at the sequence or below it and still reaches the handlers, marked
// (DispatchIssue.OutdatedBy), so the cues they take from it run and only the handlers that change
// the issue's state hold back. A view is outdated below the sequence, or with no sequence once any
// issue fact applied, and reaches no handler. Every other fact applies unmarked: an event past the
// sequence or with none, an event of a recorded issue, whose record's sequence fences it in each
// handler, an event of an issue no fact of which applied, and a fact of the issue that is no issue
// fact (a claim, an answer), whose sequence stands in the same log of the issue but which never
// raised the applied sequence. dispatch://INFRA-9098 R1.
//
// Each row seeds the copy's row of its own issue as blockers.Mirror writes an issue fact it applied
// at 5 (record.DispatchReading.Applied), then applies its fact through ApplyFact with a handler
// that keeps what it is handed and the mark it carries. Without the event rule in settleObserved,
// the rows of an event at 4 and at 5 hand the event unmarked and answer no OutdatedBy; with the
// shared rule's zero clause for views (a sequence of 0 is never older), the row of a view with no
// sequence hands the view on.
func TestAnIssueFactAtOrBelowTheAppliedSequenceOfItsUnrecordedIssueIsOutdated(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	event := func(key string, seq int64) DispatchIssue {
		return DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: "todo", Title: key, Rank: "A", HandedOver: true,
			ResolvedRepo: "acme/widgets"}
	}
	view := func(key string, seq int64) DispatchIssue {
		fact := event(key, seq)
		fact.Type, fact.Observed = "", true
		return fact
	}
	for _, row := range []struct {
		name string
		// fact is the fact applied; key is its issue, whose copy row stands at applied sequence 5
		// unless unseeded.
		fact               Fact
		key                string
		unseeded, recorded bool
		handed             bool
		// marked is the applied sequence the handed fact carries as outdating it
		// (DispatchIssue.OutdatedBy).
		marked, outdatedBy int64
	}{
		{name: "an event below the applied sequence", key: "LEGION-901", fact: event("LEGION-901", 4), handed: true, marked: 5, outdatedBy: 5},
		{name: "an event at the applied sequence, the applied event through a second door", key: "LEGION-902", fact: event("LEGION-902", 5),
			handed: true, marked: 5, outdatedBy: 5},
		{name: "an event past the applied sequence", key: "LEGION-903", fact: event("LEGION-903", 6), handed: true},
		{name: "an event no read gave a sequence", key: "LEGION-904", fact: event("LEGION-904", 0), handed: true},
		{name: "a view below the applied sequence", key: "LEGION-905", fact: view("LEGION-905", 4), outdatedBy: 5},
		{name: "a view at the applied sequence", key: "LEGION-906", fact: view("LEGION-906", 5), handed: true},
		{name: "a view no read gave a sequence", key: "LEGION-911", fact: view("LEGION-911", 0), outdatedBy: 5},
		{name: "an event below the applied sequence of a recorded issue", key: "LEGION-907", fact: event("LEGION-907", 4), recorded: true, handed: true},
		{name: "an event of an issue no fact of which applied", key: "LEGION-908", fact: event("LEGION-908", 1), unseeded: true, handed: true},
		{name: "a claim event below the applied sequence", key: "LEGION-909",
			fact: DispatchClaim{Key: "LEGION-909", Seq: 4, ClaimedBy: "session:00000000-0000-7000-8000-000000000001"}, handed: true},
		{name: "an answer below the applied sequence", key: "LEGION-910",
			fact: DispatchAskClosed{Key: "LEGION-910", Ask: "ask-1", Kind: record.AskQuestion, State: "answered", Mark: record.EventMark{Seq: 4}}, handed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if !row.unseeded {
					if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: row.key, Project: "LEGION", Seq: 5,
						Status: record.Carry("backlog"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil),
						Labels: record.Carry([]string{"legion"}), Rank: record.Carry("A"), Applied: true}); err != nil {
						return err
					}
				}
				if row.recorded {
					return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: row.key, Tree: row.key, Project: "LEGION", Title: row.key, Phase: phase.Admitted,
						Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "A", LastDispatchSeq: 5, Repo: "acme/widgets",
						DefaultBranch: "main", GitHubRepo: "acme/widgets"})

				}
				return nil
			}); err != nil {
				t.Fatalf("seed %s: %v", row.key, err)
			}
			var handed []Fact
			var marked int64
			recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				handed = append(handed, fact)
				if issue, ok := fact.(DispatchIssue); ok {
					marked = issue.OutdatedBy
				}
				return Result{}, nil
			})
			result, err := ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "fact-of-"+row.key, row.fact, recorder)
			if err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			if got := len(handed) == 1; got != row.handed || len(handed) > 1 {
				t.Errorf("the handler was handed %+v, want handed=%t", handed, row.handed)
			}
			if marked != row.marked {
				t.Errorf("the handler read the fact as outdated by %d, want %d", marked, row.marked)
			}
			if result.OutdatedBy != row.outdatedBy || result.Duplicate || result.Refusal != nil {
				t.Errorf("ApplyFact answered %+v, want OutdatedBy %d and neither a duplicate nor a refusal", result, row.outdatedBy)
			}
		})
	}
}

// A view of a recorded issue stands for the event it was prepared in place of, which the record's
// own sequence fences in each handler, so ApplyFact reads no applied sequence for it: with the
// copy's applied_seq column renamed away in this test's database, a read of it fails the fact, and
// the view still hands its delivered event on. A settleObserved that read the applied sequence
// before it asked whether the issue is recorded fails the fact with `column "applied_seq" does
// not exist`.
func TestAViewOfARecordedIssueReadsNoAppliedSequence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	const key = "LEGION-912"
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Admitted,
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 5, Repo: "acme/widgets",
			DefaultBranch: "main", GitHubRepo: "acme/widgets"}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table dispatch_issues rename column applied_seq to applied_seq_unread`)
		return err
	}); err != nil {
		t.Fatalf("seed %s and hide the applied sequence: %v", key, err)
	}
	event := DispatchIssue{Key: key, Seq: 6, Type: "issue.updated", Status: "todo", Title: key, Rank: "A", HandedOver: true,
		ResolvedRepo: "acme/widgets"}
	view := event
	view.Type, view.Observed, view.Delivered = "", true, &event
	var handed []Fact
	recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		handed = append(handed, fact)
		return Result{}, nil
	})
	if _, err := ApplyFact(ctx, testpg.ForProject(pool), "api", "own-write-of-"+key, view, recorder); err != nil {
		t.Fatalf("ApplyFact of the recorded issue's view: %v", err)
	}
	if len(handed) != 1 || handed[0].(DispatchIssue).Observed || handed[0].(DispatchIssue).Seq != 6 {
		t.Fatalf("the handler was handed %+v, want only the delivered event at 6", handed)
	}
}
