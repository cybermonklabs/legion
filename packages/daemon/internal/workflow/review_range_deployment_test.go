package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
)

const (
	stepCommitW       = "1111111111111111111111111111111111111111"
	stepCommitX       = "2222222222222222222222222222222222222222"
	stepCommitY       = "3333333333333333333333333333333333333333"
	resetEntry  int64 = 4
)

func reportsAtEntry(t *testing.T, pool *pgxpool.Pool, engine *Engine, id, key string, generation uint64, role claim.Role, verdict, commit string, entry int64) {
	t.Helper()
	worker := wakeTokenOf(t, key, role)
	if run := roleEntryOf(t, pool, engine, key, role); run.Claim != "" {
		worker = run.Claim
	}
	fact := intake.HandoffComplete{Generation: generation, Issue: key, Role: role, Claim: worker, Summary: "reported",
		Commit: commit, Verdict: verdict, Entry: entry}
	if role == claim.RoleImplementer {
		fact.HandoffRecord, fact.HandoffVersion = id, 1
	}
	if result := complete(t, pool, engine, id, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion %s of %s was refused: %+v", role, id, key, result.Refusal)
	}
}

func stepReviewedHead(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, detached bool) string {
	t.Helper()
	var rows map[string][]record.PhaseRow
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().PhasesOf(t.Context(), tx, []string{key})
		return err
	}); err != nil {
		t.Fatalf("read the phases rows of %s: %v", key, err)
	}
	row, found := record.StepRowOf(rows[key], role, "a", 2)
	if found != record.RowOfTheStep && !(detached && found == record.RowOfNoStep) {
		t.Fatalf("%s holds no row of the %s's step 2 of task a (found %v)", key, role, found)
	}
	return row.ReviewedHead
}

func resetCritic(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	liveRootOf(t, pool, "LEGION-207", 0)
	parent := "LEGION-207"
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: parent,
		Parent: &parent, Project: "LEGION", Title: "child", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedStepsAt(t, pool, "LEGION-208", 1, 2, map[string]string{"critic": "review"}, "implementer", "critic")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-208", HeadSHA: stepCommitX})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: "critic", Claim: wakeTokenOf(t, "LEGION-208", "critic"),
		StepTask: "a", StepPlace: 2, ReviewedHead: stepCommitW})
	seedStandingEntry(t, pool, "LEGION-208", "critic",
		record.RunEntry{Entry: resetEntry, Task: "Continue child. Issue: LEGION-208. Phase: step."}, stepClock)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return returnEngine().ClearTreeGeneration(t.Context(), tx, "LEGION-207", 1, stepClock)
	})
	if head := stepReviewedHead(t, pool, "LEGION-208", "critic", true); head != "" {
		t.Fatalf("the critic's row holds the commit %q right after the clear of its tree's generation, want none", head)
	}
	return pool, returnEngine(), *issueRecord(t, pool, "LEGION-208")
}

func TestACompletionOfTheEntryBeforeAResetMovesNoStepCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		promoted bool
		entry    int64
		refused  bool
		want     string
	}{
		{"the entry before the reset, after the promotion", true, resetEntry, true, ""},
		{"no entry, after the promotion", true, 0, false, ""},
		{"the control: the promoted entry", true, resetEntry + 1, false, stepCommitX},
		{"the entry before the reset, with no promotion", false, resetEntry, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, child := resetCritic(t)
			if tc.promoted {
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.startPromotedOn(ctx, tx, child, "critic")
				})
				run := roleEntryOf(t, pool, engine, child.Key, "critic")
				if run.Entry.Entry != resetEntry+1 || strings.Contains(run.Entry.Task, reviewround.CommitLabel) {
					t.Fatalf("the promoted critic is on entry %d with the task %q, want entry %d naming no %s", run.Entry.Entry, run.Entry.Task, resetEntry+1, reviewround.CommitLabel)
				}
			}

			if tc.refused {
				result := complete(t, pool, engine, "critic-fail", intake.HandoffComplete{Generation: child.Generation, Issue: child.Key, Role: "critic",
					Claim: wakeTokenOf(t, child.Key, "critic"), Summary: "reported", Commit: stepCommitX, Verdict: "fail", Entry: tc.entry})
				got := issueOf(t, pool, engine, child.Key)
				role := stepRoleOf(t, pool, engine, child.Key)
				if refusalCode(result) != "HANDOFF_STALE_ENTRY" || got.Phase != phase.Step || role != "critic" {
					t.Fatalf("the critic's fail of entry %d with entry %d standing: refusal %+v, %s stands in %s at the %q step; want HANDOFF_STALE_ENTRY and the critic's step",
						tc.entry, resetEntry+1, result.Refusal, child.Key, got.Phase, role)
				}
				if head := stepReviewedHead(t, pool, child.Key, "critic", false); head != "" {
					t.Fatalf("the critic's step holds the commit %q after the refused completion of entry %d, want none", head, tc.entry)
				}
				return
			}
			reportsAtEntry(t, pool, engine, "critic-fail", child.Key, child.Generation, "critic", "fail", stepCommitX, tc.entry)

			if head := stepReviewedHead(t, pool, child.Key, "critic", !tc.promoted); head != tc.want {
				t.Fatalf("the critic's step holds the commit %q after its completion of entry %d, want %q", head, tc.entry, tc.want)
			}
			reportsAtEntry(t, pool, engine, "impl-after", child.Key, child.Generation, claim.RoleImplementer, "", stepCommitY, 0)
			next := roleEntryOf(t, pool, engine, child.Key, "critic").Entry.Task
			if named := strings.Contains(next, reviewround.CommitLabel); named != (tc.want != "") {
				t.Fatalf("the critic's next task = %q; naming a %s is %t, want %t", next, reviewround.CommitLabel, named, tc.want != "")
			}
		})
	}
}
