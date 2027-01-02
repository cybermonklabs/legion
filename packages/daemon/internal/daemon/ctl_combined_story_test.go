package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	ctlCombinedListed    = "test-provider/listed"
	ctlCombinedRetired   = "test-provider/retired"
	ctlCombinedLaterRole = claim.Role("auditor")
	ctlCombinedBuild     = "build"
	ctlCombinedTest      = "test"
	ctlCombinedLater     = "check"
	ctlCombinedQuiet     = 50 * time.Hour
	ctlCombinedSweep     = 100 * time.Millisecond
)

type ctlCombinedRig struct {
	*tasksRig
	client   *dispatch.HTTPClient
	artifact string
	base     string
}

type ctlCombinedOpen struct {
	build ctlCombinedTaskAgent
	test  ctlCombinedTaskAgent
}

type ctlCombinedTaskAgent struct {
	attestationTask
}

type ctlCombinedTrace struct {
	build ctlCombinedTaskAgent
	test  ctlCombinedTaskAgent
}

func newCtlCombinedRig(t *testing.T, configure ...func(*tasksRig)) *ctlCombinedRig {
	t.Helper()
	rig := &ctlCombinedRig{}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.cfg.Models = []string{ctlCombinedListed}
		// Deaths with work outstanding share this budget (task_launch_observation.go:95), so the tester's
		// first death stays under it and the failed launches after its restart spend it.
		r.cfg.LaunchFailureLimit = 2
		r.repo.Commit(t, "main", map[string]string{repositoryRolePath(ctlCombinedLaterRole): ctlCombinedRoleFile(ctlCombinedListed)},
			"Define the repository auditor")
		previous := r.tune
		r.tune = func(o *overrides) {
			if previous != nil {
				previous(o)
			}
			o.orphanSweep = ctlCombinedSweep
		}
		for _, extra := range configure {
			extra(r)
		}
	})
	rig.tasksRig, rig.client, rig.base = r, client, r.repo.Head(t, "main")
	rig.artifact = r.document("plan.md", ctlCombinedPlan(r.key))
	if status, body := r.registerPlan(rig.artifact, 1); status != http.StatusOK {
		t.Fatalf("select the story's plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	return rig
}

func ctlCombinedRoleFile(model string) string {
	return "---\ntype: testing\nmodel: " + model + "\n---\nAudit the build.\n"
}

func ctlCombinedPlan(issue string) string {
	return fmt.Sprintf(`:::plan_task{#%[2]s role="implementer" merges="false" workspace="worktree"}
Build the change.
:::

:::plan_task{#%[3]s role="tester" merges="false" workspace="worktree"}
Check the revision the build starts from.
:::

:::plan_task{#%[4]s role=%[5]q needs=%[1]q merges="false" workspace="worktree"}
Audit the build.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-"+ctlCombinedBuild, ctlCombinedBuild, ctlCombinedTest, ctlCombinedLater, string(ctlCombinedLaterRole))
}

// ctlCombinedTake takes the tester's task first and ends its turn, then the implementer's, whose
// turn stays open: the implementer is the quiet agent of the story.
func (r *ctlCombinedRig) ctlCombinedTake() ctlCombinedOpen {
	r.t.Helper()
	test := takeAttestationTask(r.tasksRig, r.client, ctlCombinedTest, claim.RoleTester, r.base, 0)
	test.worker.endTurn()
	build := takeAttestationTask(r.tasksRig, r.client, ctlCombinedBuild, claim.RoleImplementer, r.base, 0)
	requireTaskNotStarted(r.tasksRig, readTypedPlan(r.t, r.client, r.key), ctlCombinedLater)
	if build.worker.token == test.worker.token {
		r.t.Fatalf("the two ready tasks share one claim %s", build.worker.token)
	}
	return ctlCombinedOpen{build: ctlCombinedTaskAgent{build}, test: ctlCombinedTaskAgent{test}}
}

func ctlCombinedStory(r *ctlCombinedRig, open ctlCombinedOpen) ctlCombinedTrace {
	r.t.Helper()
	r.ctlCombinedQuietPastTheDeadlines(open.build)
	r.ctlCombinedLossThenFailedLaunch(open.build, open.test)
	r.ctlCombinedBacklogAndResume(open.build)
	build := takeAttestationTask(r.tasksRig, r.client, ctlCombinedBuild, claim.RoleImplementer, r.base, 0)
	r.t.Logf("after the resume: build %+v %+v", build.start, build.saved)
	if build.start.Run == open.build.start.Run || build.worker.token != open.build.worker.token {
		r.t.Fatalf("the build after the resume runs attempt %s on %s, want a new attempt on %s", build.start.Run, build.worker.token, open.build.worker.token)
	}
	again := takeAttestationTask(r.tasksRig, r.client, ctlCombinedTest, claim.RoleTester, r.base, 0)
	r.t.Logf("after the resume: test %+v %+v", again.start, again.saved)
	return ctlCombinedTrace{build: ctlCombinedTaskAgent{build}, test: ctlCombinedTaskAgent{again}}
}

func (r *ctlCombinedRig) ctlCombinedFence(token claim.Token) int64 {
	r.t.Helper()
	var fence int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `select stopped_start_row from claims where token = $1`, string(token)).Scan(&fence); err != nil {
		r.t.Fatalf("read the start fence of %s: %v", token, err)
	}
	return fence
}

// A person moves this issue to Backlog while the quiet implementer is in its turn: the launcher
// stops its process. The person's todo resumes the issue. A start queued before the stop, run
// after the resume, starts nothing, and the report of the launch from before the stop is refused.
func (r *ctlCombinedRig) ctlCombinedBacklogAndResume(build ctlCombinedTaskAgent) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	token := build.worker.token
	from := len(r.rt.Calls())
	r.ended[token] = true
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	var stopped supervise.Claim
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the Backlog move to end the quiet implementer's turn", func() bool {
		stopped = r.ctlCombinedClaim(token)
		return stopped.State != supervise.StateWorking
	})
	testwait.Holds(5*time.Second, testwait.Poll, func() bool { return ctlCombinedStops(r, token, from) > 0 })
	stops := ctlCombinedStops(r, token, from)
	t.Logf("the Backlog move: the launcher ended the implementer's process %d times", stops)
	if stops == 0 {
		t.Fatalf("the person's Backlog move ended the quiet implementer as %s: Stop calls = 0, want 1 (the launcher's stop or release of its process)", stopped.State)
	}
	build.worker.closeConn()
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *build.saved.ProcessLocator})
	r.waitPhaseOf(r.key, phase.Done)
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool { return r.ctlCombinedFence(token) > 0 }) {
		t.Fatalf("the person's Backlog move left the implementer's start fence at %d, want the stop's release row", r.ctlCombinedFence(token))
	}
	fence := r.ctlCombinedFence(token)
	t.Logf("the Backlog move: implementer %s, fence %d", r.ctlCombinedClaim(token).State, fence)

	resumed := len(r.rt.Calls())
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the re-admission of the issue on its person's todo", func() bool {
		got, ok := r.d.state().Issues[r.key]
		return ok && got.Phase != phase.Done
	})
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the architect's launch on the issue's todo", func() bool {
		return len(launchesSince(r.rt, architect.token, resumed)) > 0
	})
	architect.attach(lastLaunch(t, r.rt, architect.token))

	// The start the implementer was owed before the stop, at the issue's current generation: its
	// outbox row is below the stop's fence.
	generation := readIssue(t, r.st.Pool(), r.key).GenerationOf("start", claim.RoleImplementer)
	payload, err := json.Marshal(record.SuperviseRequest{Op: "start", Tree: r.key, Role: claim.RoleImplementer, Claim: token,
		Generation: generation, Phase: phase.Implementing, Task: "Build the change."})
	if err != nil {
		t.Fatal(err)
	}
	var row int64
	if err := r.st.Pool().QueryRow(ctx, `select s from generate_series($1::bigint - 1, 1, -1) s
		where not exists (select 1 from outbox where id = s) limit 1`, fence).Scan(&row); err != nil {
		t.Fatalf("find a free outbox row below the fence %d: %v", fence, err)
	}
	if _, err := r.st.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'supervise', $2, $3::jsonb, 0, now(), '')`, row, r.key, payload); err != nil {
		t.Fatalf("queue the start from before the stop at row %d: %v", row, err)
	}
	finished := testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		var left int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from outbox where id = $1`, row).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0
	})
	if !finished {
		t.Fatalf("the start queued before the Backlog move (row %d, below the stop's fence %d) is still queued after the resume, want it finished", row, fence)
	}
	workflow := readTypedPlan(t, r.client, r.key)
	bound := 0
	if slot := typedPlanSlot(t, workflow, ctlCombinedBuild); slot.Attempt != "" && slot.Attempt != build.start.Run {
		bound = len(attestationAttempt(t, workflow, slot.Attempt).Launches)
	}
	if started := len(launchesSince(r.rt, token, resumed)); started > bound {
		t.Fatalf("the start queued before the Backlog move (row %d, below the stop's fence %d) started the implementer: %d process starts after the resume for %d Dispatch launches of the new attempt; want only current launches",
			row, fence, started, bound)
	}
	receipt, err := build.send(t, r.client, report.Facts{Summary: "Built before the stop.", Commit: r.base, Body: "{}"})
	current := typedPlanSlot(t, readTypedPlan(t, r.client, r.key), ctlCombinedBuild)
	if err == nil && receipt.Status != "historical" || current.Attempt == build.start.Run {
		t.Fatalf("Dispatch took the report of the implementer's launch from before the Backlog move after the resume as %+v (%v), current attempt %s; want it refused or kept as history beside a new attempt",
			receipt, err, current.Attempt)
	}
	approveTypedPlan(r.tasksRig)
}

func (r *ctlCombinedRig) ctlCombinedClaim(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.t.Context(), token)
	if err != nil || !found {
		r.t.Fatalf("read the claim %s: found %t, %v", token, found, err)
	}
	return c
}

func ctlCombinedStops(r *ctlCombinedRig, token claim.Token, from int) int {
	n := 0
	for _, call := range r.rt.Calls()[from:] {
		if call.Method == "Stop" && call.Locator.Claim == token || call.Method == "Release" && call.Released.Claim == token {
			n++
		}
	}
	return n
}

// The implementer's turn stays open while its last turn start and its last step move back past
// both deadlines the daemon once had for a silent worker. The sweeps run every 100ms and read the
// claims from the store, as they do in production.
func (r *ctlCombinedRig) ctlCombinedQuietPastTheDeadlines(build ctlCombinedTaskAgent) {
	t := r.t
	t.Helper()
	token := build.worker.token
	quiet := time.Now().Add(-ctlCombinedQuiet)
	from := len(r.rt.Calls())
	if _, err := r.st.Pool().Exec(t.Context(), `update claims set last_turn_start = $2, last_turn_end = $3 where token = $1`,
		string(token), quiet, quiet.Add(-time.Hour)); err != nil {
		t.Fatalf("move the implementer's last turn back %s: %v", ctlCombinedQuiet, err)
	}
	if _, err := r.st.PutClaimStep(t.Context(), token, supervise.StepRecord{At: quiet, TurnStartedAt: quiet, Tool: "bash",
		CallID: "toolu_ctl_combined_quiet", StartedAt: quiet}); err != nil {
		t.Fatalf("record the implementer's last step %s ago: %v", ctlCombinedQuiet, err)
	}
	swept := len(r.rt.CallsOf("ReconcileOrphans"))
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "three sweeps over the quiet implementer", func() bool {
		return len(r.rt.CallsOf("ReconcileOrphans")) >= swept+3
	})
	if stops := ctlCombinedStops(r, token, from); stops != 0 {
		t.Fatalf("the sweeps asked the runtime %d times to Stop the worker 50 hours after its last step, want never", stops)
	}
	c := r.ctlCombinedClaim(token)
	if c.State != supervise.StateWorking || c.Locator == nil || c.Locator.Incarnation != build.saved.ProcessLocator.Incarnation ||
		c.Session != build.saved.Session || c.Generation != build.saved.ProcessGeneration {
		t.Fatalf("the quiet implementer after the sweeps = %s on %q at generation %d, locator %+v; want it working on %q in process %s of generation %d",
			c.State, c.Session, c.Generation, c.Locator, build.saved.Session, build.saved.ProcessLocator.Incarnation, build.saved.ProcessGeneration)
	}
	t.Logf("quiet implementer: last turn start %v after the sweeps", c.LastTurnStart)
}

// ctlCombinedEnd ends the agent's process as its pod would: the rig's agent goes, the runtime
// sees the process gone.
func (r *ctlCombinedRig) ctlCombinedEnd(a attestationTask) {
	r.t.Helper()
	r.ended[a.worker.token] = true
	if err := r.rt.Stop(r.t.Context(), *a.saved.ProcessLocator); err != nil {
		r.t.Fatalf("end the process of %s: %v", a.worker.token, err)
	}
	a.worker.closeConn()
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *a.saved.ProcessLocator})
}

func (r *ctlCombinedRig) ctlCombinedLossThenFailedLaunch(build, test ctlCombinedTaskAgent) ctlCombinedTaskAgent {
	t := r.t
	t.Helper()
	token := test.worker.token
	launches := launchesOfToken(r.rt, token)
	r.ctlCombinedEnd(test.attestationTask)
	var died supervise.Claim
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to see the tester's first process end", func() bool {
		died = r.ctlCombinedClaim(token)
		return died.State == supervise.StateFailed || died.State == supervise.StateExhausted ||
			launchesOfToken(r.rt, token) > launches ||
			died.ProcessEnded.Generation == test.saved.ProcessGeneration && died.ProcessEnded.Incarnation == test.saved.ProcessLocator.Incarnation
	})
	if died.State == supervise.StateFailed || died.State == supervise.StateExhausted {
		t.Fatalf("launch 1 death: state=%s generation=%d end=%+v, want queued with observed end of generation %d incarnation %s",
			died.State, died.Generation, died.ProcessEnded, test.saved.ProcessGeneration, test.saved.ProcessLocator.Incarnation)
	}

	// The one restart the end authorizes gives the tester its own task at once, while the
	// implementer's quiet turn stays open.
	var prompted []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		r.attach(claim.RoleTester)
		c, ok := r.claims[token]
		return ok && !r.ended[token] && len(c.prompts) > 0
	}) {
		t.Fatalf("the tester was prompted %v while the implementer's turn was open, want its own task at once, once", prompted)
	}
	again := takeAttestationTask(r.tasksRig, r.client, ctlCombinedTest, claim.RoleTester, r.base, 0)
	if again.worker.token != token || again.start.Run != test.start.Run || again.saved.Session != test.saved.Session ||
		again.saved.ProcessGeneration <= test.saved.ProcessGeneration || launchesOfToken(r.rt, token) != launches+1 {
		t.Fatalf("the tester's restart = %+v at %+v after %d launches, want one more launch of %s in attempt %s and session %q past generation %d",
			again.saved, again.start, launchesOfToken(r.rt, token)-launches, token, test.start.Run, test.saved.Session, test.saved.ProcessGeneration)
	}
	if c := r.ctlCombinedClaim(build.worker.token); c.State != supervise.StateWorking || c.Locator == nil ||
		c.Locator.Incarnation != build.saved.ProcessLocator.Incarnation {
		t.Fatalf("the implementer while the tester restarted = %s, locator %+v; want it in its own turn in process %s",
			c.State, c.Locator, build.saved.ProcessLocator.Incarnation)
	}
	again.worker.endTurn()

	r.ended[token] = true
	again.worker.closeConn()
	r.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone}, fake.ProbeResult{Kind: runtime.Gone}, fake.ProbeResult{Kind: runtime.Gone},
		fake.ProbeResult{Kind: runtime.Gone}, fake.ProbeResult{Kind: runtime.Gone}, fake.ProbeResult{Kind: runtime.Gone})
	gone := map[string]bool{}
	var failed supervise.Claim
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the tester's launch after its restart to fail", func() bool {
		failed = r.ctlCombinedClaim(token)
		if failed.State == supervise.StateExhausted || failed.State == supervise.StateFailed {
			return true
		}
		if loc := failed.Locator; loc != nil && !gone[loc.Incarnation] {
			gone[loc.Incarnation] = true
			r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *loc})
		}
		return false
	})
	if failed.State != supervise.StateExhausted || failed.Failure == "" ||
		(failed.FailureCause != supervise.CauseDied && failed.FailureCause != supervise.CauseNeverRegistered) {
		t.Fatalf("the tester's failed launch left the claim %s with failure %s %q, want it exhausted by a launch whose process never registered",
			failed.State, failed.FailureCause, failed.Failure)
	}
	t.Logf("the tester's failed launch: %s %q after %d launches", failed.FailureCause, failed.Failure, launchesOfToken(r.rt, token)-launches)
	var view api.ClaimView
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon's state view of the failed launch", func() bool {
		held, ok := r.d.state().Issues[r.key].Claims[token]
		view = held.Claim
		return ok && view.State == string(api.ClaimExhausted)
	})
	if view.InTurn == nil || *view.InTurn || view.PendingTask != nil || view.Failure == nil || view.Failure.Cause != failed.FailureCause {
		t.Fatalf("the daemon's state view of the failed launch = %+v, want it exhausted, in no turn, with no pending task and its failure", view)
	}

	workflow := readTypedPlan(t, r.client, r.key)
	slot := typedPlanSlot(t, workflow, ctlCombinedTest)
	attempt := attestationAttempt(t, workflow, test.start.Run)
	current := slices.IndexFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == again.start.Launch })
	if slot.Attempt != test.start.Run || !attempt.Current || attempt.Report != nil || current < 0 ||
		slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number > again.start.Launch && l.Session != "" }) {
		t.Fatalf("Dispatch after the failed launch holds slot %+v and attempt %+v, want attempt %s current with launch %d its last bound launch and no report",
			slot, attempt, test.start.Run, again.start.Launch)
	}
	t.Logf("Dispatch after the failed launch: launches %+v", attempt.Launches)
	return ctlCombinedTaskAgent{again}
}

func TestTheIssueKeepsItsAgentsThroughLossSilenceABacklogMoveAndADispatchOutage(t *testing.T) {
	t.Parallel()
	r := newCtlCombinedRig(t)
	ctlCombinedStory(r, r.ctlCombinedTake())
}
