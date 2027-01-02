package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	ciDeliveryPull        = 7
	ciDeliveryBase        = "0e1d2c3b4a5968778695a4b3c2d1e0f90e1d2c3b"
	ciDeliveryWorkingHead = "4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f"
	ciDeliveryFix         = "6d2e8f4a-1b3c-4d5e-8f60-7a8b9c0d1e2f"
	ciDeliveryRound       = "9e3f0a5b-2c4d-4e6f-9071-8b9cad0e1f30"
	ciDeliveryBusyRound   = "af4a1b6c-3d5e-4f70-a182-9cadbe1f2031"
	ciDeliveryReview      = "b05b2c7d-4e6f-4a81-b293-adbecf203142"
	ciDeliveryCheck       = "unit"
	ciDeliveryLintCheck   = "lint"
	ciDeliveryJob         = "unit (linux, race)"
	ciDeliveryLintJob     = "lint (golangci)"
	ciDeliveryLog         = "https://github.com/acme/widgets/actions/runs/8812/job/40217"
	ciDeliveryLintLog     = "https://github.com/acme/widgets/actions/runs/8812/job/40218"
	ciDeliveryChanges     = "review-changes"
	ciDeliveryChangesBody = "The retry loop drops the caller's deadline on the second pass."
)

// TestCIFixReachesTheImplementerAndOneBusyAgentFix follows a CI failure of reported work through
// the daemon. The implementer's own worker is told of it while the test and the review of that work
// still run, and the fix that Dispatch selects starts once, on the implementer's session and pull
// request, with a brief that names the failed check, the commit, the job, its log and the fix
// attempt. An agent busy with another task is told of every failure at once but starts the fix only
// after its turn, as one fix that carries every failed check and the review's finding. A failure
// that arrives while the implementer still works on its attempt starts no second implementation.
func TestCIFixReachesTheImplementerAndOneBusyAgentFix(t *testing.T) {
	t.Parallel()
	t.Run("the implementer hears at once and its one fix starts while the checks still run", ciDeliveryWhileChecksRun)
	t.Run("a busy agent hears every failure at once and later takes one fix that holds them all", ciDeliveryToABusyAgent)
	t.Run("a failure during the implementer's own turn starts no second implementation", ciDeliveryWhileImplementing)
}

func ciDeliveryWhileChecksRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newChecksRig(t, "", "")
	c.w.records, c.w.log = record.NewStore(), quietLogger()
	take, err := c.st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.st.RecordTaskTake(ctx, take, checksBuildAttempt); err != nil {
		t.Fatal(err)
	}
	if take.TeamRun != c.slots["test"].TeamRun {
		t.Fatalf("the implementation was taken in team run %s and the checks in %s, want the issue's one", take.TeamRun, c.slots["test"].TeamRun)
	}
	c.slots["build"] = dispatch.WorkflowTaskSlot{ID: "build", Key: "build", Role: "implementer", TeamRun: take.TeamRun,
		Attempt: checksBuildAttempt, ReadinessRevision: 6, LaunchReady: true}
	c.attempt("build").Definition.PullRequest = ciDeliveryPull
	c.attempt("build").Launches, c.attempt("build").Report = nil, nil
	atHead := func(head string) dispatch.WorkflowSnapshot {
		s := c.snapshot()
		s.PullRequests = []dispatch.WorkflowPull{{Repository: checksRepository, Number: ciDeliveryPull, Head: head, State: "open"}}
		return s
	}

	ciDeliveryLaunch(t, c, atHead(ciDeliveryBase), "build")
	worker := c.saved("build").Claim
	conn := fake.NewConn()
	c.r.conns.Register(worker, conn)
	m := c.machine(worker)
	c.r.sayReady(worker, m)
	ciDeliveryConfirmedOnPull(t, c, "build")
	ciDeliveryLaunch(t, c, atHead(ciDeliveryBase), "build")
	testwait.Returns(t, "the implementation's delivery to settle", m.Wait)
	implementation := c.saved("build")
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != implementation.BindingID || implementation.Session == "" {
		t.Fatalf("the implementer holds %d prompts and launch %+v, want the implementation delivered to its session", len(prompts), implementation)
	}
	if bound := c.client.bindings(checksBuildAttempt); len(bound) == 0 || bound[0].Repository != checksRepository || bound[0].PullRequest != ciDeliveryPull {
		t.Fatalf("Dispatch confirmed the implementation on %+v, want %s#%d", bound, checksRepository, ciDeliveryPull)
	}
	c.attempt("build").Launches[0].Session = implementation.Session
	ciDeliveryTurn(t, m, "the implementation's turn start", supervise.StreamTurnStart{Claim: worker})
	c.attempt("build").Report = &report.Receipt{ID: "build-report", Issue: custodyTestIssue, Run: checksBuildAttempt, Launch: 1,
		Session: implementation.Session, Status: report.Accepted, Facts: report.Facts{Commit: checksHead, Summary: "Built the widget.",
			PullRequest: &report.ResultPullRequest{Repository: checksRepository, Number: ciDeliveryPull}}}
	ciDeliveryTurn(t, m, "the implementation's turn end", supervise.StreamTurnEnd{Claim: worker},
		supervise.StreamPromptResult{Claim: worker, DeliveryID: implementation.BindingID, AgentInvoked: true, Status: "completed"})

	type checker struct {
		key     string
		worker  claim.Token
		machine *supervise.Machine
		conn    *fake.Conn
		bound   int
	}
	var checkers []*checker
	for _, key := range []string{"test", "review"} {
		c.launch(key)
		k := &checker{key: key, worker: c.saved(key).Claim, conn: fake.NewConn()}
		c.r.conns.Register(k.worker, k.conn)
		k.machine = c.machine(k.worker)
		c.r.sayReady(k.worker, k.machine)
		c.confirmed(key)
		c.launch(key)
		testwait.Returns(t, "the "+key+"'s delivery to settle", k.machine.Wait)
		ciDeliveryTurn(t, k.machine, "the "+key+"'s turn start", supervise.StreamTurnStart{Claim: k.worker})
		k.bound = len(c.client.bindings(c.slots[key].Attempt))
		checkers = append(checkers, k)
	}
	if checkers[0].worker == worker || checkers[1].worker == worker || checkers[0].worker == checkers[1].worker {
		t.Fatalf("the implementer, tester and reviewer run on %s, %s and %s, want three agents", worker, checkers[0].worker, checkers[1].worker)
	}
	c.wantRevision("test")
	c.wantRevision("review")
	unsettled := func(when string) {
		t.Helper()
		for _, k := range checkers {
			if a := c.attempt(k.key); a.Report != nil || k.machine.View().State != supervise.StateWorking {
				t.Fatalf("%s the %s holds report %+v and its worker is %s, want it still in its turn", when, k.key, a.Report, k.machine.View().State)
			}
			if prompts := k.conn.Prompts(); len(prompts) != 1 {
				t.Fatalf("%s the %s's worker holds %d prompts, want its own task's alone", when, k.key, len(prompts))
			}
			if bound := len(c.client.bindings(c.slots[k.key].Attempt)); bound != k.bound {
				t.Fatalf("%s Dispatch holds %d confirmations of the %s, want the %d it held when its turn began", when, bound, k.key, k.bound)
			}
		}
	}

	failed := func() dispatch.WorkflowSnapshot {
		s := atHead(checksHead)
		s.Plan.Tasks = []dispatch.WorkflowTask{c.attempt("build").Definition, c.attempt("test").Definition, c.attempt("review").Definition}
		test, review := c.slots["test"], c.slots["review"]
		test.Role, review.Role = "tester", "reviewer"
		s.Tasks = []dispatch.WorkflowTaskSlot{c.slots["build"], test, review}
		s.Checks = []dispatch.WorkflowCheckSet{{Repository: checksRepository, Head: checksHead, Current: true, Serial: 1,
			Checks: []dispatch.WorkflowCheck{{ID: ciDeliveryCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}}
		return s
	}
	if err := c.w.tellTaskCheckFailures(ctx, failed()); err != nil {
		t.Fatal(err)
	}
	wantNotice := "The CI job for check \"" + ciDeliveryCheck + "\" failed for " + checksRepository + "#7 at " + checksHead + "."
	told := func(when string) {
		t.Helper()
		recipients, bodies := ciDeliveryNotices(t, c)
		if len(bodies) != 1 || recipients[0] != string(worker) || !strings.HasPrefix(bodies[0], wantNotice) {
			t.Fatalf("%s the outbox holds notices %q for %q; want one notice beginning %q for the implementer's worker %s alone, none for %s or %s",
				when, bodies, recipients, wantNotice, worker, checkers[0].worker, checkers[1].worker)
		}
	}
	told("once the failure is recorded,")
	unsettled("once the failure is recorded,")

	c.attempt("build").Current = false
	c.attempts = append(c.attempts, dispatch.WorkflowAttempt{ID: ciDeliveryFix, Task: "build", TaskKey: "build", TeamRun: take.TeamRun, Current: true,
		Definition: c.attempt("build").Definition, Previous: checksBuildAttempt, FixCheck: ciDeliveryCheck, FailureRound: ciDeliveryRound})
	fixSlot := c.slots["build"]
	fixSlot.Attempt = ciDeliveryFix
	c.slots["build"] = fixSlot
	selected := func() dispatch.WorkflowSnapshot {
		s := failed()
		s.FailureRounds = []dispatch.WorkflowFailureRound{{ID: ciDeliveryRound, Inputs: []string{checksBuildAttempt},
			Members: []string{ciDeliveryFix, checksTestAttempt, checksReviewAttempt}, Failed: []string{checksBuildAttempt}, Reports: []string{"build-report"}}}
		s.CIFailures = []dispatch.WorkflowCIFailure{{Source: checksBuildAttempt, Fix: ciDeliveryFix, Round: ciDeliveryRound,
			Repository: checksRepository, Head: checksHead, Check: ciDeliveryCheck, Serial: 1, JobName: new(ciDeliveryJob), LogURL: new(ciDeliveryLog)}}
		return s
	}
	if err := c.w.tellTaskCheckFailures(ctx, selected()); err != nil {
		t.Fatal(err)
	}
	told("once Dispatch selects the fix,")
	ciDeliveryLaunch(t, c, selected(), "build")
	testwait.Returns(t, "the fix's delivery to settle", m.Wait)
	fix, found := c.find("build")
	prompts := conn.Prompts()
	if !found || fix.Attempt != ciDeliveryFix || fix.Claim != worker || fix.Session != implementation.Session ||
		len(prompts) != 2 || prompts[1].DeliveryID != fix.BindingID || len(c.r.rt.CallsOf("Spawn")) != 3 {
		t.Fatalf("the fix launched %+v (found %t) with %d prompts on the implementer and %d processes; want it delivered on %s's session %s with no new process",
			fix, found, len(prompts), len(c.r.rt.CallsOf("Spawn")), worker, implementation.Session)
	}
	bound := c.client.bindings(ciDeliveryFix)
	if len(bound) == 0 {
		t.Fatal("Dispatch was asked to confirm no launch of the fix")
	}
	for _, b := range bound {
		if b.Repository != checksRepository || b.PullRequest != ciDeliveryPull || b.Revision != checksHead || b.Session != implementation.Session {
			t.Fatalf("Dispatch confirmed the fix on %+v, want %s#%d at %s on the implementer's session %s",
				bound, checksRepository, ciDeliveryPull, checksHead, implementation.Session)
		}
	}
	unsettled("once the fix is delivered,")

	brief := prompts[1].Message
	briefParagraphWith(t, brief, "CI check "+ciDeliveryCheck+" ", checksRepository, checksHead, ciDeliveryJob, ciDeliveryLog)
	briefParagraphWith(t, brief, "Assigned pull request: "+checksRepository+"#7.")
	briefParagraphWith(t, brief, "Use "+checksRepository+" at revision "+checksHead+".")
	briefParagraphWith(t, brief, wantNotice)
	if run, launch, binding := ciDeliveryIdentity(t, brief); run != ciDeliveryFix || launch != fix.Launch || binding != fix.BindingID {
		t.Fatalf("the fix's brief reports as attempt %s launch %d binding %s, want the fix %s launch %d binding %s:\n%s",
			run, launch, binding, ciDeliveryFix, fix.Launch, fix.BindingID, brief)
	}

	c.attempts[len(c.attempts)-1].Launches = []dispatch.WorkflowLaunch{{Number: fix.Launch, Agent: bound[0].AgentKey, Session: implementation.Session,
		BindingID: fix.BindingID, Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: checksRepository,
			PullRequest: ciDeliveryPull, Revision: checksHead}}}
	if err := c.w.tellTaskCheckFailures(ctx, selected()); err != nil {
		t.Fatal(err)
	}
	ciDeliveryLaunch(t, c, selected(), "build")
	testwait.Returns(t, "the repeated pass to settle", m.Wait)
	told("after the same failure and fix are read again,")
	if again := c.saved("build"); again.BindingID != fix.BindingID || again.Launch != fix.Launch ||
		len(conn.Prompts()) != 2 || len(c.r.rt.CallsOf("Spawn")) != 3 || ciDeliveryLaunchRows(t, c, ciDeliveryFix) != 1 {
		t.Fatalf("a second pass over the same fix left launch %+v, %d prompts, %d processes and %d launch rows; want the one fix launch %+v alone",
			again, len(conn.Prompts()), len(c.r.rt.CallsOf("Spawn")), ciDeliveryLaunchRows(t, c, ciDeliveryFix), fix)
	}
	unsettled("after the same failure and fix are read again,")
}

