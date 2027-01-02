package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	ctlCombinedBound     = 20 * time.Second
)

type ctlCombinedRig struct {
	*tasksRig
	client   *dispatch.HTTPClient
	artifact string
	base     string
	gate     *ctlCombinedGate
}

type ctlCombinedGate struct {
	mu      sync.Mutex
	armed   bool
	refused map[string]int
}

func (g *ctlCombinedGate) set(armed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.armed = armed
}

func (g *ctlCombinedGate) refuses(attempt string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.armed {
		g.refused[attempt]++
	}
	return g.armed
}

func (g *ctlCombinedGate) refusedOf(attempt string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refused[attempt]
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
	check ctlCombinedTaskAgent
}

func newCtlCombinedRig(t *testing.T, configure ...func(*tasksRig)) *ctlCombinedRig {
	t.Helper()
	rig := &ctlCombinedRig{gate: &ctlCombinedGate{refused: map[string]int{}}}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.cfg.Models = []string{ctlCombinedListed, ctlCombinedRetired}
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
		target, err := url.Parse(r.dispatch.base)
		if err != nil {
			t.Fatal(err)
		}
		forward := httputil.NewSingleHostReverseProxy(target)
		runs := "/api/v2/issues/" + r.key + "/runs/"
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			path, ofIssue := strings.CutPrefix(req.URL.Path, runs)
			attempt, launch, confirmation := strings.Cut(path, "/launches/")
			if req.Method != http.MethodPut || !ofIssue || !confirmation || launch == "" || strings.Contains(launch, "/") ||
				!rig.gate.refuses(attempt) {
				forward.ServeHTTP(w, req)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"DISPATCH_UNAVAILABLE","message":"Dispatch is unavailable"}`)
		}))
		t.Cleanup(proxy.Close)
		r.dispatch.acceptProofsAt(proxy.URL)
		r.cfg.DispatchURL = proxy.URL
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
	return ctlCombinedPlanOf(issue, "Audit the build.", "")
}

func ctlCombinedPlanOf(issue, audit, model string) string {
	attributes := ""
	if model != "" {
		attributes = fmt.Sprintf(" model=%q", model)
	}
	return fmt.Sprintf(`:::plan_task{#%[2]s role="implementer" merges="false" workspace="worktree"}
Build the change.
:::

:::plan_task{#%[3]s role="tester" merges="false" workspace="worktree"}
Check the revision the build starts from.
:::

:::plan_task{#%[4]s role=%[5]q needs=%[1]q%[6]s merges="false" workspace="worktree"}
%[7]s
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-"+ctlCombinedBuild, ctlCombinedBuild, ctlCombinedTest, ctlCombinedLater, string(ctlCombinedLaterRole),
		attributes, audit)
}

func ctlCombinedPlanWithout(issue string) string {
	plan, _, _ := strings.Cut(ctlCombinedPlan(issue), ":::plan_task{#"+ctlCombinedLater+" ")
	return plan
}

func (r *ctlCombinedRig) ctlCombinedLaterSlot(view dispatch.WorkflowSnapshot) dispatch.WorkflowTaskSlot {
	for _, slot := range view.Tasks {
		if slot.ID == ctlCombinedLater && !slot.Cancelled {
			return slot
		}
	}
	return dispatch.WorkflowTaskSlot{}
}

func (r *ctlCombinedRig) ctlCombinedTakeLater() attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the later task's prompt", func() bool {
		r.attach(ctlCombinedLaterRole)
		for _, c := range r.claims {
			if c.issue != r.key || c.role != ctlCombinedLaterRole {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				body, _, _ = strings.Cut(body, "\n")
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.BindingID != p.DeliveryID {
					t.Fatalf("the later task's delivery lacks its launch identity: %+v (%v)", p, err)
				}
				view := readTypedPlan(t, r.client, r.key)
				attempt, slot := attestationAttempt(t, view, identity.Run), r.ctlCombinedLaterSlot(view)
				if attempt.Definition.ID != ctlCombinedLater || !attempt.Current || slot.Attempt != identity.Run {
					t.Fatalf("the later task's prompt names attempt %+v, want the current attempt of slot %+v", attempt, slot)
				}
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
					t.Fatalf("the later task's prompt lacks its exact saved process: %+v (%v)", saved, err)
				}
				task.worker, task.start, task.saved, task.message, received = c, identity, saved, p.Message, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	return task
}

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
	trace := ctlCombinedTrace{build: ctlCombinedTaskAgent{build}, test: ctlCombinedTaskAgent{again}}
	trace.test = r.ctlCombinedRoleGoneAtBoot(trace)
	r.ctlCombinedModelGoneAtBoot(trace)
	r.ctlCombinedCorrectInPlace(4)
	trace.check = r.ctlCombinedOutage(trace, 5)
	return trace
}

func (r *ctlCombinedRig) ctlCombinedFence(token claim.Token) int64 {
	r.t.Helper()
	var fence int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `select stopped_start_row from claims where token = $1`, string(token)).Scan(&fence); err != nil {
		r.t.Fatalf("read the start fence of %s: %v", token, err)
	}
	return fence
}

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

	payload, err := json.Marshal(record.SuperviseRequest{Op: "start", Tree: r.key, Role: claim.RoleImplementer, Claim: token,
		Generation: readIssue(t, r.st.Pool(), r.key).GenerationOf("start", claim.RoleImplementer), Task: "Build the change."})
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
	finished := testwait.Holds(ctlCombinedBound, testwait.Poll, func() bool {
		var left int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from outbox where id = $1`, row).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0
	})
	beyond := func() int {
		workflow := readTypedPlan(t, r.client, r.key)
		bound := 0
		if slot := typedPlanSlot(t, workflow, ctlCombinedBuild); slot.Attempt != "" && slot.Attempt != build.start.Run {
			bound = len(attestationAttempt(t, workflow, slot.Attempt).Launches)
		}
		return len(launchesSince(r.rt, token, resumed)) - bound
	}
	testwait.Holds(time.Second, testwait.Poll, func() bool { return beyond() > 0 })
	if started := beyond(); !finished || started > 0 {
		t.Fatalf("the start queued before the Backlog move (row %d, below the stop's fence %d) started the implementer %d times after the resume and finished %t; want no start, finished",
			row, fence, started, finished)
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
	for range 6 {
		if seen, err := r.rt.Probe(t.Context(), runtime.Locator{Claim: token, Incarnation: "ctl-combined-unscripted"}); err != nil || seen.Kind != runtime.Gone {
			break
		}
	}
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

func (r *ctlCombinedRig) ctlCombinedBoot() int {
	r.t.Helper()
	from := len(r.rt.Calls())
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		c.reconnect()
	}
	return from
}

func (r *ctlCombinedRig) ctlCombinedStarts(from int) []string {
	var started []string
	for _, call := range r.rt.Calls()[from:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key {
			started = append(started, fmt.Sprintf("%s %s", call.Spec.Role, call.Spec.Claim))
		}
	}
	return started
}

func (r *ctlCombinedRig) ctlCombinedSelect(version int, markdown string) {
	r.t.Helper()
	if edited := r.upload("plan.md", markdown, r.live(r.artifact).Token).id; edited != r.artifact {
		r.t.Fatalf("version %d of the plan wrote document %s, want %s", version, edited, r.artifact)
	}
	if status, body := r.registerPlan(r.artifact, version); status != http.StatusOK {
		r.t.Fatalf("select version %d of the story's plan = %d %s, want 200", version, status, body)
	}
}

func (r *ctlCombinedRig) ctlCombinedTold() ([]record.Notice, int) {
	t := r.t
	t.Helper()
	var told []record.Notice
	for _, message := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))) {
		var notice record.Notice
		if message.Message != "worker-died on "+r.key || json.Unmarshal([]byte(message.Payload), &notice) != nil || notice.Role != ctlCombinedLaterRole {
			continue
		}
		told = append(told, notice)
	}
	controller := notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))
	copies := 0
	r.notices.mu.Lock()
	for _, message := range slices.Concat(r.notices.accepted, r.notices.refused) {
		if message.Topic == controller && strings.Contains(message.Payload, string(ctlCombinedLaterRole)) {
			copies++
		}
	}
	r.notices.mu.Unlock()
	var queued int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and strpos(payload::text, $2) > 0`,
		string(record.OutboxKindControllerNotice), string(ctlCombinedLaterRole)).Scan(&queued); err != nil {
		t.Fatalf("count the controller notices of the later task: %v", err)
	}
	return told, copies + queued
}

