package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The root stands at the join of tester+reviewer (joinReportedAt), each step's report taken: the
// tester failed task default at headTwo, its report "the widget breaks", and the reviewer completed
// with its verdict pass at headTwo, its row holding the review App's approval of headTwo. #42 merged
// to main at headTwo, so the task's own work is on main. A fail of a step that attests, a tester's
// included, of work already on main returns nothing: the fail stands, records a defect of the issue
// under its failure key, and the join goes on as after a pass (LEGION's ruling of 2026-12-21
// 11:46:41Z; spec v135, "Work on main"; the workflow core's recordMergedDefects and goesOnFailed). A
// maintainer's comment settles the round, the approval reports the reviewer's step, and the join
// settles: the issue moves to accepting; one defect of the issue is recorded for the tester at
// headTwo, in the core's words (mergedDefectWords), under the core's failure key of task default's
// work on main (failureKey: issue:generation:task:its pull request:its head on main), tied to the
// tester's report; the owning architect is told; and the tester is told once, in the core's words
// (failStandsOnMainWords), under the core's told record (tellFailStands). The control has #42 open:
// the work is not on main, and the tester's fail returns the join to implementing, recording nothing.
//
// The fault it catches is a join whose fail of work on main returns that work (returnJoin), which
// no return can take back, and records no defect of it.
func TestAFailAtAJoinOfWorkOnMainGoesOnAndRecordsItsDefect(t *testing.T) {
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
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "test-1", 1, "fail", "the widget breaks"
					row.CompletedAt, row.HandoffKey = stepClock, "tester-report-1"
					// The report's claim, the tester's step's agent, as the completion writes it.
					row.Claim = agentClaim(t, "LEGION-208", "tester")
				},
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "review-1", 1, "pass", "reviewed"
					row.CompletedAt = stepClock
					row.Decision = &record.ReviewDecision{State: "approved", Head: headTwo}
				})
			// The tester's run at the join, read where the task stands before the join settles.
			run := taskRoleRun(t, pool, engine, root.Key, defaultTask, claim.RoleTester)
			applyRefusingNothing(t, pool, engine, aNote)
			got := issuePhase(t, pool)
			if !merged {
				if got != phase.Implementing {
					t.Fatalf("with #42 open, after the comment the issue is in %s, want implementing: the tester's fail of work not on main returns the join", got)
				}
				wantDefects(t, pool, root.Key)
				return
			}
			if got != phase.Accepting {
				t.Fatalf("with #42 merged to main, after the comment the issue is in %s, want accepting: the tester's fail of work on main returns nothing", got)
			}
			var tester record.PhaseRow
			seedRecord(t, pool, func(tx pgx.Tx) error {
				rows, err := record.NewStore().Phases(t.Context(), tx, root.Key)
				tester, _ = record.StepRowOf(rows, claim.RoleTester, defaultTask, 3)
				return err
			})
			source := "record test-1"
			if run.Entry.Entry == 0 {
				source += ", no run of the step was open"
			}
			text := fmt.Sprintf("Step 3 (tester) of task default of %s failed task default, whose work is already on main, so no return can take it back. Its report (%s): the widget breaks",
				root.Key, source)
			wantDefects(t, pool, root.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleTester, head: headTwo, text: text})
			var key string
			var id int64
			if err := pool.QueryRow(t.Context(), `select failure_key, id from defects where issue = $1`, root.Key).Scan(&key, &id); err != nil {
				t.Fatalf("read the failure key of %s's defect: %v", root.Key, err)
			}
			if want := fmt.Sprintf("%s:%d:default:sjawhar/legion#42:%s", root.Key, root.Generation, headTwo); key != want {
				t.Fatalf("the defect's failure key = %q, want the core's %q", key, want)
			}
			if tester.MainFailureDefectID != id {
				t.Fatalf("the tester's row ties its report to defect %d, want %d: the defect is of its report", tester.MainFailureDefectID, id)
			}
			words := fmt.Sprintf("The fail of task default's step at head %s stands, and task default's own work is already on main, so no return can take that work back. "+
				"Legion recorded a defect of the issue for it, which the issue's next change carries.", headTwo)
			told := 0
			for _, message := range attestationMessages(t, pool, root.Key) {
				if message.Body == words {
					if message.Claim != tester.Claim || message.Role != claim.RoleTester {
						t.Fatalf("the fail's tell went to %s (%s), want the tester's claim %s", message.Claim, message.Role, tester.Claim)
					}
					told++
				}
			}
			if told != 1 {
				t.Fatalf("the tester was told %d times that its fail stands, want once: %+v", told, attestationMessages(t, pool, root.Key))
			}
			prefix := fmt.Sprintf("%s:%d:default:tester:", root.Key, root.Generation)
			if keys := processedKeys(t, &attestationFixture{t: t, pool: pool}, "attestation-failure-on-main", prefix); len(keys) != 1 ||
				!strings.HasSuffix(keys[0], ":task default's pull request:"+headTwo) {
				t.Fatalf("the told records = %q, want one, the core's: %s<entry>:<join attempt>:task default's pull request:%s", keys, prefix, headTwo)
			}
		})
	}
}
