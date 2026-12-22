package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type toldOwnerRun struct {
	Task       string `json:"task"`
	Kind       string `json:"kind"`
	Place      int    `json:"place"`
	Starts     int64  `json:"starts"`
	Generation uint64 `json:"generation"`
}

type ownerRunNotice struct {
	Kind   record.NoticeKind `json:"kind"`
	Phase  phase.Phase       `json:"phase"`
	Run    toldOwnerRun      `json:"ownerStep"`
	Reason string            `json:"reason"`
}

func (r *tasksRig) ownerRunNotices(at phase.Phase) []ownerRunNotice {
	r.t.Helper()
	var got []ownerRunNotice
	for _, sent := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))) {
		var notice ownerRunNotice
		if err := json.Unmarshal([]byte(sent.Payload), &notice); err != nil {
			r.t.Fatalf("decode the owner's notice: %v", err)
		}
		if notice.Kind == record.OwnerStepNotice && notice.Phase == at {
			got = append(got, notice)
		}
	}
	return got
}

func (r *tasksRig) ownerRunAt(at phase.Phase, n int) ownerRunNotice {
	r.t.Helper()
	var got []ownerRunNotice
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("owner notice %d for %s", n, at), func() bool {
		got = r.ownerRunNotices(at)
		return len(got) >= n
	})
	return got[n-1]
}

func (r *tasksRig) completeOwner(run toldOwnerRun, req api.HandoffCompleteRequest) (int, string) {
	r.t.Helper()
	req.GrantID = r.worker(claim.RoleArchitect).grant()
	var body map[string]any
	encoded, err := json.Marshal(req)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &body); err != nil {
		r.t.Fatal(err)
	}
	body["ownerStep"] = run
	status, answer := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", body, false)
	return status, string(answer)
}

func (r *tasksRig) completeOwnerOK(run toldOwnerRun, req api.HandoffCompleteRequest) {
	r.t.Helper()
	if status, answer := r.completeOwner(run, req); status != http.StatusOK {
		r.t.Fatalf("complete owner's run %+v = %d %s, want 200", run, status, answer)
	}
}

func requireOwnerHandoff(t *testing.T) {
	t.Helper()
	request := reflect.TypeFor[api.HandoffCompleteRequest]()
	field, ok := request.FieldByName("OwnerStep")
	if !ok || strings.SplitN(field.Tag.Get("json"), ",", 2)[0] != "ownerStep" {
		t.Skip("p-step-keys dependency: the completion request does not yet carry ownerStep")
	}
}

func TestOwnerRunsAndCompletesATestStep(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	r := newTasksRig(t, false)
	for _, invalid := range []struct{ doc, steps string }{
		{"acceptance-no-key.md", "implementer tester acceptance"},
		{"acceptance-other-key.md", "implementer tester acceptance:k"},
	} {
		p := r.document(invalid.doc, r.planText(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": invalid.steps}}))
		if status, body := r.registerPlan(p, 1); status != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") {
			t.Fatalf("register_plan with %q = %d %s, want PLAN_REFUSED", invalid.steps, status, body)
		}
	}
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester:owner reviewer acceptance:owner"}})
	r.openGate(phase.Implementing)
	impl, first := r.nextStep("a's implementation")
	r.implement(impl, first)

	owner := r.worker(claim.RoleArchitect)
	got := r.ownerRunAt(phase.Testing, 1)
	want := toldOwnerRun{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 1, Generation: 1}
	if got.Run != want || !strings.Contains(got.Reason, "Write a.txt") {
		t.Fatalf("owner got %+v, want testing run %+v and the work of task a", got, want)
	}
	if launches := r.launchesOfRole(claim.RoleTester); len(launches) != 0 {
		t.Fatalf("tester worker launched for an owner step: %v", launches)
	}
	owner.ownTurn()
	req := testCompletion(r.repo.Head(t, first.branch))
	req.Report = r.report(owner.session, "test")

	for _, stale := range []toldOwnerRun{
		{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 2, Generation: 1},
		{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 1, Generation: 2},
	} {
		if status, body := r.completeOwner(stale, req); status != http.StatusConflict {
			t.Fatalf("complete mismatched run %+v = %d %s, want 409", stale, status, body)
		}
		if current := r.d.state().Issues[r.key].Phase; current != phase.Testing {
			t.Fatalf("mismatched owner report moved the issue to %s, want testing", current)
		}
	}

	r.completeOwnerOK(got.Run, req)
	r.waitPhase(phase.Reviewing)
	before := r.stepStarts()
	status, body := r.completeOwner(got.Run, req)
	if status != http.StatusOK && (status != http.StatusConflict || !strings.Contains(body, "HANDOFF_ALREADY_RECORDED")) {
		t.Fatalf("repeat owner's completion = %d %s, want acknowledgment of the recorded report", status, body)
	}
	if after := r.stepStarts(); !slices.Equal(before, after) || r.d.state().Issues[r.key].Phase != phase.Reviewing {
		t.Fatalf("replay changed the run counts or issue phase: before %v, after %v", before, after)
	}
	owner.endTurn()
}

func TestASecondOwnerStepWaitsForItsOwner(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"x", "y", "e"}, needs: map[string][]string{"e": {"x", "y"}},
		attests: map[string][]string{"e": {"x", "y"}},
		steps:   map[string]string{"x": "implementer tester:owner", "y": "implementer tester:owner", "e": "tester acceptance:owner"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("x", "y")
	for _, task := range []string{"x", "y"} {
		start := starts[task]
		step, ok := taskStepOf(start.prompt)
		if !ok {
			t.Fatalf("no implementation step in %s's first prompt", task)
		}
		r.implement(start.agent, step)
	}
	first := r.ownerRunAt(phase.Testing, 1).Run
	waiting := "y"
	if first.Task == "y" {
		waiting = "x"
	} else if first.Task != "x" {
		t.Fatalf("unexpected first owner testing step: %+v", first)
	}
	checkWaitingOwner(t, r, first.Task, waiting, phase.Testing)
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	req := testCompletion(r.lasts[first.Task])
	req.Report = r.report(owner.session, "test")
	r.completeOwnerOK(first, req)
	owner.endTurn()
	if next := r.ownerRunAt(phase.Testing, 2).Run; next.Task != waiting || next.Place != 2 || next.Starts != 1 {
		t.Fatalf("owner received %+v after finishing %s, want %s's first testing run", next, first.Task, waiting)
	}
}

func checkWaitingOwner(t *testing.T, r *tasksRig, active, waiting string, at phase.Phase) {
	t.Helper()
	var rows map[string]taskRow
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, waiting+" to wait for the owner of "+active, func() bool {
		rows = r.taskRows()
		return rows[waiting].wait == record.StepWaitAgent
	})
	if !rows[active].open || rows[waiting].open || len(r.ownerRunNotices(at)) != 1 {
		t.Fatalf("owner has overlapping runs or notices: tasks %+v", rows)
	}
}

