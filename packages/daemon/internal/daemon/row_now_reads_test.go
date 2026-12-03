package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// phaseRowsRecords is records whose Phases answers rows for every issue, so a reader of an
// issue's phases rows can be handed several rows of one role, which the phases table, keyed by
// issue and role, does not hold. Every other read is the embedded store's.
type phaseRowsRecords struct {
	record.Store
	rows []record.PhaseRow
}

func (r phaseRowsRecords) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return r.rows, nil
}

// The missing pull request is told at the commit of the implementer's row now (record.PhaseRowOf),
// the row with the highest entry, and at no commit another row of the role holds, whether that
// row comes before it or after it.
func TestAMissingPullRequestIsToldAtTheImplementersRowNow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "step-3-head")
	collector := &factCollector{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{collector}, dispatchProject: "CAPTURE", log: quietLogger(),
		records: phaseRowsRecords{Store: record.NewStore(), rows: []record.PhaseRow{
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1, HandoffCommit: "step-1-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "a", StepPlace: 3, Entry: 3, HandoffCommit: "step-3-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "a", StepPlace: 2, Entry: 2, HandoffCommit: "step-2-head"},
		}}}
	// A run with no plan rows: the read judges the issue's own work on the issue's branch.
	issue := record.Issue{Key: "CAPTURE-1", Project: "CAPTURE", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1}
	w.tellMissing(context.Background(), issueRecords{issue: &issue, branch: claim.IssueBranch(issue.Key), judged: true}, nil)
	if len(collector.facts) != 1 {
		t.Fatalf("the read applied %d facts, want one: %+v", len(collector.facts), collector.facts)
	}
	if missing, ok := collector.facts[0].(intake.PullRequestMissing); !ok || missing.HandoffCommit != "step-3-head" {
		t.Fatalf("the read applied %+v, want the missing pull request told at step-3-head, the commit of the implementer's row now", collector.facts[0])
	}
}

// A conflicting head's read weighs the reviewer's row now (record.PhaseRowOf), the row with the
// highest entry, and no other row of the role: the whole answer is needed where that row reviewed
// the head, and not where only another row did.
func TestAConflictingHeadIsWeighedAgainstTheReviewersRowNow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review")
	reviewer := func(entry int64, head string) record.PhaseRow {
		return record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, StepTask: "a", StepPlace: int(entry), Entry: entry,
			HandoffRecord: "review", HandoffVersion: 1, HandoffCommit: head}
	}
	pr := record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: "conflicting"}
	for _, tc := range []struct {
		name   string
		rows   []record.PhaseRow
		needed bool
	}{
		{"the row now reviewed the head", []record.PhaseRow{reviewer(1, "earlier"), reviewer(3, "conflicting"), reviewer(2, "older")}, true},
		{"only another row reviewed the head", []record.PhaseRow{reviewer(1, "conflicting"), reviewer(3, "earlier"), reviewer(2, "conflicting")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &workflowRuntime{pool: pool, records: phaseRowsRecords{Store: record.NewStore(), rows: tc.rows}}
			needed, err := w.conflictingReviewNeedsRollup(context.Background(), pr)
			if err != nil {
				t.Fatalf("weigh the conflicting head: %v", err)
			}
			if needed != tc.needed {
				t.Fatalf("the whole answer is needed: %t, want %t", needed, tc.needed)
			}
		})
	}
}
