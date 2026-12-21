package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// storedJoinAt is the root on its explicitly stored joined plan, standing at the group of
// tester+reviewer at steps 3 and 4 of task default (defaultAtJoin), with both steps' reports taken
// by the group as a release before the workflow core wrote them (record.Store.ReportJoinedStep),
// and its pull request #42 at headTwo, merged to main where merged and open otherwise, at a merge
// state GitHub would merge from. tester and reviewer edit the two steps' phases rows as the store
// holds them.
func storedJoinAt(t *testing.T, merged bool, tester, reviewer func(*record.PhaseRow)) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root, _ := defaultAtJoin(t, pool, engine)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch(root.Key),
		Base: "main", HeadSHA: headTwo, Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
	if merged {
		pr.State, pr.MergeSHA = record.PullRequestMerged, "merge"
	}
	seedPR(t, pool, pr)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		rows, err := records.Phases(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		for _, step := range []struct {
			role  claim.Role
			place int
			edit  func(*record.PhaseRow)
		}{{claim.RoleTester, 3, tester}, {claim.RoleReviewer, 4, reviewer}} {
			row, _ := record.StepRowOf(rows, step.role, defaultTask, step.place)
			row.Issue, row.Role, row.StepTask, row.StepPlace = root.Key, step.role, defaultTask, step.place
			step.edit(&row)
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
			if err := records.ReportJoinedStep(ctx, tx, root.Key, root.Generation, defaultTask, step.place, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if reported := tasksOf(t, pool, engine, root.Key)[defaultTask].JoinReported; !slices.Equal(reported, []int{3, 4}) {
		t.Fatalf("setup: the group of %s took the reports of steps %v, want both, 3 and 4", root.Key, reported)
	}
	return pool, engine, root
}

// aComment is a maintainer's comment on #42 at headTwo: it decides nothing, and its fact settles
// the review round of the root's task as it stands (settleReview).
var aComment = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented", CommitID: headTwo, HeadSHA: headTwo,
	Author: "maintainer", AuthorCanWrite: true, Body: "a note"}

// latestEntry is the entry the latest start of role key's outbox holds names, 0 for none: a start
// replaces a pending start of the same plan task (record.SuperviseRequest.PlanTask), so a start
// again is read by its entry, not by the count of rows.
func latestEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) int64 {
	t.Helper()
	starts := roleStartsOf(t, pool, key, role)
	if len(starts) == 0 {
		return 0
	}
	return starts[len(starts)-1].Entry
}

// The root stands at the group of tester+reviewer (storedJoinAt), each step's report taken: the
// tester passed at headTwo, and the reviewer completed with its verdict pass at headTwo, its row
// holding the review App's approval of headOne, which a push to headTwo set aside. A maintainer's
// comment settles the round.
//
// With #42 open, GitHub decides the review step: the approval of another head than #42's no longer
// ends the round, so the workflow core takes the reviewer's report back and starts it again, at its
// next entry, on headTwo, the task standing at the group in testing (the core's rerunMembers).
//
// With #42 merged to main at headTwo, the task's own work is on main, so no review on GitHub decides
// its review step: the reviewer's completed report alone does (INFRA-3570 spec, "A review round").
// The group reads the reviewer's pass at headTwo, the head its completion reported, and moves on to
// accepting, starting no reviewer again.
//
// The faults it catches: the group of work on main read by GitHub's round, which restarts a
// reviewer of work on main on a set-aside approval and holds the group on a round GitHub no longer
// decides; and a restart that owes the next entry while the start opens the run at the old one
// ("the core owes entry 2, and the engine's start left that place's run at entry 1").
func TestAStaleApprovalRestartsAJoinedReviewerUnlessItsWorkIsOnMain(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "#42 merged to main"
		if !merged {
			name = "control: #42 open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := storedJoinAt(t, merged,
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "test-1", 1, "pass", "tested"
					row.CompletedAt = stepClock
				},
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "review-1", 1, "pass", "reviewed"
					row.CompletedAt = stepClock
					row.Decision = &record.ReviewDecision{State: "approved", Head: headOne}
				})
			before := latestEntry(t, pool, root.Key, claim.RoleReviewer)
			applyRefusingNothing(t, pool, engine, aComment)
			got, after := issuePhase(t, pool), latestEntry(t, pool, root.Key, claim.RoleReviewer)
			reported := tasksOf(t, pool, engine, root.Key)[defaultTask].JoinReported
			if !merged {
				if got != phase.Testing || after != before+1 || slices.Contains(reported, 4) {
					t.Fatalf("with #42 open, after the comment the issue is in %s, the reviewer's latest start names entry %d (before %d), the group holds the reports of %v; "+
						"want the group in testing, the reviewer started again at entry %d, its report taken back: GitHub decides the step", got, after, before, reported, before+1)
				}
				return
			}
			if got != phase.Accepting || after != before {
				t.Fatalf("with #42 merged to main, after the comment the issue is in %s and the reviewer's latest start names entry %d (before %d), the group holding the "+
					"reports of %v; want accepting and no start: the reviewer's report at headTwo decides its step, not GitHub's round", got, after, before, reported)
			}
		})
	}
}