func TestKeyedAgentKeepsSessionAcrossRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		planner, tester runtime.Backend
		resumes         bool
	}{
		{name: "Oh My Pi resumes with the new role", resumes: true},
		{name: "a different backend starts a new session", tester: runtime.BackendClaude},
		{name: "Claude Code needs a new session for the new role", planner: runtime.BackendClaude, tester: runtime.BackendClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testKeyedRoleChange(t, tc.planner, tc.tester, tc.resumes)
		})
	}
}

func testKeyedRoleChange(t *testing.T, from, to runtime.Backend, resumes bool) {
	t.Helper()
	r := newTasksRig(t, false, func(cfg *config.Config) {
		cfg.WorkerBackends = map[claim.Role]runtime.Backend{
			claim.RolePlanner: runtime.Of(from), claim.RoleTester: runtime.Of(to),
		}
	})
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "planner:k implementer tester:k reviewer acceptance:owner"}})
	r.openGate(phase.Planning)
	planner, plan := r.nextStep("a's planning step")
	if plan.task != "a" || plan.place != 1 {
		t.Fatalf("first step is %+v, want a at place 1", plan)
	}
	const planWord = "plan"
	if status, body := r.complete(planner, api.HandoffCompleteRequest{Summary: "planned the change", Report: r.report(planner.session, planWord)}); status != http.StatusOK {
		t.Fatalf("complete planner's step = %d %s, want 200", status, body)
	}
	planner.endTurn()
	impl, implementation := r.nextStep("a's implementation")
	r.implement(impl, implementation)
	tester, test := r.nextStep("a's testing step")
	if test.task != "a" || test.place != 3 || tester.token != planner.token {
		t.Fatalf("step %s/%d went to %s; want a/3 on planner's claim %s", test.task, test.place, tester.token, planner.token)
	}
	if (tester.session == planner.session) != resumes {
		t.Fatalf("planner session %s, tester session %s, want same session: %t", planner.session, tester.session, resumes)
	}
	if launch := lastLaunch(t, r.rt, tester.token); launch.Role != claim.RoleTester || runtime.Of(launch.Backend) != runtime.Of(to) {
		t.Fatalf("same claim runs with role %q on %q, want tester on %q", launch.Role, launch.Backend, runtime.Of(to))
	}
	if got := r.launchesOfRole(claim.RoleTester); len(got) != 0 {
		t.Fatalf("a separate tester claim was launched: %v", got)
	}
	if !resumes {
		if told := r.lostSessionNotices(planner.session); len(told) != 1 {
			t.Fatalf("the owner got %d notices about session %s, want one", len(told), planner.session)
		}
	}
	r.test(tester, test)
}

