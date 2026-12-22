package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// While the merged issue verifies, nothing re-attests or returns, as the core's guard of the rejoin
// (rejoinAttester) holds for an attester: a passed task whose own head's read lacks an input stays
// passed, and the issue stays in verifying. The control, m's pull request still open, shows the
// same read returning a to its implementer's step.
//
// m walks through real moves into merging, where the retro opens beside the merge
// (walkedMergeBesideTasks, as TestRetroMergedWithPassedInputAndStaleAttester walks it). Seeded
// through the store after that walk: version 2 of the plan, adding b, done, and a, passed and needing
// b, both implementing, and k, done, which attests a, with m needing k; their branches and runs at
// step 1; a's open pull request #44 at head-a; k's join of a@head-a and its pass of a at head-a; and
// a's base ancestry seeded empty. Every later step is a fact the engine applies: the merge of m's
// own pull request, the retro's report, a settle, and the answer to the queued read of a's own head,
// which compared b@head-b and found a's own head alone.
func TestVerifyingKeepsAPassedTaskWhoseReadLacksAnInput(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "m's pull request merged during its retro"
		if !merged {
			name = "control: m's pull request still open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Seeded after the walk. Where m's pull request merges, a is done for that merge, the issue's
			// last (the core's final move counts only done tasks, R24), and stands passed again once m
			// verifies: the passed task whose read the test answers.
			aState := record.TaskPassed
			if merged {
				aState = record.TaskDone
			}
			rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
				{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskDone, place: stepPlace(1)},
				{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, needs: []string{"b"}, state: aState,
					place: stepPlace(1)},
				{id: "k", steps: []string{"tester"}, agents: []claim.Agent{"test-k"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
			}, []string{"k"}, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
				Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
			// Seeded.
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), record.NewStore()
				if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "k", "head-k", map[string]string{"a": "head-a"}); err != nil {
					return err
				}
				if err := store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "k",
					Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-k", Verdict: "pass"}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `alter table plan_tasks add column if not exists passed_head_on_base text not null default ''`); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = '' where issue = $1 and generation = $2 and task = 'a' and passed_head = 'head-a'`,
					waitRoot, int64(gen))
				if err == nil && tag.RowsAffected() != 1 {
					err = fmt.Errorf("seed a's base ancestry: %d rows, want 1", tag.RowsAffected())
				}
				return err
			})
			rig.stands(waitRoot, phase.Merging, PhaseStatus(phase.Merging))

			if merged {
				mergeOwnPullRequest(rig)
				standPassed(t, rig, gen, "a")
				rig.stands(waitRoot, phase.Verifying, "testing")
			}
			mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
			wantM := coreworkflow.TaskRunning
			if merged {
				rig.stands(waitRoot, phase.Verifying, "testing")
				if got := rig.issue(waitRoot).OwnState; got != record.IssueVerifying {
					t.Fatalf("the issue's own state after the retro = %q, want verifying", got)
				}
				wantM = coreworkflow.TaskVerifying
			} else {
				rig.stands(waitRoot, phase.Merging, PhaseStatus(phase.Merging))
			}
			loaded := loadedTasks(t, rig)
			if loaded["b"].State != coreworkflow.TaskDone || loaded["k"].State != coreworkflow.TaskDone || loaded["m"].State != wantM {
				t.Fatalf("after the retro b = %+v, k = %+v, m = %+v; want b and k done and m %s", loaded["b"], loaded["k"], loaded["m"], wantM)
			}
			// A fact that writes only the issue's record runs the settle (held_release_test.go).
			applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				return rig.engine.store.DeleteHandover(ctx, tx, waitRoot)
			})
			if a := loadedTasks(t, rig)["a"]; a.State != coreworkflow.TaskPassed || a.Pass != 0 || a.PullState != coreworkflow.PullRequestOpen ||
				a.PassedHeadOnMain {
				t.Fatalf("a after the retro and a settle = %+v, want passed, not returned, its own pull request open and not on main", a)
			}
			if merged {
				rig.stands(waitRoot, phase.Verifying, "testing")
			}
			if until := rig.issue(waitRoot).LingerUntil; until != nil {
				t.Fatalf("the tree lingers until %s before a's read, and the settle returns nothing in a linger, whatever verifies", until)
			}

			var read record.TaskBranch
			for _, row := range issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindTaskBranch)) {
				payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: waitRoot, Payload: row.payload})
				if err != nil {
					t.Fatal(err)
				}
				if queued := payload.(record.TaskBranch); queued.ReadAttestations && queued.Task == "a" {
					read = queued
				}
			}
			if !read.ReadAttestations {
				t.Fatal("no read of a's own head is queued after the retro and a settle")
			}
			var sources map[string]string
			onTask(t, rig.pool, rig.engine, waitRoot, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				evidence, err := rig.engine.store.Attestations(ctx, tx, waitRoot, s.issue.Generation)
				if err != nil {
					return err
				}
				inputs, ready := s.plan.ReadInputs("a", evidence)
				if !ready {
					return fmt.Errorf("the inputs a's read compares are not ready")
				}
				sources = inputs
				return nil
			})
			if want := map[string]string{"b": "head-b"}; !maps.Equal(sources, want) {
				t.Fatalf("a's read compares %v, want %v", sources, want)
			}

			a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]
			startsBefore := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			mustTake(t, "the read of a's own head, which lacks b", applyFactsRaw(t, rig.pool, rig.engine)("read-a-lacking-b", intake.TaskJoined{
				Issue: waitRoot, Generation: read.Generation, Task: "a", Branch: a.BranchOf(waitRoot), Needs: a.Needs, Attempt: read.Attempt,
				Head: a.JoinedHead, Inputs: map[string]string{record.HeadReadKey("a"): a.JoinedHead}, SourceHeads: sources,
				ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}))

			issue, tasks, loaded := rig.issue(waitRoot), tasksOf(t, rig.pool, rig.engine, waitRoot), loadedTasks(t, rig)
			starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			t.Logf("after the read lacking b: issue at %s (own state %q, status %q); a = %s at %+v, pass %d, wait %q; "+
				"loaded a = %+v; loaded m = %s; a's implementer starts %d before, %d after",
				issue.Phase, issue.OwnState, issue.Status, tasks["a"].State, tasks["a"].Place, tasks["a"].Counts.Pass, tasks["a"].StepWait,
				loaded["a"], loaded["m"].State, startsBefore, starts)
			if la := loaded["a"]; !la.ReadComparedKnown || !slices.Equal(la.ReadCompared, []coreworkflow.Input{{Key: "b", Head: "head-b"}}) ||
				tasks["a"].JoinedInputs[record.HeadReadKey("a")] != "head-a" || tasks["a"].JoinedInputs["b"] != "" {
				t.Fatalf("a's read is not recorded as answered, comparing b@head-b and holding a's own head alone: loaded a = %+v, joined %v",
					la, tasks["a"].JoinedInputs)
			}
			if !merged {
				if a := tasks["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 {
					t.Fatalf("with nothing verifying, a whose read lacks b = %s at %+v with pass %d; want it returned to its step 1, one pass counted",
						a.State, a.Place, a.Counts.Pass)
				}
				return
			}
			if a := tasks["a"]; a.State != record.TaskPassed || a.Place != stepPlace(1) || a.Counts.Pass != 0 || starts != startsBefore {
				t.Errorf("while m verifies, a whose read lacks b = %s at %+v with pass %d and %d implementer starts after %d; want it left passed, not returned",
					a.State, a.Place, a.Counts.Pass, starts, startsBefore)
			}
			if issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying || loaded["m"].State != coreworkflow.TaskVerifying {
				t.Errorf("after a's read the issue stands at %s with own state %q and m %s; want it still verifying, m verifying",
					issue.Phase, issue.OwnState, loaded["m"].State)
			}
		})
	}
}
