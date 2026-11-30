package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// captureToken is the claim token of role on CAPTURE-1, the root of its own tree, in the project
// CAPTURE: the reviewer's is its review step's agent, and the architect's its owner's acceptance's.
func captureToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatalf("the project token of CAPTURE: %v", err)
	}
	token, err := claim.NewToken(project, "CAPTURE-1", role)
	if err != nil {
		t.Fatalf("the %s's token on CAPTURE-1: %v", role, err)
	}
	return token
}

// The places of CAPTURE-1's review steps on the project's default steps, `planner implementer
// tester reviewer acceptance:owner`, task default.
const (
	captureReviewerStep   = 4
	captureAcceptanceStep = 5
)

// seedStepAgentOf records agent as the agent of the open run of the step at place of CAPTURE-1's
// task, as the daemon's start writes it.
func seedStepAgentOf(t *testing.T, pool *store.Pool, task string, place int, agent claim.Token) {
	t.Helper()
	at := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: place}
	started := time.Date(2026, 11, 21, 5, place, 0, 0, time.UTC)
	inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().RaiseStepStarts(ctx, tx, "CAPTURE-1", at, func(starts int64) record.StepRecord {
			return record.StepRecord{ID: fmt.Sprintf("CAPTURE-1/1/%s/%d/%d", task, place, starts), Task: task, Step: place, Kind: record.PlaceStep,
				Agent: string(agent), Generation: 1, StartedAt: &started}
		})
		return err
	})
}

// seedStepVerdict records agent's verdict word of the review step at place of CAPTURE-1's task at
// head of pull request 86, as the workflow records it (store.RecordVerdictTx).
func seedStepVerdict(t *testing.T, pool *store.Pool, task string, place int, head string, word store.VerdictWord, agent claim.Token) {
	t.Helper()
	inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.RecordVerdictTx(ctx, tx, store.Verdict{Repository: widgets, Number: 86, Head: head, Issue: "CAPTURE-1", Task: task,
			Step: place, Verdict: word, Session: string(agent), RecordedAt: time.Date(2026, 11, 21, 6, 0, 0, 0, time.UTC)})
		return err
	})
}

// seedPlanOf gives CAPTURE-1 an owner's plan of one task, a, whose steps are roles in order, the
// issue standing at the step at place.
func seedPlanOf(t *testing.T, pool *store.Pool, place int, roles ...string) {
	t.Helper()
	builtin := planwords.BuiltinRoles()
	inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: captureToken(t, claim.RoleArchitect), GivenAt: time.Date(2026, 11, 21, 4, 0, 0, 0, time.UTC)}
		task := record.PlanTask{Issue: "CAPTURE-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
		var steps []record.PlanStep
		for i, role := range roles {
			steps = append(steps, record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: i + 1, Role: role, Type: builtin[role].Type})
		}
		return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
	})
}

// checkStateAt is Dispatch's check.state_changed event of CAPTURE-1's check of name at head, of
// the set k1 and k2, reading state, as the intake decodes it at Dispatch sequence seq.
func checkStateAt(head, name, state string, seq int64) intake.DispatchCheckState {
	return intake.DispatchCheckState{Key: "CAPTURE-1", Mark: record.EventMark{Seq: seq}, Repo: "acme/widgets", Head: head,
		Checks: []string{"k1", "k2"}, Check: name, State: state}
}

// reviewerApproves is the reviewer's completion of reviewing with verdict at commit, as the
// handoff route queues it.
func reviewerApproves(t *testing.T, verdict, commit string) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureToken(t, claim.RoleReviewer),
		Summary: "reviewed", Verdict: verdict, Commit: commit, HandoffRecord: "review-1", HandoffVersion: 1}
}

// ownersSignOff is the sign_off of CAPTURE-1 at commit by the architect of its tree, as its route
// reads it (api's signOff): the issue's generation and the run of accepting that stands.
func (rig *verdictRig) ownersSignOff(t *testing.T, commit string) intake.SignOff {
	t.Helper()
	var entry record.StepEntry
	inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		entry, err = record.NewStore().OpenStep(ctx, tx, "CAPTURE-1")
		return err
	})
	return intake.SignOff{Issue: "CAPTURE-1", By: captureToken(t, claim.RoleArchitect), Generation: 1, Entry: entry, Commit: commit}
}

