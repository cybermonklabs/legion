package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAHeadThatMovesInAcceptanceIsTestedAgainBeforeItMerges(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("implementer", "tester", "reviewer", "acceptance:owner")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Reviewing)
	r.runStep("reviewer", answerPass, phase.Accepting)

	const movedHead = stepCommitsTested
	movedAt := time.Now().UTC().Truncate(time.Second)
	r.github.mu.Lock()
	pull := r.github.find(r.number)
	pull.head, pull.updated = movedHead, movedAt
	r.github.mu.Unlock()
	r.waitProcessed(r.publishPullRequest(livePullRequestEvent{action: "synchronize", number: r.number, issue: r.key, head: movedHead,
		base: "main", title: r.title(), updated: movedAt}, "synchronize-in-acceptance"))
	if recorded := linkedRow(t, r.st.Pool(), liveRepo, r.number); recorded == nil ||
		recorded.State != record.PullRequestOpen || recorded.HeadSHA != movedHead {
		t.Fatalf("pull request %d after its synchronize = %+v, want it open at %s", r.number, recorded, movedHead)
	}
	r.waitPhase(phase.Accepting)

	architect := func(path string, request func(grant string) any) {
		t.Helper()
		owner := r.worker(claim.RoleArchitect)
		owner.ownTurn()
		if status, body := r.d.request(http.MethodPost, path, request(owner.grant()), false); status != http.StatusOK {
			t.Fatalf("the architect's %s of %s = %d %s, want 200", path, r.key, status, body)
		}
	}
	signOff := func() {
		t.Helper()
		architect("/legion/v1/signoff", func(grant string) any {
			return api.SignOffRequest{GrantID: grant, Issue: r.key, Task: "a"}
		})
	}
	task := func() record.PlanTask {
		t.Helper()
		stored := r.storedPlan(r.key, 1)
		if stored == nil || !stored.TaskAttestations {
			t.Fatalf("%s's run holds no task attestations, so no merge waits for them and this test proves nothing", r.key)
		}
		a, _ := stored.TaskOf("a")
		return a
	}
	noMergeRun := func(when string) {
		t.Helper()
		var started bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from step_starts where issue = $1 and kind = 'merge')`,
			r.key).Scan(&started); err != nil || started {
			t.Fatalf("%s has a merge run %v %s, read error %v; want none", r.key, started, when, err)
		}
	}

	signOff()
	waiting := task()
	if waiting.Place.Position != 4 || waiting.StepWait != record.StepWaitAttestation || waiting.JoinedHead != stepRecordsHead {
		t.Fatalf("task a of %s after the sign-off of the head before the move = %+v, want it at its acceptance, waiting for attestation, joined at %s",
			r.key, waiting, stepRecordsHead)
	}
	r.waitSteps("the end of the first acceptance", func(read stepRecordsRead) error {
		if first := read.find("step", 4, 1); first.EndedAt == nil {
			return fmt.Errorf("its record is %+v, want an end", first)
		}
		return nil
	})
	noMergeRun("on the evidence of the head before the move")

	architect("/legion/v1/phase/backward", func(grant string) any {
		return api.PhaseBackwardRequest{GrantID: grant, Issue: r.key, Task: "a", To: phase.Testing, Reason: "Run the checks on the current head."}
	})
	r.waitPhase(phase.Testing)
	if returned := task(); returned.StepWait != record.StepWaitNone || returned.Place.Position != 2 ||
		returned.BranchOf(r.key) != waiting.BranchOf(r.key) || returned.PlanVersion != waiting.PlanVersion {
		t.Fatalf("task a of %s after its return = %+v, want it at its tester with no wait, on the branch and plan of %+v", r.key, returned, waiting)
	}

	reviewer := r.worker(claim.RoleReviewer)
	launched := r.d.claim(reviewer.token).Generation
	r.work(claim.RoleTester, "test", testCompletion(movedHead), phase.Reviewing)
	r.awaitActualLaunch(reviewer.token, r.awaitResumePast(reviewer.token, launched))
	reviewer.closeConn()
	reviewer.relaunched()
	reviewer.take()
	r.approveAt(reviewer, r.number, movedHead)
	r.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "Reviewed the current head.", Commit: movedHead}, phase.Accepting)
	noMergeRun("before the sign-off of the moved head")

	signOff()
	r.waitPhase(phase.Merging)
	merger := r.worker(claim.RoleMerger)
	merger.take()
	r.waitSteps("the second runs and the merge at the moved head", func(read stepRecordsRead) error {
		for _, run := range []stepRecordRead{read.find("step", 2, 2), read.find("step", 3, 2), read.find("step", 4, 2), read.find("merge", 0, 1)} {
			if run.Task != "a" || run.StartedAt == nil || run.StartCommit == nil || *run.StartCommit != movedHead {
				return fmt.Errorf("a record is %+v, want a run of task a started at %s", run, movedHead)
			}
		}
		return nil
	})
	merger.endTurn()
}