func (r *ctlCombinedRig) ctlCombinedArchitectTold(want int, reason string) {
	t := r.t
	t.Helper()
	var told []record.Notice
	var copies int
	testwait.Holds(ctlCombinedBound, testwait.Poll, func() bool {
		told, copies = r.ctlCombinedTold()
		return len(told) >= want
	})
	if len(told) != want || copies != 0 || told[want-1].Failure == nil || told[want-1].Failure.Cause != string(supervise.CauseLaunchRefused) ||
		!strings.Contains(told[want-1].Failure.Detail, reason) {
		t.Fatalf("the architect was told of %d failed %s launches %+v and the controller got %d copies; want notice %d to name %q and no controller copy",
			len(told), ctlCombinedLaterRole, told, copies, want, reason)
	}
}

func (r *ctlCombinedRig) ctlCombinedRefused(reason, previous string) string {
	t := r.t
	t.Helper()
	var attempt string
	var failed supervise.Claim
	refused := testwait.Holds(ctlCombinedBound, testwait.Poll, func() bool {
		slot := r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key))
		if slot.Attempt == "" || slot.Attempt == previous {
			return false
		}
		launch, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return false
		}
		c, held, err := r.st.ReadClaim(t.Context(), launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		attempt, failed = slot.Attempt, c
		return held && c.State == supervise.StateExhausted && strings.Contains(c.Failure, reason)
	})
	if !refused || failed.FailureCause != supervise.CauseLaunchRefused || launchesOfToken(r.rt, failed.Token) != 0 {
		t.Fatalf("the later task's launch of attempt %q left its claim %s with failure %s %q after %d process starts; want it exhausted before any process as launch_refused naming %q",
			attempt, failed.State, failed.FailureCause, failed.Failure, launchesOfToken(r.rt, failed.Token), reason)
	}
	return attempt
}

