package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// joinReportedAt is the root on its explicitly stored joined plan, standing at the join of
// tester+reviewer at steps 3 and 4 of task default (defaultAtJoin), with both steps' reports taken
// by the join (record.Store.ReportJoinedStep, as a release before the workflow core took them) and
// its pull request #42 at headTwo, merged to main where merged and open otherwise, at a merge state
// GitHub would merge from. tester and reviewer edit the two steps' phases rows as the store holds
// them. It answers the root and the engine.
func joinReportedAt(t *testing.T, merged bool, tester, reviewer func(*record.PhaseRow)) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	return joinAt(t, merged, []int{3, 4}, tester, reviewer)
}

// joinAt is joinReportedAt with the join holding the reports of the steps at reported alone.
func joinAt(t *testing.T, merged bool, reported []int, tester, reviewer func(*record.PhaseRow)) (*pgxpool.Pool, *Engine, record.Issue) {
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
			if !slices.Contains(reported, step.place) {
				continue
			}
			if err := records.ReportJoinedStep(ctx, tx, root.Key, root.Generation, defaultTask, step.place, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if got := tasksOf(t, pool, engine, root.Key)[defaultTask].JoinReported; !slices.Equal(got, reported) {
		t.Fatalf("setup: the join of %s took the reports of steps %v, want %v", root.Key, got, reported)
	}
	return pool, engine, root
}

// aNote is a maintainer's comment on #42 at headTwo: it decides nothing, and its fact settles the
// review round of the root's task as it stands (settleReview).
var aNote = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented", CommitID: headTwo, HeadSHA: headTwo,
	Author: "maintainer", AuthorCanWrite: true, Body: "a note"}

// The root stands at the join of tester+reviewer (joinReportedAt), each step's report taken: the
// tester passed at headTwo, and the reviewer completed with its verdict fail at headTwo, its row
// holding the review App's approval of headTwo, #42's head, which stands. #42 merged to main at
// headTwo, so the task's own work is on main and no review on GitHub decides its review step: its
// report alone does (INFRA-3570 spec v135, "A review round"; githubDecides). A maintainer's comment
// settles the round: the approval ends GitHub's round, which reports the reviewer's step to the
// join (settleReview, reportJoined). The join reads the reviewer's step by its report, a fail, and
// not by GitHub's approval: a fail of work already on main returns nothing, so the fail stands,
// records a defect of the issue for the reviewer at headTwo, and the join goes on to accepting as
// after a pass (joinedFailures; LEGION's ruling of 2026-12-21 11:46:41Z). The control has #42 open:
// GitHub decides the step, the reviewer's verdict is not read there (the core's verdictOf), and the
// approval passes the join to accepting, recording nothing.
//
// The fault it catches is settleJoin reading the reviewer's step by GitHub's round whatever holds
// the work, which passes a step of work on main on GitHub's approval and drops its report's fail.
func TestAJoinOfWorkOnMainReadsTheReviewersReportNotGitHubsRound(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "#42 merged to main"
		if !merged {
			name = "control: #42 open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := joinReportedAt(t, merged,
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "test-1", 1, "pass", "tested"
					row.CompletedAt = stepClock
				},
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "review-1", 1, "fail", "the widget is wrong"
					row.CompletedAt = stepClock
					row.Decision = &record.ReviewDecision{State: "approved", Head: headTwo}
				})
			run := taskRoleRun(t, pool, engine, root.Key, defaultTask, claim.RoleReviewer)
			applyRefusingNothing(t, pool, engine, aNote)
			got := issuePhase(t, pool)
			if !merged {
				if got != phase.Accepting {
					t.Fatalf("with #42 open, after the comment the issue is in %s, want accepting: GitHub decides the step and its approval passes the join", got)
				}
				wantDefects(t, pool, root.Key)
				return
			}
			if got != phase.Accepting {
				t.Fatalf("with #42 merged to main, after the comment the issue is in %s, want accepting: the reviewer's report, a fail of work on main, "+
					"decides its step, returns nothing and goes on", got)
			}
			source := "record review-1"
			if run.Entry.Entry == 0 {
				source += ", no run of the step was open"
			}
			wantDefects(t, pool, root.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: headTwo,
				text: fmt.Sprintf("Step 4 (reviewer) of task default of %s failed task default, whose work is already on main, so no return can take it back. "+
					"Its report (%s): the widget is wrong", root.Key, source)})
		})
	}
}