// nothingWrittenOn fails the test where GitHub holds a legion-verdict run on head.
func (rig *verdictRig) nothingWrittenOn(t *testing.T, head string) {
	t.Helper()
	if runs := rig.github.legionRuns(head); len(runs) != 0 {
		t.Fatalf("legion-verdict runs on %s = %+v, want none", head, runs)
	}
}

// soleRun fails the test unless legion-verdict has exactly one run on head, concluding conclusion,
// and answers it.
func (rig *verdictRig) soleRun(t *testing.T, head, conclusion string) fakeRun {
	t.Helper()
	runs := rig.github.legionRuns(head)
	if len(runs) != 1 || runs[0].Conclusion != conclusion {
		t.Fatalf("legion-verdict runs on %s = %+v, want one concluding %s", head, runs, conclusion)
	}
	return runs[0]
}

// reviewingOnTheDefaultSteps seeds CAPTURE-1 in reviewing on the project's default steps, its
// pull request 86 at code, which GitHub found clean, and its reviewer's row under its claim.
func reviewingOnTheDefaultSteps(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedCapture(t, pool, phase.Reviewing, "needs_review", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureToken(t, claim.RoleReviewer)})
}

// On the project's default steps, legion-verdict success is written on a Legion head H
// only once each check of the task reads yes at H and every review step's agent approved H: the
// check states alone write nothing, the reviewer's approve, which moves the issue to accepting,
// writes nothing while the owner has not decided, and the owner's sign_off at H writes success
// there with the verdict token, recorded in the store. Each write is asked for by the fact that
// can change H's verdict, in its own pass.
func TestTheDefaultStepsReachLegionVerdictSuccess(t *testing.T) {
	t.Parallel()
	rig := newStepsVerdictRig(t, reviewingOnTheDefaultSteps)
	rig.apply(t, checkStateAt("code", "k1", verdict.StateYes, 1))
	rig.apply(t, checkStateAt("code", "k2", verdict.StateYes, 2))
	rig.written(t)
	rig.nothingWrittenOn(t, "code")
	rig.apply(t, reviewerApproves(t, "approve", "code"))
	if got, _ := capturePhase(t, rig.pool); got != phase.Accepting {
		t.Fatalf("after the reviewer's approve CAPTURE-1 is in %s, want accepting", got)
	}
	rig.written(t)
	rig.nothingWrittenOn(t, "code")
	rig.apply(t, rig.ownersSignOff(t, "code"))
	rig.written(t)
	run := rig.soleRun(t, "code", "success")
	if recorded := verdictWrites(t, rig.pool, "code"); len(recorded) != 1 || recorded[0].GitHubID != run.ID ||
		recorded[0].Conclusion != store.VerdictConclusionSuccess {
		t.Fatalf("the store records %+v, want the one run %d concluding success", recorded, run.ID)
	}
	writes := rig.github.recorded()
	if len(writes) != 1 || writes[0].Bearer != "Bearer "+verdictToken("acme") {
		t.Fatalf("writes = %+v, want the one write, made with the verdict token", writes)
	}
	if writes := slices.DeleteFunc(rig.asked(), func(e string) bool { return e != "write code" }); len(writes) != 4 {
		t.Fatalf("the engine asked for %d writes on code (%v), want four: one at each check state, at the approve and at the sign-off", len(writes), rig.asked())
	}
}

// With a plan whose last review step is the reviewer's, the reviewer's approve at H, each
// check reading yes there, is what passes H: its pass asks for the write of legion-verdict on H
// before it asks for the merge-state read, and the write is still pending when the read is asked
// for, so the daemon holds the read until the write ends (verdictWriter.await,
// TestAMergeStateReadWaitsForItsIssuesVerdictWrite). The write is success on H.
func TestLegionVerdictApproveWritesSuccessBeforeTheMergeStateRead(t *testing.T) {
	t.Parallel()
	rig := newStepsVerdictRig(t, func(t *testing.T, pool *store.Pool) {
		reviewingOnTheDefaultSteps(t, pool)
		clearCaptureMergeState(t, pool)
		seedPlanOf(t, pool, 3, "implementer", "tester", "reviewer")
	})
	rig.apply(t, checkStateAt("code", "k1", verdict.StateYes, 1))
	rig.apply(t, checkStateAt("code", "k2", verdict.StateYes, 2))
	rig.written(t)
	from := len(rig.asked())
	rig.apply(t, reviewerApproves(t, "approve", "code"))
	asked := rig.asked()[from:]
	if len(asked) < 2 || asked[0] != "write code" || asked[1] != "read CAPTURE-1, write pending true" {
		t.Fatalf("the approve's pass asked for %v, want the write on code and then the read of CAPTURE-1 with that write pending", asked)
	}
	rig.written(t)
	rig.soleRun(t, "code", "success")
}

