// The whole-daemon tests of a role at two steps of an owner's plan: one role at two steps of one
// key, `implementer:a reviewer implementer:a`, whose steps 1 and 3 run in one agent and one
// session; its control, the key taken off step 3, `implementer:a reviewer implementer`, whose step
// 3 runs in a second agent of the role, `…-implementer-2`; and that second agent where no step
// names a key, `implementer reviewer implementer`. Each runs the whole daemon over real
// PostgreSQL, NATS and Dispatch, a fake runtime and a fake GitHub (ownerStepsRig), so none of them
// proves a real pod slot of the second agent or a real model's conversation.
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

// newAgentsRig is the owner's rig over one issue, its plan not given yet.
func newAgentsRig(t *testing.T) *ownerStepsRig {
	t.Helper()
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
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
// the key taken off step 3, which gives step 3 an agent of its own that starts with the role
// implementer, the second agent of the role (secondAgent).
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
// takes, naming the latest reports of steps 1 and 2; then the retro beside the merge. `…-implementer`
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
	r.finish(implementer, "implement", implementCompletion, r.lastStepInto())
	r.retro()
	r.merge()
	if launches := launchesOf(r.rt, implementer.token); len(launches) != 1 {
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
// task of a step names the report of each earlier step by its place. The control takes the key off
// step 3 (`implementer:a reviewer implementer`): step 3 then gets an agent of its own that starts
// with the role implementer, `…-implementer-2`, launched once, fresh, in a session of its own and
// not step 1's (walkSecondAgent), so the keyed walk's one session is the key's doing.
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

// A step with no key gets a fresh agent, a second agent of a role among them. The owner gives
// `implementer reviewer implementer` through register_plan: step 1 is `…-implementer`'s and step 2
// `…-reviewer`'s, and step 3, whose role the agent of step 1 already holds as its name, gets an
// agent of its own named `…-implementer-2` (record.NameAgents), launched once, fresh, in a session
// of its own, while `…-implementer` is launched once. Step 3's task names the reports of steps 1
// and 2, and the retro, which the agent of the task's last implementer's step runs, is
// `…-implementer-2`'s. The step records say the same: three agents, each in a session of its own.
func TestASecondAgentOfOneRoleRunsInASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	if err := secondAgentHolds(r, r.walkSecondAgent(secondAgentPlan)); err != nil {
		t.Fatal(err)
	}
}

// secondAgentPlan is the plan of two agents of the role implementer, no step keyed.
var secondAgentPlan = []string{"implementer", "reviewer", "implementer"}

// secondAgent is the name record.NameAgents gives the agent of step 3 of secondAgentPlan and of
// roleTwiceUnkeyedPlan: the role implementer is the name of the agent of step 1.
const secondAgent claim.Agent = "implementer-2"

// agentWorker is the claimant of the agent named agent on the walk's issue, whose first step is of
// role: a name no role has, as `implementer-2`, is a claim of its own, which workerOf, the claimant
// of a role's own name, does not reach. As workerOf's, it is the one already registered, or the
// launch the daemon makes now, registered and ready under a session of its own, its shim counting
// the agent's calls (dialCountingShim).
func (r *stepRecordsRig) agentWorker(agent claim.Agent, role claim.Role) *stepClaimant {
	t := r.t
	t.Helper()
	token, err := claim.AgentToken(r.project, r.key, agent)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := r.claims[token]; ok {
		return c
	}
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r, token: token, issue: r.key, tree: r.key, role: role, session: "ses_" + string(agent) + "_" + randomSuffix(t)[:6], model: stepRecordsModel,
		setModel: stepRecordsModel, bootToken: launch.BootToken, sh: dialCountingShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.secret = c.register(launch.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[token] = c
	return c
}

// walkSecondAgent gives the walk's issue steps, `implementer reviewer implementer` with or without
// a key on step 1, and walks it to done: the implementer's completion; the reviewer's report and an
// approving review; step 3, the launch of `…-implementer-2`, the second agent, as implementer and
// resuming no session, whose task names the reports of steps 1 and 2; the retro beside the merge,
// which `…-implementer-2` runs as the agent of the task's last implementer's step; and the merge.
// `…-implementer` and `…-implementer-2` must each be launched once. It answers the records of
// steps 1 to 3 once each is read ended.
func (r *ownerStepsRig) walkSecondAgent(steps []string) []stepRecordRead {
	t := r.t
	t.Helper()
	r.givePlan(steps...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("APPROVED", phase.Implementing)
	second := r.agentWorker(secondAgent, claim.RoleImplementer)
	launches := launchesOf(r.rt, second.token)
	if len(launches) != 1 {
		t.Fatalf("the daemon launched %s %d times, want once", second.token, len(launches))
	}
	if spec := launches[0].Spec; spec.Role != claim.RoleImplementer || spec.ResumeSessionFile != "" {
		t.Fatalf("the daemon launched %s as %s resuming %q, want it as implementer resuming no session", second.token, spec.Role, spec.ResumeSessionFile)
	}
	third := second.takeTask()
	for _, says := range []string{" Step 3 of 3: " + steps[2] + ".", " Step 1 (" + steps[0] + ") reported: implement version 1.",
		" Step 2 (" + steps[1] + ") reported: review version 1."} {
		if !strings.Contains(third, says) {
			t.Fatalf("step 3's task is %q, want it to say %q", third, says)
		}
	}
	r.finish(second, "implement", implementCompletion, r.lastStepInto())
	second.take()
	rating := stepRecordsRating
	r.finish(second, "", r.retroCompletion(&rating), phase.Merging)
	r.merge()
	for _, c := range []*stepClaimant{implementer, second} {
		if launches := launchesOf(r.rt, c.token); len(launches) != 1 {
			t.Fatalf("%s was launched %d times, want once: steps 1 and 3 are two agents' and no step relaunches either", c.token, len(launches))
		}
	}
	return r.runsRecorded([]stepRun{{1, 1}, {2, 1}, {3, 1}})
}

// secondAgentHolds says whether the records of steps 1 to 3 of walkSecondAgent name three agents,
// each in a session of its own: step 1 `…-implementer`, step 2 `…-reviewer` and step 3
// `…-implementer-2`. The error names the first record that does not.
func secondAgentHolds(r *ownerStepsRig, records []stepRecordRead) error {
	second, err := claim.AgentToken(r.project, r.key, secondAgent)
	if err != nil {
		return err
	}
	want := []claim.Token{r.token(claim.RoleImplementer), r.token(claim.RoleReviewer), second}
	for place, got := range records {
		if got.Agent != string(want[place]) {
			return fmt.Errorf("step %d names agent %q, want %s", place+1, got.Agent, want[place])
		}
		for earlier := range place {
			if got.Session == records[earlier].Session {
				return fmt.Errorf("steps %d and %d name one session %q, want each step's agent in a session of its own", earlier+1, place+1, got.Session)
			}
		}
	}
	return nil
}