func TestAttesterGetsItsOwnSessionWhenItsKeyAuthoredTheInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		needs []string
		fresh bool
	}{
		{"direct input", []string{"a"}, true},
		{"indirect input", []string{"b"}, true},
		{"no authored input", []string{"b"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTasksRig(t, false)
			p := tasksPlan{order: []string{"a", "b", "d", "e"},
				needs: map[string][]string{"b": {"a"}, "d": tc.needs, "e": {"b", "d"}},
				steps: map[string]string{"a": "implementer:k reviewer", "b": "implementer reviewer",
					"d": "implementer reviewer:k", "e": "implementer:k reviewer acceptance:owner"}}
			if !tc.fresh {
				delete(p.needs, "b")
				p.needs["e"] = []string{"a", "b", "d"}
			}
			r.giveTasksPlan(p)
			r.openGate(phase.Implementing)
			if !tc.fresh {
				starts := r.takeStarts("a", "b")
				for _, id := range []string{"a", "b"} {
					start := starts[id]
					step, _ := taskStepOf(start.prompt)
					r.workStep(start.agent, step)
				}
			}
			r.changesAsked["d"] = 1
			r.walkOn(func() bool { return r.took("d", phase.Reviewing) == 1 })
			author := r.stepOf("a", phase.Implementing, 1)
			if got := r.ancestor(r.lasts["a"], r.lasts["d"]); got != tc.fresh {
				t.Fatalf("D contains A's implementation commit: %t, want %t", got, tc.fresh)
			}
			first := r.stepOf("d", phase.Reviewing, 1)
			if got := first.session != author.session; got != tc.fresh {
				t.Fatalf("D first review session %s and A author session %s: different = %t, want %t",
					first.session, author.session, got, tc.fresh)
			}
			r.walkOn(func() bool { return r.took("d", phase.Reviewing) == 2 })
			second := r.stepOf("d", phase.Reviewing, 2)
			if second.session != first.session || second.token != first.token {
				t.Fatalf("D reread on %s in %s; want the original reviewer %s in %s", second.token, second.session, first.token, first.session)
			}
			if tc.fresh && first.token == author.token {
				t.Fatalf("D used A's keyed claim %s rather than a separate reviewer", author.token)
			}
			if got := lastLaunch(t, r.rt, first.token).Role; got != claim.RoleReviewer {
				t.Fatalf("D's assigned agent launched as %s, want reviewer", got)
			}
			r.walkOn(func() bool { return r.took("e", phase.Implementing) == 1 })
			if later := r.stepOf("e", phase.Implementing, 1); later.session != author.session || later.token != author.token {
				t.Fatalf("E's implementation used %s in %s, want unmodified key %s in %s", later.token, later.session, author.token, author.session)
			}
			r.waitSteps("the recorded review by the assigned agent", func(read stepRecordsRead) error {
				for _, task := range read.Tasks {
					for _, step := range task.Steps {
						if task.Task == "d" && step.Role == string(claim.RoleReviewer) && step.Result == "passed" &&
							step.Agent == string(second.token) && step.Session == second.session {
							return nil
						}
					}
				}
				return fmt.Errorf("no passed review of D recorded for %s in %s", second.token, second.session)
			})
		})
	}
}

// Case 3 of Verification v-attest: C reads two integration tasks and must
// not reuse the key of A's implementer to review the inherited change.
func TestAttestationExampleGivesCAnIndependentReviewer(t *testing.T) {
	t.Parallel()
	p := tasksPlan{order: []string{"a", "b", "t", "r", "c", "d"},
		needs:   map[string][]string{"t": {"a", "b"}, "r": {"a", "b"}, "c": {"t", "r"}, "d": {"a"}},
		attests: map[string][]string{"t": {"a", "b"}, "r": {"a", "b"}},
		steps: map[string]string{"a": "implementer:k", "b": "implementer", "t": "tester", "r": "reviewer",
			"c": "implementer reviewer:k acceptance:owner", "d": "implementer reviewer acceptance:owner"}}
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", r.planText(p))
	probe := stepplan.Plan{Tasks: make([]stepplan.Task, 0, len(p.order))}
	for _, id := range p.order {
		probe.Tasks = append(probe.Tasks, stepplan.Task{ID: id, Needs: p.needs[id]})
	}
	for _, refusal := range stepplan.Supported(probe, stepplan.Deployment{}) {
		if strings.Contains(refusal.Reason, "this release allows only one such task") ||
			strings.Contains(refusal.Reason, "this release merges one task of an issue") {
			t.Skip("p-several-merges dependency: the verification plan has two terminal tasks, C and D")
		}
	}
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the explicit attestation plan: %d %s", status, body)
	}
	r.openGate(phase.Implementing)
	r.changesAsked["c"] = 1
	r.walkOn(func() bool { return r.took("c", phase.Reviewing) == 1 })
	author := r.stepOf("a", phase.Implementing, 1)
	first := r.stepOf("c", phase.Reviewing, 1)
	if !r.ancestor(r.lasts["a"], r.lasts["c"]) || !r.ancestor(r.lasts["b"], r.lasts["c"]) {
		t.Fatalf("C's review does not contain the implementation heads of A and B: %v", r.lasts)
	}
	if first.session == author.session || first.token == author.token {
		t.Fatalf("C reused the agent that implemented A: %s in %s", first.token, first.session)
	}
	if got := lastLaunch(t, r.rt, first.token).Role; got != claim.RoleReviewer {
		t.Fatalf("the independent agent for C launched as %s, want reviewer", got)
	}
	r.walkOn(func() bool { return r.took("c", phase.Reviewing) == 2 })
	second := r.stepOf("c", phase.Reviewing, 2)
	if first.token != second.token || first.session != second.session {
		t.Fatalf("C's second review used %s in %s, want %s in %s", second.token, second.session, first.token, first.session)
	}
	r.waitSteps("C's passed review by its independent reviewer", func(read stepRecordsRead) error {
		for _, task := range read.Tasks {
			for _, step := range task.Steps {
				if task.Task == "c" && step.Role == string(claim.RoleReviewer) && step.Result == "passed" &&
					step.Agent == string(first.token) && step.Session == first.session {
					return nil
				}
			}
		}
		return fmt.Errorf("C has no passed review from %s in %s", first.token, first.session)
	})
}