func (r *ctlCombinedRig) ctlCombinedKept(stage string, booted int, agents ...ctlCombinedTaskAgent) {
	t := r.t
	t.Helper()
	for _, a := range agents {
		c := r.ctlCombinedClaim(a.worker.token)
		if c.Locator == nil || c.Locator.Incarnation != a.saved.ProcessLocator.Incarnation || c.Generation != a.saved.ProcessGeneration ||
			len(launchesSince(r.rt, a.worker.token, booted)) != 0 {
			t.Fatalf("%s: the %s is %s at generation %d with locator %+v after %d starts since the boot, want its process %s of generation %d from before the boot",
				stage, a.worker.role, c.State, c.Generation, c.Locator, len(launchesSince(r.rt, a.worker.token, booted)),
				a.saved.ProcessLocator.Incarnation, a.saved.ProcessGeneration)
		}
	}
}

func (r *ctlCombinedRig) ctlCombinedRoleGoneAtBoot(trace ctlCombinedTrace) ctlCombinedTaskAgent {
	t := r.t
	t.Helper()
	build, test := trace.build, trace.test
	head := r.repo.Commit(t, "ctl-combined-build", map[string]string{"build.txt": "the built change\n"}, "Build the change")
	r.d.stop()
	build.submit(t, r.client, report.Facts{Summary: "Built the change.", Commit: head, Body: "{}"})
	dir := t.TempDir()
	r.git.Run(dir, "git", "clone", "--quiet", "--branch", "main", r.repo.Dir(), ".")
	r.git.Run(dir, "git", "rm", "--quiet", "--", repositoryRolePath(ctlCombinedLaterRole))
	r.git.Run(dir, "git", "commit", "--quiet", "-m", "Remove the repository auditor")
	r.git.Run(dir, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
	booted := r.ctlCombinedBoot()
	reason := fmt.Sprintf("task role %q is undefined for %s", ctlCombinedLaterRole, r.key)
	attempt := r.ctlCombinedRefused(reason, "")
	r.ctlCombinedArchitectTold(1, reason)
	r.ctlCombinedKept("the boot without the auditor role", booted, build, test)
	build.worker.endTurn()
	t.Logf("the boot without the auditor role: attempt %s refused", attempt)

	r.ctlCombinedEnd(test.attestationTask)
	relaunched := testwait.Holds(ctlCombinedBound, testwait.Poll, func() bool { return len(launchesSince(r.rt, test.worker.token, booted)) > 0 })
	if started := r.ctlCombinedStarts(booted); !relaunched || len(started) != 1 {
		t.Fatalf("after the boot the runtime started %v, want the implementer of before the boot and the tester alone", started)
	}
	again := takeAttestationTask(r.tasksRig, r.client, ctlCombinedTest, claim.RoleTester, r.base, 0)
	if again.worker.token != test.worker.token || again.start.Run != test.start.Run || again.saved.Session != test.saved.Session {
		t.Fatalf("the tester after the boot = %+v at %+v, want attempt %s in session %q", again.saved, again.start, test.start.Run, test.saved.Session)
	}
	r.ctlCombinedArchitectTold(1, reason)
	return ctlCombinedTaskAgent{again}
}

func (r *ctlCombinedRig) ctlCombinedHeld(stage string, from int, writer ctlCombinedTaskAgent, previous string) string {
	t := r.t
	t.Helper()
	var attempt string
	if !testwait.Holds(ctlCombinedBound, testwait.Poll, func() bool {
		attempt = r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt
		return attempt != "" && attempt != previous && r.gate.refusedOf(attempt) > 0
	}) {
		t.Fatalf("%s: Dispatch was asked to confirm no launch of the later task (attempt %q after %q), so no launch waited for it", stage, attempt, previous)
	}
	refusals := r.gate.refusedOf(attempt)
	wrote := r.repo.Commit(t, "ctl-combined-test", map[string]string{"tested.txt": stage + "\n"}, "Record the tester's progress")
	testwait.Holds(time.Second, testwait.Poll, func() bool { return r.gate.refusedOf(attempt) > refusals })
	c := r.ctlCombinedClaim(writer.worker.token)
	if c.State != supervise.StateWorking || c.Generation != writer.saved.ProcessGeneration || c.Session != writer.saved.Session ||
		c.Locator == nil || c.Locator.Incarnation != writer.saved.ProcessLocator.Incarnation || !c.ProcessEndedAt().IsZero() ||
		c.Pending == nil || c.Pending.ID != writer.start.BindingID {
		t.Fatalf("during the outage: the writer is %s in session %q at generation %d with locator %+v holding %+v, want the same process of generation %d in the same turn (%s)",
			c.State, c.Session, c.Generation, c.Locator, c.Pending, writer.saved.ProcessGeneration, stage)
	}
	stops := 0
	for _, call := range r.rt.Calls()[from:] {
		if call.Method == "Stop" || call.Method == "Release" {
			stops++
		}
	}
	if stops != 0 {
		t.Fatalf("during the outage: the runtime was asked for %d stops of the issue's agents, want none (%s)", stops, stage)
	}
	if started := r.ctlCombinedStarts(from); len(started) != 0 {
		t.Fatalf("the refused confirmation started %d processes %v while Dispatch answered %d confirmations of attempt %s with 503 (%s); want none until Dispatch confirms its launch",
			len(started), started, r.gate.refusedOf(attempt), attempt, stage)
	}
	t.Logf("%s: Dispatch answered %d confirmations of attempt %s with 503 while the writer wrote %s", stage, r.gate.refusedOf(attempt), attempt, wrote)
	return attempt
}

func (r *ctlCombinedRig) ctlCombinedModelGoneAtBoot(trace ctlCombinedTrace) {
	t := r.t
	t.Helper()
	refused := r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt
	r.repo.Commit(t, "main", map[string]string{repositoryRolePath(ctlCombinedLaterRole): ctlCombinedRoleFile(ctlCombinedRetired)},
		"Define the auditor again on a model the deployment is to lose")
	r.ctlCombinedSelect(2, ctlCombinedPlanWithout(r.key))
	r.gate.set(true)
	from := len(r.rt.Calls())
	r.ctlCombinedSelect(3, ctlCombinedPlanOf(r.key, "Audit the build again.", ""))
	held := r.ctlCombinedHeld("the plan that brings the auditor back", from, trace.test, refused)
	r.d.stop()
	r.gate.set(false)
	r.cfg.Models = []string{ctlCombinedListed}
	booted := r.ctlCombinedBoot()
	reason := fmt.Sprintf("task role %q uses unavailable model %q", ctlCombinedLaterRole, ctlCombinedRetired)
	if attempt := r.ctlCombinedRefused(reason, refused); attempt != held {
		t.Fatalf("the boot without the auditor's model refused attempt %s, want the held attempt %s", attempt, held)
	}
	r.ctlCombinedArchitectTold(2, reason)
	r.ctlCombinedKept("the boot without the auditor's model", booted, trace.build, trace.test)
}

func (r *ctlCombinedRig) ctlCombinedCorrectInPlace(version int) int {
	t := r.t
	t.Helper()
	r.repo.Commit(t, "main", map[string]string{repositoryRolePath(ctlCombinedLaterRole): ctlCombinedRoleFile(ctlCombinedListed)},
		"Define the auditor on a model the deployment lists")
	r.ctlCombinedSelect(version, ctlCombinedPlanOf(r.key, "Audit the build again.", ctlCombinedListed))
	r.d.stop()
	booted := r.ctlCombinedBoot()
	slot := r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key))
	t.Logf("the corrected version %d in place: slot %s attempt %s, starts after the boot %v", version, slot.Key, slot.Attempt, r.ctlCombinedStarts(booted))
	return booted
}