func ciDeliveryToABusyAgent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newBusyKeyRig(t)

	c.launch("build")
	worker := c.saved("build").Claim
	conn := fake.NewConn()
	c.r.conns.Register(worker, conn)
	m := c.machine(worker)
	c.r.sayReady(worker, m)
	c.confirmed("build")
	c.launch("build")
	testwait.Returns(t, "the build's delivery to settle", m.Wait)
	build := c.saved("build")
	ciDeliveryTurn(t, m, "the build's turn start", supervise.StreamTurnStart{Claim: worker})
	c.passed("build", build.Session)
	ciDeliveryTurn(t, m, "the build's turn end", supervise.StreamTurnEnd{Claim: worker},
		supervise.StreamPromptResult{Claim: worker, DeliveryID: build.BindingID, AgentInvoked: true, Status: "completed"})

	c.launch("docs")
	testwait.Returns(t, "the docs' delivery to settle", m.Wait)
	docs, found := c.find("docs")
	if prompts := conn.Prompts(); !found || docs.Claim != worker || docs.Session != build.Session || len(prompts) != 2 ||
		prompts[1].DeliveryID != docs.BindingID || len(c.r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the docs launched %+v (found %t) with %d prompts and %d processes; want it delivered on %s's session %s",
			docs, found, len(prompts), len(c.r.rt.CallsOf("Spawn")), worker, build.Session)
	}
	ciDeliveryTurn(t, m, "the docs' turn start", supervise.StreamTurnStart{Claim: worker})

	team := c.slots["build"].TeamRun
	reviewTask := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review", Repository: checksRepository}
	c.attempts = append(c.attempts, dispatch.WorkflowAttempt{ID: ciDeliveryReview, Task: "review", TaskKey: "review", TeamRun: team, Current: true,
		Definition: reviewTask, Inputs: []dispatch.WorkflowInput{{Attempt: busyBuildAttempt, Attests: true}},
		Report: &report.Receipt{ID: ciDeliveryChanges, Issue: custodyTestIssue, Run: ciDeliveryReview, Launch: 1, Session: "ses-review-elsewhere",
			Status: report.Accepted, Facts: report.Facts{Commit: checksHead, Verdict: "fail", Summary: "Changes requested on the retry loop.",
				Body: ciDeliveryChangesBody}}})
	c.attempt("build").Current = false
	c.attempts = append(c.attempts, dispatch.WorkflowAttempt{ID: busyBuildFix, Task: "build", TaskKey: "build", TeamRun: team, Current: true,
		Definition: c.attempt("build").Definition, Previous: busyBuildAttempt, FixCheck: ciDeliveryCheck, FailureRound: ciDeliveryBusyRound,
		Findings: []string{ciDeliveryChanges}})
	fixSlot := c.slots["build"]
	fixSlot.Attempt = busyBuildFix
	c.slots["build"] = fixSlot
	failed := func() dispatch.WorkflowSnapshot {
		s := c.snapshot()
		s.Plan.Tasks = []dispatch.WorkflowTask{c.attempt("docs").Definition, c.attempts[len(c.attempts)-1].Definition, reviewTask}
		s.Tasks = []dispatch.WorkflowTaskSlot{withRole(c.slots["build"]), withRole(c.slots["docs"]),
			{ID: "review", Key: "review", Role: "reviewer", TeamRun: team, Attempt: ciDeliveryReview, ReadinessRevision: 6}}
		s.PullRequests = []dispatch.WorkflowPull{{Repository: checksRepository, Number: busyPull, Head: checksHead, State: "open"}}
		s.Checks = []dispatch.WorkflowCheckSet{
			{Repository: checksRepository, Head: checksHead, Current: false, Serial: 1, Checks: []dispatch.WorkflowCheck{
				{ID: ciDeliveryCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1},
				{ID: ciDeliveryLintCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 2},
			}},
			{Repository: checksRepository, Head: checksHead, Current: true, Serial: 2, Checks: []dispatch.WorkflowCheck{
				{ID: ciDeliveryCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 3},
				{ID: ciDeliveryLintCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 2},
			}},
		}
		s.FailureRounds = []dispatch.WorkflowFailureRound{{ID: ciDeliveryBusyRound, Inputs: []string{busyBuildAttempt},
			Members: []string{busyBuildFix, ciDeliveryReview}, Failed: []string{busyBuildAttempt}, Reports: []string{"build-pass", ciDeliveryChanges}}}
		s.CIFailures = []dispatch.WorkflowCIFailure{
			{Source: busyBuildAttempt, Fix: busyBuildFix, Round: ciDeliveryBusyRound, Repository: checksRepository, Head: checksHead,
				Check: ciDeliveryCheck, Serial: 1, JobName: new(ciDeliveryJob), LogURL: new(ciDeliveryLog)},
			{Source: busyBuildAttempt, Fix: busyBuildFix, Round: ciDeliveryBusyRound, Repository: checksRepository, Head: checksHead,
				Check: ciDeliveryLintCheck, Serial: 1, JobName: new(ciDeliveryLintJob), LogURL: new(ciDeliveryLintLog)},
		}
		return s
	}
	wantNotices := []string{
		"The CI job for check \"" + ciDeliveryCheck + "\" failed for " + checksRepository + "#7 at " + checksHead + ".",
		"The CI job for check \"" + ciDeliveryLintCheck + "\" failed for " + checksRepository + "#7 at " + checksHead + ".",
	}
	told := func(when string) {
		t.Helper()
		recipients, bodies := ciDeliveryNotices(t, c)
		if len(bodies) != len(wantNotices) || m.View().State != supervise.StateWorking {
			t.Fatalf("%s the outbox holds notices %q for %q and the worker is %s; want one notice for each failed check while the docs' turn runs",
				when, bodies, recipients, m.View().State)
		}
		for i, want := range wantNotices {
			if recipients[i] != string(worker) || !strings.HasPrefix(bodies[i], want) {
				t.Fatalf("%s notice %d is %q for %s, want one beginning %q for the key's worker %s", when, i, bodies[i], recipients[i], want, worker)
			}
		}
	}
	for _, when := range []string{"once both failures are recorded,", "once the same failures are read again,"} {
		if err := c.w.tellTaskCheckFailures(ctx, failed()); err != nil {
			t.Fatal(err)
		}
		told(when)
	}

	held := func(when string) {
		t.Helper()
		ciDeliveryLaunch(t, c, failed(), "build")
		testwait.Returns(t, "the fix's pass to settle", m.Wait)
		if launch, found := c.find("build"); found {
			t.Fatalf("%s the fix reserved launch %+v on the busy key", when, launch)
		}
		if bound := c.client.bindings(busyBuildFix); len(bound) != 0 {
			t.Fatalf("%s Dispatch was asked to confirm the fix on %+v", when, bound)
		}
		if spawns, prompts := len(c.r.rt.CallsOf("Spawn")), len(conn.Prompts()); spawns != 1 || prompts != 2 {
			t.Fatalf("%s the key ran %d processes and holds %d prompts, want the one process with the build's and the docs' prompts alone", when, spawns, prompts)
		}
		if state, p := m.View().State, m.View().Claim.Pending; state != supervise.StateWorking || p == nil || p.TaskLaunch == nil || *p.TaskLaunch != docs.TaskLaunch {
			t.Fatalf("%s the key's worker is %s holding %+v, want it working on the docs' delivery", when, state, p)
		}
	}
	held("while the docs' turn runs before its report,")
	c.passed("docs", docs.Session)
	held("while the docs' turn runs after its report,")
	told("while the docs' turn runs after its report,")

	ciDeliveryTurn(t, m, "the docs' turn end", supervise.StreamTurnEnd{Claim: worker},
		supervise.StreamPromptResult{Claim: worker, DeliveryID: docs.BindingID, AgentInvoked: true, Status: "completed"})
	ciDeliveryLaunch(t, c, failed(), "build")
	testwait.Returns(t, "the fix's delivery to settle", m.Wait)
	fix, found := c.find("build")
	prompts := conn.Prompts()
	if !found || fix.Claim != worker || fix.Session != build.Session || len(prompts) != 3 ||
		prompts[2].DeliveryID != fix.BindingID || len(c.r.rt.CallsOf("Spawn")) != 1 || ciDeliveryLaunchRows(t, c, busyBuildFix) != 1 {
		t.Fatalf("after the docs' turn the fix launched %+v (found %t) with %d prompts, %d processes and %d launch rows; want one launch delivered on %s's session %s",
			fix, found, len(prompts), len(c.r.rt.CallsOf("Spawn")), ciDeliveryLaunchRows(t, c, busyBuildFix), worker, build.Session)
	}
	if bound := c.client.bindings(busyBuildFix); len(bound) == 0 || bound[0].Session != build.Session {
		t.Fatalf("Dispatch confirmed the fix on %+v, want the key's session %s", bound, build.Session)
	}

	brief := prompts[2].Message
	briefParagraphWith(t, brief, "CI check "+ciDeliveryCheck+" ", checksRepository, checksHead, ciDeliveryJob, ciDeliveryLog)
	briefParagraphWith(t, brief, "CI check "+ciDeliveryLintCheck+" ", checksRepository, checksHead, ciDeliveryLintJob, ciDeliveryLintLog)
	briefParagraphWith(t, brief, "Report "+ciDeliveryChanges+" from task review at revision "+checksHead)
	if !strings.Contains(brief, ciDeliveryChangesBody) {
		t.Errorf("the fix's brief omits the review's finding %q:\n%s", ciDeliveryChangesBody, brief)
	}
	for _, once := range []string{"CI check " + ciDeliveryCheck + " ", "CI check " + ciDeliveryLintCheck + " ", "Report " + ciDeliveryChanges + " "} {
		if n := strings.Count(brief, once); n != 1 {
			t.Errorf("the fix's brief names %q %d times, want once:\n%s", once, n, brief)
		}
	}
	if run, launch, binding := ciDeliveryIdentity(t, brief); run != busyBuildFix || launch != fix.Launch || binding != fix.BindingID {
		t.Fatalf("the fix's brief reports as attempt %s launch %d binding %s, want the fix %s launch %d binding %s", run, launch, binding, busyBuildFix, fix.Launch, fix.BindingID)
	}

	ciDeliveryLaunch(t, c, failed(), "build")
	testwait.Returns(t, "the repeated pass to settle", m.Wait)
	if again := c.saved("build"); again.BindingID != fix.BindingID || len(conn.Prompts()) != 3 || len(c.r.rt.CallsOf("Spawn")) != 1 ||
		ciDeliveryLaunchRows(t, c, busyBuildFix) != 1 {
		t.Fatalf("a second pass over the delivered fix left launch %+v, %d prompts and %d processes; want the one fix launch %+v alone",
			again, len(conn.Prompts()), len(c.r.rt.CallsOf("Spawn")), fix)
	}
}