func TestIndependentAttesterStartsWhileTheOriginalAgentIsBusy(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "d", "x", "e"},
		needs: map[string][]string{"d": {"a"}, "x": {"a"}, "e": {"d", "x"}},
		steps: map[string]string{"a": "implementer:k reviewer", "d": "implementer reviewer:k",
			"x": "implementer:k reviewer", "e": "implementer reviewer acceptance:owner"}})
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("a", phase.Reviewing) == 1 })
	starts := r.takeStarts("x", "d")
	author := r.stepOf("a", phase.Implementing, 1)
	if x := starts["x"].agent; x.session != author.session || x.token != author.token {
		t.Fatalf("X did not occupy A's original keyed agent: %s in %s", x.token, x.session)
	}
	d := starts["d"]
	step, _ := taskStepOf(d.prompt)
	r.implement(d.agent, step)
	reviewer, read := r.nextStep("D's independent review while the author implements X")
	if read.task != "d" || read.phase != string(phase.Reviewing) || reviewer.session == author.session {
		t.Fatalf("D's independent reviewer did not start while X was open: %+v in %s", read, reviewer.session)
	}
	if rows := r.taskRows(); !rows["x"].open || rows["d"].wait != record.StepWaitNone {
		t.Fatalf("D did not start alongside X: %v", rows)
	}
}

func TestAttesterChecksThePullRequestItsWaitKept(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "d", "x", "e"},
		needs: map[string][]string{"x": {"a"}, "e": {"d", "x"}},
		steps: map[string]string{"a": "implementer:k reviewer", "d": "implementer reviewer:k",
			"x": "implementer:k reviewer", "e": "implementer reviewer acceptance:owner"}})
	r.openGate(phase.Implementing)
	first := r.takeStarts("a", "d")
	a, d := first["a"], first["d"]
	implementation, _ := taskStepOf(a.prompt)
	r.workStep(a.agent, implementation)
	r.walkOn(func() bool { return r.took("a", phase.Reviewing) == 1 })
	x := r.takeStarts("x")["x"]
	if x.agent.session != a.agent.session {
		t.Fatalf("X must keep A's keyed agent busy: X=%s, A=%s", x.agent.session, a.agent.session)
	}
	implementation, _ = taskStepOf(d.prompt)
	r.implement(d.agent, implementation)
	pr := r.openPullOf(implementation.branch)
	var kept int
	var known bool
	pool := r.st.Pool()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "D's review waiting on its saved pull request", func() bool {
		err := pool.QueryRow(t.Context(), `select start_pull_known, start_pull_number from plan_tasks
			where issue = $1 and task = 'd' and step_wait = $2`, r.key, record.StepWaitAgent).Scan(&known, &kept)
		return err == nil && known
	})
	if pr == 0 || kept != pr || r.ancestor(r.lasts["a"], r.lasts["d"]) {
		t.Fatalf("the wait must keep D's unrelated pull request: open=%d, kept=%d, heads=%v", pr, kept, r.lasts)
	}
	r.repo.Commit(t, "attester-test-base", map[string]string{"scratch.txt": "alternate base"}, "Create the alternate base")
	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	store := record.NewStore()
	earlier, err := store.PullRequestByNumber(t.Context(), tx, liveRepo, kept)
	if err != nil || earlier == nil {
		t.Fatalf("read original pull request %d: %v, %v", kept, earlier, err)
	}
	replacement := *earlier
	replacement.Number, replacement.HeadSHA = 9999, r.lasts["a"]
	earlier.Base = "attester-test-base"
	if err := store.PutPullRequest(t.Context(), tx, *earlier); err != nil {
		t.Fatal(err)
	}
	if err := store.PutPullRequest(t.Context(), tx, replacement); err != nil {
		t.Fatal(err)
	}
	issue, err := store.Issue(t.Context(), tx, r.key)
	if err != nil || issue == nil {
		t.Fatalf("read the waiting issue: %v, %v", issue, err)
	}
	stored, err := store.Plan(t.Context(), tx, r.key, issue.Generation)
	if err != nil || stored == nil {
		t.Fatalf("read the waiting plan: %v", err)
	}
	task, _ := stored.TaskOf("d")
	ranked, err := store.PullRequestRowOfTask(t.Context(), tx, task.ID)
	if err != nil || ranked == nil || ranked.Number != replacement.Number {
		t.Fatalf("control: ranking does not select replacement #%d, got %+v, %v", replacement.Number, ranked, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	implementation, _ = taskStepOf(x.prompt)
	r.implement(x.agent, implementation)
	var claimOfReview claim.Token
	var given int
	var startedAt string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "D's released review", func() bool {
		err := pool.QueryRow(t.Context(), `select claim, given_pull_number, start_commit from step_starts
			where issue = $1 and task = 'd' and kind = 'step' and place = 2 and run = 'open'`, r.key).Scan(&claimOfReview, &given, &startedAt)
		return err == nil
	})
	if given != kept || startedAt != r.lasts["d"] || claimOfReview != a.agent.token {
		t.Fatalf("D review starts on #%d at %s with %s; want saved #%d at %s with %s, not now-ranked #%d at %s",
			given, startedAt, claimOfReview, kept, r.lasts["d"], a.agent.token, replacement.Number, replacement.HeadSHA)
	}
}

