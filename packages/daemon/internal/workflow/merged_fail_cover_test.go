package workflow

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The ways A's work is on main, and the control where it is not.
const (
	aMergedByItsPullRequest = "a's own pull request merged"
	aMergedToAnotherBranch  = "a's own pull request merged to another issue's branch"
	aPassedHeadOnTheBase    = "a's passed head on the base"
	aNotOnMain              = "control: a not on main"
)

// mergedFailCover seeds A and B, which implement and passed at head-a and head-b, and C, which
// tests both and then waits at the merge's gate at head-c, at its owner's acceptance. C's evidence
// holds a fail of A at head-a and a pass of B at head-b, both read at head-c. The reads of B's and
// C's own heads stand, so only the evidence and the inputs decide B's finish and C's gate. onMain
// puts A's work on main, or leaves it off for the control; cMerged merges C's own pull request.
func mergedFailCover(t *testing.T, onMain string, cMerged bool) (*attestationFixture, record.PullRequest) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "acceptance:owner"}, agents: []claim.Agent{"test-c", "owner"}, needs: []string{"a", "b"},
			state: record.TaskRunning, place: stepPlace(2)})
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	for _, id := range []string{"a", "b", "c"} {
		if pr := f.pulls[id]; pr.State != record.PullRequestOpen || pr.HeadSHA != "head-"+id {
			t.Fatalf("seeded pull request of %s = %+v, want it open at head-%s", id, pr, id)
		}
	}
	if tasks["a"].PassedHead != "head-a" || tasks["b"].PassedHead != "head-b" {
		t.Fatalf("seeded A = %+v and B = %+v, want them passed at head-a and head-b", tasks["a"], tasks["b"])
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		for _, a := range []record.Attestation{
			{Issue: f.issue.Key, Generation: 1, Task: "a", Attester: "c", Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-c", Verdict: "fail", Report: "c-fails-a"},
			{Issue: f.issue.Key, Generation: 1, Task: "b", Attester: "c", Position: 1, Entry: 1, SourceHead: "head-b", ReadHead: "head-c", Verdict: "pass", Report: "c-passes-b"},
		} {
			if err := store.PutAttestation(ctx, tx, a); err != nil {
				return err
			}
		}
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "c", "head-c"); err != nil {
			return err
		}
		since := stepClock
		if err := store.SetStepWait(ctx, tx, f.issue.Key, 1, "c", record.StepWaitAttestation, &since); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		evidence, err := store.Attestations(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		// A standing read of a task's own head is what its ancestry read writes (attestationJoined).
		for _, id := range []string{"b", "c"} {
			inputs, ready := stored.ReadInputs(id, evidence)
			if !ready {
				return fmt.Errorf("the read inputs of %s are not ready", id)
			}
			covered := map[string]string{}
			maps.Copy(covered, inputs)
			covered[record.HeadReadKey(id)] = "head-" + id
			covered[record.ReadInputsKey(id)] = record.ReadInputsDigest(inputs)
			if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, id, "head-"+id, covered); err != nil {
				return err
			}
		}
		return nil
	})
	switch onMain {
	case aMergedByItsPullRequest, aMergedToAnotherBranch:
		pr := f.pulls["a"]
		pr.State = record.PullRequestMerged
		pr.MergedIntoIssueBase = onMain == aMergedToAnotherBranch
		seedPR(t, f.pool, pr)
	case aPassedHeadOnTheBase:
		seedPassedHeadOnBase(t, f, "a", "head-a")
	}
	pr := f.pulls["c"]
	if cMerged {
		pr.State = record.PullRequestMerged
		seedPR(t, f.pool, pr)
	}
	return f, pr
}

// signOffC gives C's owner's acceptance, the move of C into its merge, which asks the engine's
// merge gate (mergeAttested) and, before it, the engine's finish of attested tasks (finishAttested).
func signOffC(t *testing.T, f *attestationFixture, pr record.PullRequest) {
	t.Helper()
	onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
}

// C's fail of A, whose work is on main, holds no task (R7), so it covers A for every task but A:
// with C's pass of B, B is attested and the engine's finish makes it done. C's own pull request
// merged, so C's gate opens once A and B hold it no more: A stands on main and B is done, and the
// merge that took C's work moves the issue to verifying. The control, A not on main, keeps B passed
// and C at its gate, since C's fail of A can still return A and C must read A and B again.
//
// The fault it catches is an engine cover that counts only a pass, under which a fail of work on
// main holds B, and with it the gate, for ever, while the workflow core's cover lets them on.
func TestAnAttestersFailOfWorkOnMainLetsTheInputItPassedFinish(t *testing.T) {
	t.Parallel()
	for _, onMain := range []string{aMergedByItsPullRequest, aMergedToAnotherBranch, aPassedHeadOnTheBase, aNotOnMain} {
		t.Run(onMain, func(t *testing.T) {
			t.Parallel()
			f, pr := mergedFailCover(t, onMain, true)
			signOffC(t, f, pr)
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			b, c := tasks["b"], tasks["c"]
			at := issueAt(t, f.pool, f.issue.Key)
			if onMain == aNotOnMain {
				if b.State != record.TaskPassed || c.Place != stepPlace(2) || c.StepWait != record.StepWaitAttestation || at == phase.Verifying {
					t.Fatalf("with A not on main, B = %+v, C = %+v and %s stands in %s; want B passed, C waiting at its gate, the issue not verifying", b, c, f.issue.Key, at)
				}
				return
			}
			if b.State != record.TaskDone {
				t.Fatalf("B, passed by C beside C's fail of A on main, = %+v; want it done by the finish", b)
			}
			if c.Place == stepPlace(2) || c.Place == stepPlace(1) || c.Counts.Pass != 0 {
				t.Fatalf("C, merged, with A on main and B done, = %+v; want it past the merge's gate, not returned", c)
			}
			issueStandsIn(t, f.pool, f.issue.Key, phase.Verifying)
		})
	}
}

// C's own pull request is open, so its gate asks C's own cover too (attesterCovered of C for C).
// C's fail of A, whose work is on main, covers A, its pass of B covers B, and B is done by the
// finish, so the gate opens and C goes into its merge. The control, A not on main, keeps C at its
// gate.
//
// The fault it catches is the gate's own cover counting only a pass, which shuts the gate of a task
// that merges for ever on a fail of work on main.
func TestAnAttestersFailOfWorkOnMainOpensItsOwnMergesGate(t *testing.T) {
	t.Parallel()
	for _, onMain := range []string{aMergedByItsPullRequest, aMergedToAnotherBranch, aPassedHeadOnTheBase, aNotOnMain} {
		t.Run(onMain, func(t *testing.T) {
			t.Parallel()
			f, pr := mergedFailCover(t, onMain, false)
			signOffC(t, f, pr)
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			b, c := tasks["b"], tasks["c"]
			if onMain == aNotOnMain {
				if b.State != record.TaskPassed || c.Place != stepPlace(2) || c.StepWait != record.StepWaitAttestation {
					t.Fatalf("with A not on main, B = %+v and C = %+v; want B passed and C waiting at its gate", b, c)
				}
				return
			}
			if b.State != record.TaskDone {
				t.Fatalf("B, passed by C beside C's fail of A on main, = %+v; want it done by the finish", b)
			}
			if c.Place != (record.TaskPlace{Kind: record.PlaceMerge}) || c.StepWait == record.StepWaitAttestation || c.Counts.Pass != 0 {
				t.Fatalf("C, its own pull request open, with A on main and B done, = %+v; want it at its merge, its gate open, not returned", c)
			}
		})
	}
}