func ciDeliveryWhileImplementing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newBusyKeyRig(t)
	c.attempt("build").Definition.PullRequest = busyPull
	started := c.snapshot()
	started.PullRequests = []dispatch.WorkflowPull{{Repository: checksRepository, Number: busyPull, Head: ciDeliveryBase, State: "open"}}

	ciDeliveryLaunch(t, c, started, "build")
	worker := c.saved("build").Claim
	conn := fake.NewConn()
	c.r.conns.Register(worker, conn)
	m := c.machine(worker)
	c.r.sayReady(worker, m)
	ciDeliveryConfirmedOnPull(t, c, "build")
	ciDeliveryLaunch(t, c, started, "build")
	testwait.Returns(t, "the build's delivery to settle", m.Wait)
	build := c.saved("build")
	ciDeliveryTurn(t, m, "the build's turn start", supervise.StreamTurnStart{Claim: worker})
	bound := len(c.client.bindings(busyBuildAttempt))

	failed := c.snapshot()
	failed.Plan.Tasks = []dispatch.WorkflowTask{c.attempt("build").Definition}
	failed.Tasks = []dispatch.WorkflowTaskSlot{withRole(c.slots["build"])}
	failed.PullRequests = []dispatch.WorkflowPull{{Repository: checksRepository, Number: busyPull, Head: ciDeliveryWorkingHead, State: "open"}}
	failed.Checks = []dispatch.WorkflowCheckSet{{Repository: checksRepository, Head: ciDeliveryWorkingHead, Current: true, Serial: 1,
		Checks: []dispatch.WorkflowCheck{{ID: ciDeliveryCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}}
	if err := c.w.tellTaskCheckFailures(ctx, failed); err != nil {
		t.Fatal(err)
	}
	want := "The CI job for check \"" + ciDeliveryCheck + "\" failed for " + checksRepository + "#7 at " + ciDeliveryWorkingHead + "."
	if recipients, bodies := ciDeliveryNotices(t, c); len(bodies) != 1 || recipients[0] != string(worker) || !strings.HasPrefix(bodies[0], want) {
		t.Fatalf("while the implementer works the outbox holds notices %q for %q; want one beginning %q for its worker %s", bodies, recipients, want, worker)
	}
	for range 2 {
		ciDeliveryLaunch(t, c, failed, "build")
		testwait.Returns(t, "the implementation's pass to settle", m.Wait)
	}
	now := c.saved("build")
	if now.BindingID != build.BindingID || now.Launch != build.Launch || ciDeliveryLaunchRows(t, c, busyBuildAttempt) != 1 ||
		len(conn.Prompts()) != 1 || len(c.r.rt.CallsOf("Spawn")) != 1 || len(c.client.bindings(busyBuildAttempt)) != bound {
		t.Fatalf("the failure during the implementation left launch %+v, %d launch rows, %d prompts, %d processes and %d confirmations; want the running launch %+v alone",
			now, ciDeliveryLaunchRows(t, c, busyBuildAttempt), len(conn.Prompts()), len(c.r.rt.CallsOf("Spawn")), len(c.client.bindings(busyBuildAttempt)), build)
	}
	if state, p := m.View().State, m.View().Claim.Pending; state != supervise.StateWorking || p == nil || p.TaskLaunch == nil || *p.TaskLaunch != build.TaskLaunch {
		t.Fatalf("the implementer is %s holding %+v, want it still working on its own delivery", state, p)
	}
}

func ciDeliveryLaunch(t *testing.T, c *checksRig, snapshot dispatch.WorkflowSnapshot, key string) {
	t.Helper()
	if err := c.w.launchSelectedTask(t.Context(), snapshot, c.slots[key]); err != nil {
		t.Fatalf("launch the %s: %v", key, err)
	}
}

func ciDeliveryConfirmedOnPull(t *testing.T, c *checksRig, key string) {
	t.Helper()
	bound := c.client.bindings(c.slots[key].Attempt)
	if len(bound) == 0 {
		t.Fatalf("Dispatch confirmed no launch of the %s", key)
	}
	c.attempt(key).Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: bound[0].AgentKey, Placement: &report.Placement{
		Workspace: "issue", PlaceKey: custodyTestIssue, Repository: bound[0].Repository, PullRequest: bound[0].PullRequest, Revision: bound[0].Revision}}}
}