func TestTestStepCannotReuseItsOwnTasksImplementationSession(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{
		"a": "implementer:k tester:k reviewer acceptance:owner",
	}})
	r.openGate(phase.Implementing)
	builder, work := r.nextStep("A's keyed implementation")
	r.implement(builder, work)
	tester, tested := r.nextStep("A's independent test")
	if tested.task != "a" || tested.phase != string(phase.Testing) || tester.session == builder.session {
		t.Fatalf("A's implementation session %s got tester %s on %+v; want a different session testing A", builder.session, tester.session, tested)
	}
}

func TestUnreadableHistoryDoesNotBlockAnIndependentTest(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{
		"a": "implementer:k tester:k reviewer acceptance:owner",
	}})
	r.openGate(phase.Implementing)
	builder, work := r.nextStep("A's keyed implementation")
	r.githubMu.Lock()
	r.attesterHistoryUnavailable = true
	r.githubMu.Unlock()
	r.implement(builder, work)
	tester, tested := r.nextStep("A's test despite the failed Git history read")
	if tested.task != "a" || tested.phase != string(phase.Testing) || tester.session == builder.session {
		t.Fatalf("unreadable history gave %s the work %+v; want A's independent tester", tester.session, tested)
	}
}

func TestKeyedReviewOfTheSameTaskAfterALatePullRequestUsesAnIndependentAgent(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{
		"a": "implementer:k tester reviewer:k acceptance:owner",
	}})
	r.openGate(phase.Implementing)
	builder, work := r.nextStep("A's keyed implementation")
	head := r.repo.Commit(t, work.branch, map[string]string{"a.txt": "implementation A\n"},
		"Implement A\n\nOmp-Session: "+builder.session+"\nLegion-Role: implementer")
	req := api.HandoffCompleteRequest{Summary: "implemented A before opening its pull request", Commit: head, Report: r.report(builder.session, "implement")}
	r.githubMu.Lock()
	r.pullListingUnavailable = true
	r.githubMu.Unlock()
	if status, body := r.complete(builder, req); status != http.StatusOK {
		t.Fatalf("the completion before the pull request opened = %d %s, want 200", status, body)
	}
	r.githubMu.Lock()
	r.pullListingUnavailable = false
	r.githubMu.Unlock()
	builder.endTurn()
	var open bool
	if err := r.st.Pool().QueryRow(t.Context(), `select run = 'open' from step_starts
		where issue = $1 and task = 'a' and kind = 'step' and place = 1`, r.key).Scan(&open); err != nil || !open {
		t.Fatalf("the completion did not need its pull request: open=%t, %v", open, err)
	}
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": work.branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)
	tester, tested := r.nextStep("A's test after its pull request opens")
	r.test(tester, tested)
	reviewer, read := r.nextStep("A's independent review after its pull request opens")
	if read.task != "a" || read.phase != string(phase.Reviewing) || reviewer.session == builder.session {
		t.Fatalf("A's implementation session %s got reviewer %s on %+v; want a different session reviewing A", builder.session, reviewer.session, read)
	}
}

func TestAnOwnersOwnTestGetsAnIndependentAgentWhenThePullRequestArrivesLater(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{
		"a": "implementer:owner tester:owner reviewer acceptance:owner",
	}})
	r.openGate(phase.Implementing)
	owner := r.worker(claim.RoleArchitect)
	run := r.ownerRunAt(phase.Implementing, 1).Run
	branch := r.branchesOfTasks()["a"]
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "implementation A\n"},
		"Implement A\n\nOmp-Session: "+owner.session+"\nLegion-Role: architect")
	owner.ownTurn()
	r.completeOwnerOK(run, api.HandoffCompleteRequest{Summary: "implemented A", Commit: head, Report: r.report(owner.session, "implement")})
	owner.endTurn()
	var open bool
	if err := r.st.Pool().QueryRow(t.Context(), `select run = 'open' from step_starts
		where issue = $1 and task = 'a' and kind = 'step' and place = 1`, r.key).Scan(&open); err != nil || !open {
		t.Fatalf("owner's completion did not wait for its pull request: open=%t, %v", open, err)
	}
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)
	var assigned claim.Token
	var role claim.Role
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the test of A after its pull request arrives", func() bool {
		err := r.st.Pool().QueryRow(t.Context(), `select claim, role from step_starts
			where issue = $1 and task = 'a' and kind = 'step' and place = 2 and run = 'open'`, r.key).Scan(&assigned, &role)
		return err == nil
	})
	if assigned == owner.token || role != claim.RoleTester {
		t.Fatalf("A's test after the late PR used %s as %s; want an independent tester", assigned, role)
	}
}