func (r *ctlCombinedRig) ctlCombinedOutage(trace ctlCombinedTrace, version int) ctlCombinedTaskAgent {
	t := r.t
	t.Helper()
	refused := r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt
	r.ctlCombinedSelect(version, ctlCombinedPlanWithout(r.key))
	r.gate.set(true)
	from := len(r.rt.Calls())
	r.ctlCombinedSelect(version+1, ctlCombinedPlanOf(r.key, "Audit the build again.", ctlCombinedListed))
	held := r.ctlCombinedHeld("the corrected plan", from, trace.test, refused)
	r.gate.set(false)
	check := r.ctlCombinedTakeLater()
	started := r.ctlCombinedStarts(from)
	if check.start.Run != held || check.start.Launch != 1 || len(started) != 1 || lastLaunch(t, r.rt, check.worker.token).Model != ctlCombinedListed {
		t.Fatalf("after Dispatch answered again the runtime started %v and the later task took attempt %s launch %d, want one start on %s for attempt %s launch 1",
			started, check.start.Run, check.start.Launch, ctlCombinedListed, held)
	}
	launches := attestationAttempt(t, readTypedPlan(t, r.client, r.key), held).Launches
	if len(launches) != 1 || launches[0].Session != check.saved.Session || len(check.worker.prompts) != 0 {
		t.Fatalf("Dispatch holds the launches %+v of the corrected attempt and %d more tasks wait for the later task, want its one confirmed launch in session %q and one task",
			launches, len(check.worker.prompts), check.saved.Session)
	}
	r.ctlCombinedHeldWriter(trace.test)
	if told, copies := r.ctlCombinedTold(); len(told) != 2 || copies != 0 {
		t.Fatalf("after the corrected plan started the later task the architect was told of %d failed launches and the controller got %d copies, want 2 and none", len(told), copies)
	}
	return ctlCombinedTaskAgent{check}
}

func (r *ctlCombinedRig) ctlCombinedHeldWriter(writer ctlCombinedTaskAgent) {
	t := r.t
	t.Helper()
	c := r.ctlCombinedClaim(writer.worker.token)
	if c.State != supervise.StateWorking || c.Locator == nil || c.Locator.Incarnation != writer.saved.ProcessLocator.Incarnation {
		t.Fatalf("after the outage the writer is %s with locator %+v, want it in its turn in process %s", c.State, c.Locator, writer.saved.ProcessLocator.Incarnation)
	}
}

func TestTheIssueKeepsItsAgentsThroughLossSilenceABacklogMoveAndADispatchOutage(t *testing.T) {
	t.Parallel()
	r := newCtlCombinedRig(t)
	ctlCombinedStory(r, r.ctlCombinedTake())
}