// A check run belongs to one commit, so a step's pass at H counts at no
// later head. CAPTURE-1 stands in retro on the default steps with each check yes at H and the
// reviewer's and the owner's approves there, so H holds success. A push moves the pull request to
// H2 and asks for no write there. Both agents then approve H2 past review, which asks for the write
// on H2, and H2 holds no check state yet: legion-verdict writes nothing on H2 and leaves H's
// success as it is. The control is the writer counting H's check states at H2: the case fails.
func TestLegionVerdictAtAnOldHeadWritesNothingOnTheNewHead(t *testing.T) {
	t.Parallel()
	reviewer, architect := captureToken(t, claim.RoleReviewer), captureToken(t, claim.RoleArchitect)
	rig := newStepsVerdictRig(t, func(t *testing.T, pool *store.Pool) {
		seedCapture(t, pool, phase.Retro, "retro", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: reviewer})
		seedStepAgentOf(t, pool, planwords.DefaultTask, captureReviewerStep, reviewer)
		seedStepAgentOf(t, pool, planwords.DefaultTask, captureAcceptanceStep, architect)
		seedStepVerdict(t, pool, planwords.DefaultTask, captureReviewerStep, "code", store.VerdictApprove, reviewer)
		seedStepVerdict(t, pool, planwords.DefaultTask, captureAcceptanceStep, "code", store.VerdictApprove, architect)
	})
	rig.apply(t, checkStateAt("code", "k1", verdict.StateYes, 1))
	rig.apply(t, checkStateAt("code", "k2", verdict.StateYes, 2))
	rig.written(t)
	run := rig.soleRun(t, "code", "success")
	from := len(rig.asked())
	rig.apply(t, intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Base: "main", Before: "code", HeadSHA: "code-2"})
	if asked := rig.asked()[from:]; slices.Contains(asked, "write code-2") {
		t.Fatalf("the push asked for %v, want no write on the new head", asked)
	}
	for _, by := range []claim.Token{reviewer, architect} {
		rig.apply(t, intake.ReviewVerdict{Issue: "CAPTURE-1", Claim: by, Verdict: "approve", Commit: "code-2", Summary: "read the push"})
	}
	rig.written(t)
	if asked := rig.asked()[from:]; !slices.Contains(asked, "write code-2") {
		t.Fatalf("the verdicts past review asked for %v, want a write on code-2", asked)
	}
	rig.nothingWrittenOn(t, "code-2")
	if runs := rig.github.legionRuns("code"); len(runs) != 1 || runs[0].ID != run.ID || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on code = %+v, want run %d left at success", runs, run.ID)
	}
}

// A person's request for changes after the writer's success on a Legion head turns
// the writer's own run to failure: the same run, updated with the verdict token, and no second run.
func TestLegionVerdictPersonsLateRefusalTurnsSuccessToFailure(t *testing.T) {
	t.Parallel()
	rig := newStepsVerdictRig(t, reviewingOnTheDefaultSteps)
	rig.apply(t, checkStateAt("code", "k1", verdict.StateYes, 1))
	rig.apply(t, checkStateAt("code", "k2", verdict.StateYes, 2))
	rig.apply(t, reviewerApproves(t, "approve", "code"))
	rig.apply(t, rig.ownersSignOff(t, "code"))
	rig.written(t)
	run := rig.soleRun(t, "code", "success")
	rig.review(t, captureReview(1, "a-writer", "changes_requested"))
	rig.written(t)
	runs := rig.github.legionRuns("code")
	if len(runs) != 1 || runs[0].ID != run.ID || runs[0].Conclusion != "failure" {
		t.Fatalf("legion-verdict runs on code = %+v, want run %d alone, updated to failure", runs, run.ID)
	}
	writes := rig.github.recorded()
	if last := writes[len(writes)-1]; last.Method != http.MethodPatch || last.Path != fmt.Sprintf("/check-runs/%d", run.ID) || last.Bearer != "Bearer "+verdictToken("acme") {
		t.Fatalf("the refusal's write = %+v, want a PATCH of run %d with the verdict token", last, run.ID)
	}
	testwait.Eventually(t, "the refusal's write to be recorded", func() bool { return len(verdictWrites(t, rig.pool, "code")) == 2 })
}