func TestOwnerAuthoredInputGetsAnIndependentReviewer(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	t.Run("architect trailer from the implementation run", func(t *testing.T) {
		testOwnerAuthoredInput(t, "architect", true)
	})
	t.Run("work-role trailer from the implementation run", func(t *testing.T) {
		testOwnerAuthoredInput(t, "implementer", true)
	})
	t.Run("architect trailer from another turn", func(t *testing.T) {
		testOwnerAuthoredInput(t, "architect", false)
	})
}

func testOwnerAuthoredInput(t *testing.T, gitRole string, authored bool) {
	t.Helper()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"b": {"a"}},
		steps: map[string]string{"a": "implementer:owner tester", "b": "implementer tester reviewer:owner acceptance:owner"}})
	r.openGate(phase.Implementing)
	owner := r.worker(claim.RoleArchitect)
	run := r.ownerRunAt(phase.Implementing, 1).Run
	branch := r.branchesOfTasks()["a"]
	author := owner.session
	if !authored {
		author = "an-independent-contributor"
	}
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "implementation A\n"},
		"Implement A\n\nOmp-Session: "+author+"\nLegion-Role: "+gitRole)
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)
	owner.ownTurn()
	r.completeOwnerOK(run, api.HandoffCompleteRequest{Summary: "implemented A", Commit: head, Report: r.report(owner.session, "implement")})
	owner.endTurn()
	tester, tested := r.nextStep("A's independent test")
	r.test(tester, tested)
	worker, work := r.nextStep("B's implementation")
	var unrelated string
	if !authored {
		unrelated = r.repo.Commit(t, work.branch, map[string]string{"notes.txt": "wording by the architect\n"},
			"Edit unrelated wording\n\nOmp-Session: "+owner.session+"\nLegion-Role: architect")
	}
	r.implement(worker, work)
	if !r.ancestor(head, r.lasts["b"]) {
		t.Fatal("B's change did not include the owner's commit")
	}
	if !authored && !r.ancestor(unrelated, r.lasts["b"]) {
		t.Fatal("B's change did not include the unrelated architect commit")
	}
	tester, tested = r.nextStep("B's independent test")
	r.test(tester, tested)
	var assigned claim.Token
	var role claim.Role
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the review run of B", func() bool {
		err := r.st.Pool().QueryRow(t.Context(), `select claim, role from step_starts
			where issue = $1 and task = 'b' and kind = 'step' and place = 3 and run = 'open'`, r.key).Scan(&assigned, &role)
		return err == nil
	})
	if !authored {
		if assigned != owner.token || role != claim.RoleArchitect {
			t.Fatalf("an unrelated architect commit displaced the named owner: got %s as %s", assigned, role)
		}
		return
	}
	if assigned == owner.token || role != claim.RoleReviewer {
		t.Fatalf("the review of the owner's commit was assigned to %s as %s; want an independent reviewer", assigned, role)
	}
	reviewer, read := r.nextStep("B's independent reviewer")
	if reviewer.token != assigned || reviewer.session == owner.session || read.task != "b" || read.phase != string(phase.Reviewing) {
		t.Fatalf("the review went to %s in %s as %+v; want B's review on %s, not the owner's session", reviewer.token, reviewer.session, read, assigned)
	}
	r.review(reviewer, read)
	if acceptance := r.ownerRunAt(phase.Accepting, 1); acceptance.Run.Task != "b" {
		t.Fatalf("the owner got acceptance for %+v, want B", acceptance.Run)
	}
}

