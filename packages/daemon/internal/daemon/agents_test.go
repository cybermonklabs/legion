// Whole-daemon walks through real PostgreSQL, NATS and Dispatch, with fake GitHub and runtime.
// These tests prove claim and session identity, not real pod slots or model conversations.
package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newAgentsRig(t *testing.T) *ownerStepsRig {
	t.Helper()
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
}

func (c *stepClaimant) takeTask() string {
	c.r.t.Helper()
	prompt := c.receive()
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	c.waitState(supervise.StateWorking)
	return prompt.Message
}

var implementCompletion = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}

func (r *stepRecordsRig) reviewReported(state string, next phase.Phase) {
	r.t.Helper()
	c := r.worker(claim.RoleReviewer)
	c.take()
	req := api.HandoffCompleteRequest{Summary: "reviewed", Commit: stepRecordsHead}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "review")
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("reviewer's completion = %d %s, want 200", status, body)
	}
	c.endTurn()
	r.publishReview(r.number, state)
	r.waitPhase(next)
}

type stepRun struct{ step, attempt int }

func (r *stepRecordsRig) runsRecorded(runs []stepRun) []stepRecordRead {
	r.t.Helper()
	records := make([]stepRecordRead, len(runs))
	r.waitSteps("the records of the walk's runs", func(read stepRecordsRead) error {
		for i, run := range runs {
			if records[i] = read.find("step", run.step, run.attempt); records[i].EndedAt == nil {
				return fmt.Errorf("run %d of step %d has no ended record", run.attempt, run.step)
			}
		}
		return nil
	})
	return records
}

var (
	roleTwicePlan        = []string{"implementer:a", "reviewer", "implementer:a"}
	roleTwiceUnkeyedPlan = []string{"implementer:a", "reviewer", "implementer"}
	roleTwiceRuns        = []stepRun{{1, 1}, {2, 1}, {1, 2}, {2, 2}, {3, 1}}
	secondAgentPlan      = []string{"implementer", "reviewer", "implementer"}
)

const secondAgent claim.Agent = "implementer-2"

// roleTwiceThirdHead is the head step 3 of the role-twice walk pushes, another than steps 1 and
// 2's stepRecordsHead, so the review of step 2 read work that step 3's implementation supersedes.
const roleTwiceThirdHead = "7c0ffee1a2b3c4d5e6f708192a3b4c5d6e7f8091"

// The failed review returns to step 1; after approval step 3 runs in the same session. Step 3
// pushes another head than the one step 2 reviewed (roleTwiceThirdHead), and the task reaches its
// merge at that head with no second run of step 2: the review of work that a later implementation
// step supersedes holds no merge (workflow's attesterCovered).
func (r *ownerStepsRig) walkRoleTwice() []stepRecordRead {
	t := r.t
	t.Helper()
	r.givePlan(roleTwicePlan...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("CHANGES_REQUESTED", phase.Implementing)
	if task := implementer.takeTask(); !strings.Contains(task, " Step 1 of 3: implementer:a.") {
		t.Fatalf("task after failed review = %q, want step 1", task)
	}
	r.finish(implementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("APPROVED", phase.Implementing)
	third := implementer.takeTask()
	for _, says := range []string{" Step 3 of 3: implementer:a.", " Step 1 (implementer:a) reported: implement version 2.", " Step 2 (reviewer) reported: review version 2."} {
		if !strings.Contains(third, says) {
			t.Fatalf("step 3's task = %q, want %q", third, says)
		}
	}
	r.github.pushTo(r.number, roleTwiceThirdHead)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: roleTwiceThirdHead}, r.lastStepInto())
	r.retro()
	r.mergeAt(roleTwiceThirdHead)
	if launches := launchesOf(r.rt, implementer.token); len(launches) != 1 {
		t.Fatalf("%s launched %d times, want once across both steps and the return", implementer.token, len(launches))
	}
	return r.runsRecorded(roleTwiceRuns)
}

func roleTwiceHolds(r *ownerStepsRig, records []stepRecordRead) error {
	implementer, reviewer := r.token(claim.RoleImplementer), r.token(claim.RoleReviewer)
	session := records[0].Session
	for i, run := range roleTwiceRuns {
		got := records[i]
		switch {
		case run.step != 2 && (got.Agent != string(implementer) || got.Session != session):
			return fmt.Errorf("run %d of step %d names %q in %q, want %s in %q", run.attempt, run.step, got.Agent, got.Session, implementer, session)
		case run.step == 2 && (got.Agent != string(reviewer) || got.Session == session):
			return fmt.Errorf("run %d of step 2 names %q in %q, want %s in another session than %q", run.attempt, got.Agent, got.Session, reviewer, session)
		}
	}
	return nil
}

func TestARoleTwoTimesInATask(t *testing.T) {
	t.Parallel()
	t.Run("one key at steps 1 and 3, through a failed review", func(t *testing.T) {
		r := newAgentsRig(t)
		if err := roleTwiceHolds(r, r.walkRoleTwice()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: the key taken off step 3", func(t *testing.T) {
		r := newAgentsRig(t)
		if err := secondAgentHolds(r, r.walkSecondAgent(roleTwiceUnkeyedPlan)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestASecondAgentOfOneRoleRunsInASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	if err := secondAgentHolds(r, r.walkSecondAgent(secondAgentPlan)); err != nil {
		t.Fatal(err)
	}
}

func (r *ownerStepsRig) walkSecondAgent(steps []string) []stepRecordRead {
	t := r.t
	t.Helper()
	r.givePlan(steps...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("APPROVED", phase.Implementing)
	second := r.claimantOf(r.key, secondAgent, claim.RoleImplementer)
	launches := launchesOf(r.rt, second.token)
	if len(launches) != 1 {
		t.Fatalf("%s launched %d times, want once", second.token, len(launches))
	}
	if spec := launches[0].Spec; spec.Role != claim.RoleImplementer || spec.ResumeSessionFile != "" {
		t.Fatalf("%s launched as %s resuming %q, want implementer resuming none", second.token, spec.Role, spec.ResumeSessionFile)
	}
	third := second.takeTask()
	for _, says := range []string{" Step 3 of 3: " + steps[2] + ".", " Step 1 (" + steps[0] + ") reported: implement version 1.", " Step 2 (" + steps[1] + ") reported: review version 1."} {
		if !strings.Contains(third, says) {
			t.Fatalf("step 3 task = %q, want %q", third, says)
		}
	}
	r.finish(second, "implement", implementCompletion, r.lastStepInto())
	second.take()
	rating := stepRecordsRating
	r.finish(second, "", r.retroCompletion(&rating), phase.Merging)
	r.merge()
	for _, c := range []*stepClaimant{implementer, second} {
		if launches := launchesOf(r.rt, c.token); len(launches) != 1 {
			t.Fatalf("%s launched %d times, want once", c.token, len(launches))
		}
	}
	return r.runsRecorded([]stepRun{{1, 1}, {2, 1}, {3, 1}})
}

func secondAgentHolds(r *ownerStepsRig, records []stepRecordRead) error {
	second, err := claim.AgentToken(r.project, r.key, secondAgent)
	if err != nil {
		return err
	}
	want := []claim.Token{r.token(claim.RoleImplementer), r.token(claim.RoleReviewer), second}
	for place, got := range records {
		if got.Agent != string(want[place]) {
			return fmt.Errorf("step %d names %q, want %s", place+1, got.Agent, want[place])
		}
		for earlier := range place {
			if got.Session == records[earlier].Session {
				return fmt.Errorf("steps %d and %d name one session %q", earlier+1, place+1, got.Session)
			}
		}
	}
	return nil
}