// A new generation of an issue's run reviews its work again: the clear of its generation, the
// re-admission of its tree here (workflow's ClearTreeGeneration), takes its review steps' verdicts
// with the round's decision, so an approve the last run gave at H passes H in no later run.
// CAPTURE-1 stands in retro with each check yes at H and both review steps' approves there, so H
// holds success. Its tree is re-admitted, and the clear itself asks for the write at H, the head
// of its open pull request, which turns that success to failure at once: no review step of the
// new run has approved H, and no later fact need come for a merge queue or an armed auto-merge to
// stop reading the last run's success.
func TestAReadmittedIssuesStepVerdictsPassNoHead(t *testing.T) {
	t.Parallel()
	reviewer, architect := captureToken(t, claim.RoleReviewer), captureToken(t, claim.RoleArchitect)
	rig := newStepsVerdictRig(t, func(t *testing.T, pool *store.Pool) {
		seedCapture(t, pool, phase.Retro, "retro", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: reviewer})
		seedStepAgentOf(t, pool, planwords.DefaultTask, captureReviewerStep, reviewer)
		seedStepAgentOf(t, pool, planwords.DefaultTask, captureAcceptanceStep, architect)
		seedStepVerdict(t, pool, planwords.DefaultTask, captureReviewerStep, "code", store.VerdictApprove, reviewer)
		seedStepVerdict(t, pool, planwords.DefaultTask, captureAcceptanceStep, "code", store.VerdictApprove, architect)
	})
	rig.apply(t, checkStateAt("code", "k1", verdict.StateYes, 1))
	rig.apply(t, checkStateAt("code", "k2", verdict.StateYes, 2))
	rig.written(t)
	run := rig.soleRun(t, "code", "success")
	from := len(rig.asked())
	// The re-admission as admit's readmit writes it: the root's next generation at admitted, then
	// the clear of its tree's last one.
	inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, "CAPTURE-1")
		if err != nil {
			return err
		}
		issue.Generation++
		issue.Phase, issue.Status = phase.Admitted, "todo"
		if err := records.PutIssue(ctx, tx, *issue); err != nil {
			return err
		}
		return rig.w.engine.ClearTreeGeneration(ctx, tx, "CAPTURE-1", time.Now().UTC())
	})
	if asked := rig.asked()[from:]; !slices.Equal(asked, []string{"write code"}) {
		t.Fatalf("the clear asked for %v, want the one write on code, its open pull request's head", asked)
	}
	rig.written(t)
	if runs := rig.github.legionRuns("code"); len(runs) != 1 || runs[0].ID != run.ID || runs[0].Conclusion != "failure" {
		t.Fatalf("legion-verdict runs on code after the re-admission = %+v, want run %d alone, turned to failure by the clear's own write: the last run's approves pass no head of the new one", runs, run.ID)
	}
}

// A reviewer's completion names the commit it reviewed, and the round's decision is recorded at
// that commit, but the completion asks for the write of legion-verdict only where that commit is the
// head the record holds for the pull request: a verdict on any other commit decides no head the pull
// request stands at, and a write there would put legion-verdict on a commit of no pull request's,
// the base's tip among them. CAPTURE-1's pull request stands at code. Its reviewer's changes at
// another commit sends the work back and asks for no write and writes nothing on that commit; the
// control is the same changes at code, which asks for the write on code and writes failure there.
func TestAReviewersCompletionWritesLegionVerdictOnlyAtThePullRequestsHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, commit string
		writes       bool
	}{
		{name: "a commit the pull request does not stand at", commit: "base-tip"},
		{name: "the head the pull request stands at", commit: "code", writes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStepsVerdictRig(t, reviewingOnTheDefaultSteps)
			rig.apply(t, reviewerApproves(t, "changes", tc.commit))
			rig.written(t)
			if got, _ := capturePhase(t, rig.pool); got != phase.Implementing {
				t.Fatalf("after the reviewer's changes CAPTURE-1 is in %s, want implementing", got)
			}
			if asked := slices.Contains(rig.asked(), "write "+tc.commit); asked != tc.writes {
				t.Fatalf("the completion asked for %v, want a write on %s: %t", rig.asked(), tc.commit, tc.writes)
			}
			if !tc.writes {
				rig.nothingWrittenOn(t, tc.commit)
				return
			}
			rig.soleRun(t, tc.commit, "failure")
		})
	}
}