func ciDeliveryTurn(t *testing.T, m *supervise.Machine, what string, events ...supervise.Event) {
	t.Helper()
	for _, ev := range events {
		if err := m.Handle(t.Context(), ev); err != nil {
			t.Fatalf("%s: handle %T: %v", what, ev, err)
		}
	}
	testwait.Returns(t, what+" to settle", m.Wait)
}

func ciDeliveryNotices(t *testing.T, c *checksRig) (recipients, bodies []string) {
	t.Helper()
	if err := c.st.Pool().QueryRow(t.Context(), `select array(select payload->>'role' from outbox where issue = $1 and kind = $2 order by id),
		array(select payload->>'body' from outbox where issue = $1 and kind = $2 order by id)`,
		custodyTestIssue, string(record.OutboxKindRoleMessage)).Scan(&recipients, &bodies); err != nil {
		t.Fatal(err)
	}
	return recipients, bodies
}

func ciDeliveryLaunchRows(t *testing.T, c *checksRig, attempt string) int {
	t.Helper()
	var n int
	if err := c.st.Pool().QueryRow(t.Context(), `select count(*) from task_agent_launches where issue = $1 and attempt = $2::uuid`,
		custodyTestIssue, attempt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ciDeliveryIdentity(t *testing.T, brief string) (string, uint64, string) {
	t.Helper()
	_, encoded, found := strings.Cut(brief, "\n\nTask report identity: ")
	var identity struct {
		Run       string `json:"run"`
		Launch    uint64 `json:"launch"`
		BindingID string `json:"binding_id"`
	}
	if err := json.Unmarshal([]byte(encoded), &identity); !found || err != nil {
		t.Fatalf("the brief carries no report identity (%v):\n%s", err, brief)
	}
	return identity.Run, identity.Launch, identity.BindingID
}
