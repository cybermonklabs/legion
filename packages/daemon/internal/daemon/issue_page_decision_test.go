package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A person's spec decision whose notice no architect of its tree takes is written on its issue
// page with one alert, as every notice its recipient cannot take is, and it is kept for the root's
// next architect start, which names it (keepIssueDecision, record.KeepParkedDecision). The kept
// decision reaches the tree's own architect, so it carries no notice for anyone else, and no
// controller notice is written (CHECK and LEGION, 2026-12-19 07:22Z, beside the owner's answer
// dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). The row run again keeps the
// decision no second time. The control is any other notice written on its issue page the same way,
// which keeps nothing.
func TestASpecDecisionNobodyInItsTreeTakesIsWrittenOnItsIssueAndKeptForTheNextStart(t *testing.T) {
	t.Parallel()
	review := record.EventMark{Seq: 7, At: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name    string
		lingers bool
	}{
		{"an operator suspended the architect of a running tree", false},
		{"an operator suspended the architect of a parked tree", true},
	} {
		for _, decision := range []record.Notice{
			{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec", Review: review, Artifact: "artifact-1"},
			{Kind: "design-changes-requested", Version: 3, Reason: "name the rollback path", Actor: "user:alice",
				Ref: "dispatch://LEGION-1/spec", Review: review, Artifact: "artifact-1"},
		} {
			t.Run(tc.name+"/"+string(decision.Kind), func(t *testing.T) {
				t.Parallel()
				r := newCoreRig(t, tc.lingers, true)
				suspendedArchitect(t, r.sup, "LEGION-1", supervise.SuspendedByOperator)
				r.listener.unhold(architectTopic(t, "LEGION-1"))
				id := r.queue("LEGION-1", decision)
				r.run()
				r.onItsIssue("LEGION-1", decision.Kind, id)
				kind, _ := record.SpecDecision(decision.Kind)
				kept := keptDecisions(t, r.pool, r.records, "LEGION-1")
				if len(kept) != 1 || kept[0].Ref != decision.Ref || kept[0].Decision != kind || kept[0].Actor != "user:alice" ||
					kept[0].Seq != review.Seq || !kept[0].At.Equal(review.At) || kept[0].Version != 3 {
					t.Fatalf("kept %#v, want the one decision kept for LEGION-1's next architect start at Dispatch's mark of its review", kept)
				}
				if relayed := parkedDecisions(t, r.pool); len(relayed) != 0 {
					t.Fatalf("parked-decision controller notices %#v, want none: no agent carries the notice", relayed)
				}
				if task := nextArchitectStartTask(t, r, "LEGION-1"); !strings.Contains(task, decision.Ref) {
					t.Fatalf("the next architect start's task %q names no %s, want the kept decision named", task, decision.Ref)
				}
				r.run()
				if again := keptDecisions(t, r.pool, r.records, "LEGION-1"); len(again) != 1 {
					t.Fatalf("kept %#v after the row ran again, want the one decision", again)
				}
			})
		}
	}
	t.Run("control: another notice written on its issue keeps nothing", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		suspendedArchitect(t, r.sup, "LEGION-1", supervise.SuspendedByOperator)
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		id := r.queue("LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
		r.run()
		r.onItsIssue("LEGION-1", "pull-request-missing", id)
		if kept := keptDecisions(t, r.pool, r.records, "LEGION-1"); len(kept) != 0 {
			t.Fatalf("kept %#v, want nothing kept for a notice that reports no person's decision", kept)
		}
	})
}

// nextArchitectStartTask is the text root's next architect start names its kept decisions in
// (workflow.ParkedDecisionTask), as admission composes it.
func nextArchitectStartTask(t *testing.T, r *coreRig, root string) string {
	t.Helper()
	var task string
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, root)
		if err != nil || issue == nil {
			return err
		}
		task, _, err = workflow.ParkedDecisionTask(ctx, tx, r.records, nil, *issue)
		return err
	}); err != nil {
		t.Fatalf("compose the next architect start's task of %s: %v", root, err)
	}
	return task
}
