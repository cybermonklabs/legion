package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A re-admitted tree's promotion of the reviewer of tester+reviewer, after the tester reported,
// starts the reviewer again at its own step: a new run of step 4 under a new entry, whose start is
// the reviewer's resume task. The task still stands at the tester's step, so the tester's run goes
// on untouched. The fault it catches is a promotion that hands the core the reviewer's start at
// step 4, which the core takes only at the place its task stands at: the reviewer's run ends and
// nothing starts it again, so it raises no entry and writes no record of what it took.
func TestPromotingAJoinedReviewerStartsItsOwnStepAgain(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	before := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer)

	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.startPromotedOn(ctx, tx, issue, claim.RoleReviewer)
	})

	if got := joinStepStarts(t, pool, root.Key); got[3] != "1 open "+headOne || !strings.HasPrefix(got[4], "2 open ") {
		t.Fatalf("the starts of the join's steps after the reviewer's promotion = %v, want the tester's first run going on and the reviewer's second run open", got)
	}
	after := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer)
	if after.Entry.Entry != before.Entry.Entry+1 || after.Ref.Place().Place != 4 {
		t.Fatalf("the reviewer's entry after its promotion = %d on %+v, want %d on step 4", after.Entry.Entry, after.Ref.Place(), before.Entry.Entry+1)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if !slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return start.ResumeTask && start.Entry == after.Entry.Entry && strings.Contains(start.Task, "Phase: reviewing.")
	}) {
		t.Fatalf("the reviewer's starts after its promotion = %+v, want a resume task of its own step, in reviewing, at entry %d", starts, after.Entry.Entry)
	}
}
