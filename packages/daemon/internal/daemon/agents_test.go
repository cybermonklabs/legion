// The whole-daemon tests of a role at two steps of an owner's plan: one role at two steps of one
// key, `implementer:a reviewer implementer:a`, whose steps 1 and 3 run in one agent and one
// session; and the control, a role at two steps of no one key, `implementer:a reviewer
// implementer`, whose step 3 would start a second agent of the role, which this release refuses
// until a later one carries it out. Each runs the whole daemon over real PostgreSQL, NATS and
// Dispatch, a fake runtime and a fake GitHub (ownerStepsRig).
package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// newAgentsRig is the owner's rig over one issue, its plan not given yet.
func newAgentsRig(t *testing.T) *ownerStepsRig {
	t.Helper()
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
}

// launchSpecsOf is the spec of every launch the runtime made of token's claim, in order.
func launchSpecsOf(rt *fake.Runtime, token claim.Token) []runtime.SpawnSpec {
	var specs []runtime.SpawnSpec
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			specs = append(specs, call.Spec)
		}
	}
	return specs
}

// takeTask takes c's next task, answers it and starts its turn, and reads the task's words. Unlike
// stepClaimant.take it does not wait for the fact that records the take: the driver reads what the
// task names, not the counts a later read holds, so the words alone are enough.
func (c *stepClaimant) takeTask() string {
	c.r.t.Helper()
	prompt := c.receive()
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	c.waitState(supervise.StateWorking)
	return prompt.Message
}

// implementCompletion is the implementer's completion of a round on the pull request's head.
var implementCompletion = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}

// reviewReported is the reviewer taking its task, writing its handoff record of the word review and
// completing on the pull request's head, and the review it publishes (state), and the wait for the
// issue to stand in next.
func (r *stepRecordsRig) reviewReported(state string, next phase.Phase) {
	t := r.t
	t.Helper()
	c := r.worker(claim.RoleReviewer)
	c.take()
	req := api.HandoffCompleteRequest{Summary: "reviewed", Commit: stepRecordsHead}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "review")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the reviewer's completion = %d %s, want 200", status, body)
	}
	c.endTurn()
	r.publishReview(r.number, state)
	r.waitPhase(next)
}

// runsRecorded waits for the record of each run of runs on the walk's issue to read ended, and
// answers them in the order of runs.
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

// roleTwicePlan is the plan of one key at two steps of one role; roleTwiceUnkeyedPlan the same with
// the key taken off step 3, which gives step 3 a second agent that starts with the role
// implementer, which this release does not run.
var (
	roleTwicePlan        = []string{"implementer:a", "reviewer", "implementer:a"}
	roleTwiceUnkeyedPlan = []string{"implementer:a", "reviewer", "implementer"}
)

// stepRun is one run of a step: the step's place and the run's attempt, as its record names them.
type stepRun struct{ step, attempt int }

// roleTwiceRuns is each run of the walk of roleTwicePlan (walkRoleTwice), in the order they ran.
var roleTwiceRuns = []stepRun{{1, 1}, {2, 1}, {1, 2}, {2, 2}, {3, 1}}

// walkRoleTwice gives the walk's issue roleTwicePlan and walks it to done: the implementer's
// completion; the reviewer's report and a review that requests changes, which returns the task to
// step 1, where `…-implementer` takes it; the implementer's completion again; the reviewer's
// report and an approving review, which moves the task to step 3, whose task `…-implementer`
// takes, naming the latest reports of steps 1 and 2; then the retro and the merge. `…-implementer`
// must be launched once, so each of its steps runs in its one session. It answers the record of
// each run of roleTwiceRuns, in that order, once each is read ended.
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
		t.Fatalf("the implementer's task after the failed review is %q, want the task of step 1", task)
	}
	r.finish(implementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("APPROVED", phase.Implementing)
	third := implementer.takeTask()
	for _, says := range []string{" Step 3 of 3: implementer:a.", " Step 1 (implementer:a) reported: implement version 2.",
		" Step 2 (reviewer) reported: review version 2."} {
		if !strings.Contains(third, says) {
			t.Fatalf("step 3's task is %q, want it to say %q", third, says)
		}
	}
	r.finish(implementer, "implement", implementCompletion, phase.Retro)
	r.retro()
	r.merge()
	if launches := launchSpecsOf(r.rt, implementer.token); len(launches) != 1 {
		t.Fatalf("%s was launched %d times, want once: steps 1 and 3 and the return to step 1 run in its one session", implementer.token, len(launches))
	}
	return r.runsRecorded(roleTwiceRuns)
}

// roleTwiceHolds says whether the records of roleTwiceRuns are one key's at steps 1 and 3: each run
// of steps 1 and 3 names `…-implementer` and the session of step 1's first run, and each run of
// step 2 names `…-reviewer` in another session. The error names the first record that does not.
func roleTwiceHolds(r *ownerStepsRig, records []stepRecordRead) error {
	implementer, reviewer := r.token(claim.RoleImplementer), r.token(claim.RoleReviewer)
	session := records[0].Session
	for i, run := range roleTwiceRuns {
		got := records[i]
		switch {
		case run.step != 2 && (got.Agent != string(implementer) || got.Session != session):
			return fmt.Errorf("run %d of step %d names agent %q and session %q, want %s in step 1's session %q", run.attempt, run.step, got.Agent,
				got.Session, implementer, session)
		case run.step == 2 && (got.Agent != string(reviewer) || got.Session == session):
			return fmt.Errorf("run %d of step 2 names agent %q and session %q, want %s in a session of its own (step 1's is %q)", run.attempt,
				got.Agent, got.Session, reviewer, session)
		}
	}
	return nil
}

// A plan can name one role at two steps of one key, which run as one agent in one session, and the
// task of a step names the report of each earlier step by its place. A plan that names a role at
// two steps of no one key would start a second agent of the role, which this release refuses with
// the reason that ends with notYet; a later release runs it.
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
		artifact := r.document("plan.md", planOf(roleTwiceUnkeyedPlan...))
		refusal := r.refused(artifact, 1)
		want := "task a names the role implementer at steps 1 and 3. This release of Legion does not carry it out yet."
		if !slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool { return reason.Reason == want }) {
			t.Fatalf("register_plan of %q refused with %+v, want a reason %q: a second agent of one role is not carried out yet",
				strings.Join(roleTwiceUnkeyedPlan, " "), refusal.Reasons, want)
		}
	})
}