func TestOwnerReviewAndMovesRecordTheReportedCommit(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer reviewer:owner tester acceptance:owner"}})
	r.openGate(phase.Implementing)
	implementer, step := r.nextStep("a's implementation")
	r.implement(implementer, step)
	firstHead := r.lasts["a"]
	firstReview := r.ownerRunAt(phase.Reviewing, 1).Run
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", map[string]any{
		"grantId": owner.grant(), "issue": r.key, "task": "a", "to": phase.Implementing, "returnTo": 1,
		"reason": "The first implementation needs another change.", "commit": firstHead, "ownerStep": firstReview,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("owner moves back from review at %s = %d %s, want 200", firstHead, status, body)
	}
	r.requireOwnerEnd(firstReview, firstHead)
	owner.endTurn()

	implementer, step = r.nextStep("a's rework")
	r.implement(implementer, step)
	secondHead := r.lasts["a"]
	if firstHead == secondHead {
		t.Fatal("review control needs distinct commits on the pull request")
	}
	secondReview := r.ownerRunAt(phase.Reviewing, 2).Run
	owner.ownTurn()
	req := api.HandoffCompleteRequest{Summary: "Reviewed the implementation", Verdict: "approve", Commit: firstHead, Report: r.report(owner.session, "review")}
	if status, body := r.completeOwner(secondReview, req); status != http.StatusConflict {
		t.Fatalf("review of old head %s, after %s was opened for review = %d %s, want 409", firstHead, secondHead, status, body)
	}
	req.Commit = secondHead
	r.completeOwnerOK(secondReview, req)
	r.requireOwnerEnd(secondReview, secondHead)
	owner.endTurn()

	tester, step := r.nextStep("a's independent test")
	r.test(tester, step)
	accept := r.ownerRunAt(phase.Accepting, 1).Run
	owner.ownTurn()
	status, body = r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{
		"grantId": owner.grant(), "issue": r.key, "task": "a", "commit": secondHead,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("owner's sign-off at %s = %d %s, want 200", secondHead, status, body)
	}
	r.requireOwnerEnd(accept, secondHead)
	owner.endTurn()
}

func (r *tasksRig) requireOwnerEnd(ref toldOwnerRun, head string) {
	r.t.Helper()
	var gotHead, mark string
	var actor claim.Token
	if err := r.st.Pool().QueryRow(context.Background(), `select claim, run, end_commit from step_starts
		where issue=$1 and generation=$2 and task=$3 and kind=$4 and place=$5 and starts=$6`,
		r.key, ref.Generation, ref.Task, ref.Kind, ref.Place, ref.Starts).Scan(&actor, &mark, &gotHead); err != nil {
		r.t.Fatalf("read the end of the owner's run %+v: %v", ref, err)
	}
	if actor != r.token(claim.RoleArchitect) || mark != string(record.RunEnded) || gotHead != head {
		r.t.Fatalf("run %+v ended by %s, marked %q, commit %s; want owner's claim, ended, %s", ref, actor, mark, gotHead, head)
	}
}

func TestOwnerImplementationUsesItsAppAndCompletesItsRetro(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer:owner tester acceptance:owner"}})
	r.openGate(phase.Implementing)
	start := r.ownerRunAt(phase.Implementing, 1)
	if start.Run.Task != "a" || start.Run.Place != 1 || start.Run.Starts != 1 {
		t.Fatalf("owner received the wrong implementation run: %+v", start.Run)
	}
	owner := r.worker(claim.RoleArchitect)
	branch := claim.IssueBranch(r.key)
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "the owner's work\n"}, "Implement A")
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)

	owner.ownTurn()
	r.completeOwnerOK(start.Run, api.HandoffCompleteRequest{Summary: "implemented A", Commit: head, Report: r.report(owner.session, "implement")})
	owner.endTurn()
	tester, step := r.nextStep("the independent test of the owner's implementation")
	if tester.token == owner.token {
		t.Fatal("the owner was given its own implementation to attest")
	}
	r.test(tester, step)
	r.ownerRunAt(phase.Accepting, 1)
	r.signOff(r.key)

	retroOwner, retro := r.nextStep("the owner's implementation retro")
	if retro.phase != string(phase.Retro) || retro.task != "a" || retroOwner.token != owner.token || retroOwner.session != owner.session {
		t.Fatalf("retro %+v reached %s in %s, want a's retro on the owner's claim and session", retro, retroOwner.token, retroOwner.session)
	}
	r.retroOf(retroOwner, retro)
	if launches := r.launchesOfRole(claim.RoleImplementer); len(launches) != 0 {
		t.Fatalf("an independent implementer claim launched for the owner's implementation or retro: %v", launches)
	}
}

func TestAnAnswerReachesTheOwnerDoingTheStep(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := startTasksRig(t, newLiveProofWith(t, natsURL, false, true), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), false)
	recordOutboxWrites(t, r.st.Pool())
	artifact := r.document("plan.md", r.planText(tasksPlan{order: []string{"a"},
		steps: map[string]string{"a": "implementer tester:owner reviewer acceptance:owner"}}))
	if status, answer := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan with owner testing = %d %s, want 200", status, answer)
	}
	r.openGate(phase.Implementing)
	impl, first := r.nextStep("the implementation before owner testing")
	r.implement(impl, first)
	run := r.ownerRunAt(phase.Testing, 1).Run

	status, answer := r.registerPlan(artifact, 1)
	if status != http.StatusOK {
		t.Fatalf("read running step through register_plan = %d %s, want 200", status, answer)
	}
	var current struct {
		Plan struct {
			Tasks []struct {
				ID      string   `json:"id"`
				Steps   []string `json:"steps"`
				Running []struct {
					Place int        `json:"place"`
					Role  claim.Role `json:"role"`
				} `json:"running"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(answer), &current); err != nil {
		t.Fatal(err)
	}
	tasks := current.Plan.Tasks
	if len(tasks) != 1 || tasks[0].ID != run.Task || len(tasks[0].Running) != 1 {
		t.Fatalf("register_plan did not report the active run %+v: %s", run, answer)
	}
	task := tasks[0]
	running := task.Running[0]
	if running.Role != claim.RoleArchitect || running.Place != int(run.Place) ||
		running.Place < 1 || running.Place > len(task.Steps) || task.Steps[running.Place-1] != "tester:owner" {
		t.Fatalf("the active run %+v did not distinguish who works it from the work: %s", run, answer)
	}

	owner := r.worker(claim.RoleArchitect)
	code, body := r.agent(http.MethodPost, "/api/v1/issues/"+r.key+"/asks", map[string]any{
		"question": "Which fixture should the owner test?",
		"options":  []map[string]string{{"label": "Small"}, {"label": "Large"}},
		"actor":    map[string]string{"kind": "session", "id": owner.session},
	})
	var ask struct{ ID string }
	if err := json.Unmarshal(body, &ask); code != http.StatusCreated || err != nil || ask.ID == "" {
		t.Fatalf("the owner's question = %d %s (%v), want a stored ask", code, body, err)
	}
	const decision = "Use the smaller widget fixture."
	r.person(http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Small"}, "text": decision, "expected_edited_at": nil,
	}, http.StatusOK, nil)
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the answer on the owner's session topic", func() bool {
		got, err := stream.GetLastMsgForSubject(t.Context(), idleRigAgentSubjectPrefix+owner.session)
		return err == nil && strings.Contains(string(got.Data), ask.ID) && strings.Contains(string(got.Data), decision)
	})

	subject := r.key + "/a/2/architect/1"
	var episode int64
	if err := r.st.Pool().QueryRow(t.Context(), `select (payload->'obligation'->>'episode')::bigint from outbox_written
		where issue = $1 and kind = 'core_point' and payload->>'core' = 'workflow' and payload->>'point' = 'work'
			and payload->'obligation'->>'kind' = 'step' and payload->'obligation'->>'subject' = $2`,
		r.key, subject).Scan(&episode); err != nil || episode <= 0 {
		t.Fatalf("the owner test's delivery obligation = %d, %v; want an opened step obligation", episode, err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the owner's notice row to finish", func() bool {
		var finished, open bool
		var session string
		err := r.st.Pool().QueryRow(t.Context(), `select owner_notice_ended_at is not null, run = 'open', owner_told_session
			from step_starts where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			r.key, int64(run.Generation), run.Task, run.Kind, run.Place, run.Starts).Scan(&finished, &open, &session)
		if err != nil {
			t.Fatalf("read the owner's run: %v", err)
		}
		if !open {
			t.Fatalf("delivering the owner's task closed the run %+v", run)
		}
		return finished && session == owner.session
	})
	var live bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from core_live_obligations
		where core = 'workflow' and issue = $1 and generation = $2 and kind = 'step' and subject = $3 and episode = $4)`,
		r.key, int64(run.Generation), subject, episode).Scan(&live); err != nil || live {
		t.Fatalf("delivered owner step %s episode %d is still owed: live=%t, err=%v", subject, episode, live, err)
	}
}

func TestOwnerSlotChangesFromImplementToReviewAcrossTasks(t *testing.T) {
	t.Parallel()
	requireOwnerHandoff(t)
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{
		"a": "implementer:owner tester acceptance:owner",
		"b": "implementer reviewer:owner acceptance:owner",
	}})
	r.openGate(phase.Implementing)
	owner := r.worker(claim.RoleArchitect)
	ownerSession := owner.session
	implementation := r.ownerRunAt(phase.Implementing, 1).Run
	if implementation.Task != "a" || implementation.Place != 1 {
		t.Fatalf("the owner started %+v, want a's implementation", implementation)
	}
	implementer, work := r.nextStep("b's independent implementation")
	if work.task != "b" || implementer.token == owner.token {
		t.Fatalf("b's start reached %s for task %s, want b on a worker other than its owner", implementer.token, work.task)
	}
	r.implement(implementer, work)
	checkWaitingOwner(t, r, "a", "b", phase.Implementing)
	branch := r.branchesOfTasks()["a"]
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "the owner's work\n"}, "Implement A")
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)
	owner.ownTurn()
	r.completeOwnerOK(implementation, api.HandoffCompleteRequest{Summary: "implemented A", Commit: head, Report: r.report(owner.session, "implement")})
	owner.endTurn()

	review := r.ownerRunAt(phase.Reviewing, 1).Run
	if got := r.worker(claim.RoleArchitect).session; review.Task != "b" || review.Place != 2 || got != ownerSession {
		t.Fatalf("review %+v went to session %s, want b's review in the original owner session %s", review, got, ownerSession)
	}
	owner.ownTurn()
	r.completeOwnerOK(review, api.HandoffCompleteRequest{Summary: "reviewed B", Verdict: "approve", Commit: r.lasts["b"],
		Report: r.report(owner.session, "review")})
	owner.endTurn()
	r.requireOwnerEnd(review, r.lasts["b"])
}
