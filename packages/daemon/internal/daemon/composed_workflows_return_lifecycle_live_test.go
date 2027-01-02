//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const returnLifecycleCheck = "return-proof"

type returnLifecycle struct {
	*composedOutside
	issue      string
	main       string
	listener   *statesListener
	records    record.Store
	prompts    *returnLifecyclePrompts
	snapshots  *atomic.Pointer[swapPullSnapshot]
	supervisor atomic.Pointer[supervisor]
	pull       *composedPull
	selected   bool
	starts     []composedWorkerStart
	reports    []report.Receipt
}

func newReturnLifecycle(t *testing.T, name string, checks bool, noticeRecorder ...*noticeListener) *returnLifecycle {
	t.Helper()
	return newConfiguredReturnLifecycle(t, name, checks, nil, noticeRecorder...)
}

func newConfiguredReturnLifecycle(t *testing.T, name string, checks bool, configure func(*returnLifecycle), noticeRecorder ...*noticeListener) *returnLifecycle {
	t.Helper()
	github := new(swapPullGitHub)
	f := newComposedOutsideWithGitHub(t, "return-"+name, github.serve)
	issue := f.issue(f.home, "Workflow return: "+name, "backlog", "")
	r := &returnLifecycle{composedOutside: f, issue: issue.Key, main: f.gitHome.Head(t, "main"), listener: f.deliveryListener()}
	if len(noticeRecorder) != 0 {
		server := httptest.NewServer(noticeRecorder[0])
		t.Cleanup(server.Close)
		f.home.cfg.EnvoyURL = server.URL
		tune := f.home.tune
		f.home.tune = func(o *overrides) {
			tune(o)
			o.workflowRecords = func(records record.Store) { r.records = records }
		}
	}
	r.snapshots = observeSwapPullSnapshot(t, f, issue.Key)
	if checks {
		verification := f.home.uploadDocument(r.issue, "verification.md", `:::check{#return-proof when="before_merge" surface="cli" run="check the selected revision" negative_control="The broken input fails this check."}
The selected revision passes the independent test.
:::
`)
		f.home.approve(verification)
	}
	tune := f.home.tune
	f.home.tune = func(o *overrides) {
		tune(o)
		o.bootSupervisor = r.supervisor.Store
	}
	if configure != nil {
		configure(r)
	}
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(r.issue), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	if len(noticeRecorder) != 0 {
		owner := f.home.architects[r.issue]
		noticeRecorder[0].holds(string(owner.launch.Claim), owner.session)
	}
	r.prompts = tapReturnLifecyclePrompts(t, f.streams[f.home])
	return r
}

func (r *returnLifecycle) selectTasks(tasks ...map[string]any) {
	t := r.t
	t.Helper()
	var markdown strings.Builder
	for _, task := range tasks {
		id, ok := task["id"].(string)
		if !ok || id == "" {
			t.Fatalf("invalid task fixture: %+v", task)
		}
		fmt.Fprintf(&markdown, ":::plan_task{#%s", id)
		if workspace, ok := task["workspace"].(string); ok {
			fmt.Fprintf(&markdown, " workspace=%q", workspace)
		}
		fmt.Fprintf(&markdown, "}\nPerform %s.\n:::\n\n", id)
	}
	team := r.planTeam(r.home, r.issue)
	doc := r.publishPlan("plan-document", team, r.issue, markdown.String())
	id := uuid.NewString()
	r.selectAs("selected-plan", team, r.issue, id, composedPlanBody("owner", doc, 1, tasks...), http.StatusOK)
	view := r.snapshot("selected-graph")
	if view.Plan == nil || view.Plan.ID != id || view.Plan.Group != "owner" || view.Plan.Source != "owner" ||
		view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != doc || view.Plan.Version == nil || *view.Plan.Version != 1 {
		t.Fatalf("Dispatch did not select the ordinary authored group and plan %s at %s version 1: %+v", id, doc, view.Plan)
	}
	for _, task := range tasks {
		slot := typedPlanSlot(t, view, task["id"].(string))
		if slot.Role != task["role"] {
			t.Fatalf("the selected slot has a different role from the plan: %+v, definition %+v", slot, task)
		}
	}
	r.selected = true
	if r.pull != nil {
		awaitComposedPullIntake(t, r.composedOutside, *r.pull, swapPullIdentity(t, *r.pull), r.snapshots, true)
	}
}

func (r *returnLifecycle) snapshot(label string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	path := "/api/v2/issues/" + r.issue + "/workflow"
	answer := r.call(label, http.MethodGet, path, nil, http.StatusOK)
	var view dispatch.WorkflowSnapshot
	if err := json.Unmarshal(answer, &view); err != nil || view.Issue != r.issue || view.Tasks == nil || view.Attempts == nil {
		r.t.Fatalf("UNKNOWN: workflow read did not enumerate task and attempt identities for %s: %s (%v)", r.issue, answer, err)
	}
	return view
}

func (r *returnLifecycle) start(id string, role claim.Role, excluding ...claim.Token) composedWorker {
	r.t.Helper()
	w := r.worker(r.home, r.issue, role, excluding...)
	r.observeStart(id, w.start)
	return w
}

func (r *returnLifecycle) startSelected(id string, role claim.Role, worktree bool) composedWorker {
	r.t.Helper()
	slot := typedPlanSlot(r.t, r.snapshot("selected-start-"+id), id)
	w := r.workerForTask(r.home, r.issue, role, slot.Key, worktree)
	r.observeStart(id, w.start)
	return w
}

func (r *returnLifecycle) observeStart(id string, start composedWorkerStart) {
	t := r.t
	t.Helper()
	view := r.snapshot("start-" + id + "-" + start.Attempt)
	slot := typedPlanSlot(t, view, id)
	if start.Issue != r.issue || start.Task != slot.Key || start.Attempt != slot.Attempt || start.Launch == 0 ||
		start.Session == "" || uuid.Validate(start.BindingID) != nil {
		t.Fatalf("the agent received %+v, want current native task %s/%s attempt %s", start, r.issue, slot.Key, slot.Attempt)
	}
	a := attestationAttempt(t, view, start.Attempt)
	for _, launch := range a.Launches {
		if launch.Number == start.Launch && launch.Session == start.Session && launch.Placement != nil &&
			launch.ReportWriteRoute == report.DurableWriteRoute {
			r.starts = append(r.starts, start)
			return
		}
	}
	t.Fatalf("no confirmed placement for the received launch: %+v, attempt %+v", start, a)
}

func (r *returnLifecycle) placement(w composedWorker) report.Placement {
	r.t.Helper()
	view := r.snapshot("placement-" + w.start.Attempt)
	a := attestationAttempt(r.t, view, w.start.Attempt)
	for _, launch := range a.Launches {
		if launch.Number == w.start.Launch && launch.Session == w.start.Session && launch.Placement != nil {
			return *launch.Placement
		}
	}
	r.t.Fatalf("no placement for the received launch: %+v", w.start)
	return report.Placement{}
}

func (r *returnLifecycle) requireStandaloneCheckout(w composedWorker) string {
	r.t.Helper()
	p := r.placement(w)
	attempt := attestationAttempt(r.t, r.snapshot("standalone-checkout-"+w.start.Attempt), w.start.Attempt)
	if p.Workspace != "worktree" || p.PlaceKey != r.issue+"/"+attempt.TaskKey ||
		p.Repository != composedSourceRepo || p.Revision != r.main || p.PullRequest != 0 || p.PullID != 0 || w.start.Checkout != r.main {
		r.t.Fatalf("standalone attempt %s has placement %+v and worker HEAD %q, want its own worktree of %s at %s without a pull request",
			w.start.Attempt, p, w.start.Checkout, composedSourceRepo, r.main)
	}
	r.requirePrompt(w.start, r.issue)
	return w.start.Checkout
}

func (r *returnLifecycle) submit(w composedWorker, input composedWorkerReportInput) report.Receipt {
	r.t.Helper()
	receipt := r.submitWorkerReport(w, input)
	if receipt.ID == "" {
		r.t.Fatalf("Dispatch did not identify the received report for %+v", w.start)
	}
	r.reports = append(r.reports, receipt)
	r.completed("recorded-"+receipt.ID, r.issue, w, receipt)
	return receipt
}

func (r *returnLifecycle) requireNotStarted(view dispatch.WorkflowSnapshot, id string, role claim.Role) {
	t := r.t
	t.Helper()
	slot := typedPlanSlot(t, view, id)
	if slot.Ready || slot.LaunchReady || slot.Attempt != "" || slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool {
		return a.TaskKey == slot.Key
	}) || slices.ContainsFunc(r.workerRuntimes[r.home].launchesFor(r.issue), func(p composedLaunch) bool {
		return p.spec.Role == role && p.task == slot.Key
	}) {
		t.Fatalf("%s took or started work before its prerequisite passed: %+v", id, slot)
	}
}

func (r *returnLifecycle) requireDecision(receipt report.Receipt, want string, serial int64) dispatch.WorkflowSnapshot {
	t := r.t
	t.Helper()
	var view dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the bound report "+receipt.ID+" to settle as "+want, func() bool {
		view = r.snapshot("decision-" + receipt.ID + "-" + want)
		a := attestationAttempt(t, view, receipt.Run)
		return a.Report != nil && a.Report.ID == receipt.ID && a.Report.Facts.SameAs(receipt.Facts) &&
			a.Decision == want && a.CheckSerial == serial && a.PassStands == (want == "pass")
	})
	return view
}

func (r *returnLifecycle) recordCheck(revision, verdict string) int64 {
	r.t.Helper()
	r.writeCheck(revision, verdict)
	if verdict == "fail" {
		return r.requireCheck(revision, "no", "fail")
	}
	return r.requireCheck(revision, "yes", "")
}

func (r *returnLifecycle) writeCheck(revision, verdict string) string {
	t := r.t
	t.Helper()
	status, answer := dispatchAnswerAs(t, r.board.base, http.MethodPost, "/api/v1/issues/"+r.issue+"/results", map[string]string{
		"check": returnLifecycleCheck, "commit": revision, "verdict": verdict, "surface": "cli", "run": "check the selected revision",
		"observed":         "Independent test on " + revision + " returned " + verdict,
		"negative_control": "Give the test the broken input at the original revision.",
	}, asPerson)
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
		t.Fatalf("record the non-CI check for %s at %s: HTTP %d %s", r.issue, revision, status, answer)
	}
	composedCapture(t, r.name+"-check-"+revision+"-"+verdict+".json", json.RawMessage(answer))
	return recorded.Result.ID
}

func (r *returnLifecycle) requireCheck(revision, state, reason string) int64 {
	t := r.t
	t.Helper()
	var serial int64
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the non-CI decision to publish at "+revision, func() bool {
		view := r.snapshot("check-set-" + revision + "-" + state + "-" + reason)
		for _, set := range view.Checks {
			if set.Repository == composedSourceRepo && set.Head == revision && set.Current && set.Serial > 0 &&
				slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
					return check.ID == returnLifecycleCheck && check.CI == "" && check.State == state && check.Cursor > 0 && check.Reason == reason
				}) {
				serial = set.Serial
				return true
			}
		}
		return false
	})
	return serial
}

func (r *returnLifecycle) firstReturn(id string, prior composedWorker, finding report.Receipt, count int) composedWorker {
	t := r.t
	t.Helper()
	before := r.snapshot("observe-return-of-" + prior.start.Attempt)
	old := attestationAttempt(t, before, prior.start.Attempt)
	var next dispatch.WorkflowAttempt
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the first successor after report "+finding.ID, func() bool {
		view := r.snapshot("first-successor-" + finding.ID)
		var found []dispatch.WorkflowAttempt
		for _, a := range view.Attempts {
			if a.Previous == old.ID || a.Previous == finding.Run || slices.Contains(a.Findings, finding.ID) {
				found = append(found, a)
			}
		}
		if len(found) == 0 {
			return false
		}
		if len(found) != 1 || found[0].Previous != old.ID || found[0].TaskKey != old.TaskKey ||
			found[0].TeamRun != old.TeamRun || found[0].FailureRound == "" || !slices.Contains(found[0].Findings, finding.ID) ||
			found[0].Report != nil || found[0].PassStands {
			t.Fatalf("the first successor after %s did not return only %s (%s): %+v", finding.ID, id, old.ID, found)
		}
		next = found[0]
		r.requireReturnCount(view, id, count)
		return true
	})
	w := r.nextWorkerDelivery(prior)
	if w.start.Attempt != next.ID || w.start.BindingID == prior.start.BindingID {
		t.Fatalf("the original session received %+v, want first successor %s and a fresh report binding", w.start, next.ID)
	}
	r.observeStart(id, w.start)
	r.requirePrompt(w.start, finding.Summary, finding.ID)
	return w
}

func (r *returnLifecycle) requireReturnCount(view dispatch.WorkflowSnapshot, id string, want int) {
	t := r.t
	t.Helper()
	slot := typedPlanSlot(t, view, id)
	rounds := make(map[string]bool)
	for _, a := range view.Attempts {
		if a.TaskKey != slot.Key || len(a.Findings) == 0 {
			continue
		}
		prior := attestationAttempt(t, view, a.Previous)
		if prior.TaskKey != slot.Key || a.FailureRound == "" || rounds[a.FailureRound] {
			t.Fatalf("%s has a missing or duplicate return identity: %+v", id, a)
		}
		rounds[a.FailureRound] = true
	}
	composedCapture(t, r.name+"-return-count-"+id+"-"+fmt.Sprint(want)+".json", map[string]any{"task": slot.Key, "rounds": rounds, "count": len(rounds)})
	if len(rounds) != want {
		t.Fatalf("%s has %d recorded returns, want %d: %v", id, len(rounds), want, rounds)
	}
}

type returnLifecyclePrompts struct {
	mu     sync.Mutex
	frames map[string]shimwire.Prompt
}

func tapReturnLifecyclePrompts(t *testing.T, built *built) *returnLifecyclePrompts {
	t.Helper()
	path := testtmp.Socket(t, "return.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	built.mu.Lock()
	upstream := strings.TrimPrefix(built.address, "unix://")
	built.address = "unix://" + path
	built.mu.Unlock()
	t.Cleanup(func() { _ = listener.Close() })
	tap := &returnLifecyclePrompts{frames: make(map[string]shimwire.Prompt)}
	go func() {
		for {
			worker, err := listener.Accept()
			if err != nil {
				return
			}
			go tap.forward(worker, upstream)
		}
	}()
	return tap
}

func (p *returnLifecyclePrompts) forward(worker net.Conn, upstream string) {
	defer worker.Close()
	daemon, err := net.Dial("unix", upstream)
	if err != nil {
		return
	}
	defer daemon.Close()
	go func() {
		_, _ = io.Copy(daemon, worker)
		_ = daemon.Close()
	}()
	reader := bufio.NewReader(daemon)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		if frame, err := shimwire.Decode(line); err == nil {
			if prompt, ok := frame.(shimwire.Prompt); ok && prompt.DeliveryID != "" {
				p.mu.Lock()
				p.frames[prompt.DeliveryID] = prompt
				p.mu.Unlock()
			}
		}
		if _, err := worker.Write(line); err != nil {
			return
		}
	}
}

func (r *returnLifecycle) requirePrompt(start composedWorkerStart, text ...string) string {
	r.t.Helper()
	r.prompts.mu.Lock()
	frame := r.prompts.frames[start.Delivery]
	r.prompts.mu.Unlock()
	if frame.TaskLaunch == nil || frame.TaskLaunch.Attempt != start.Attempt || frame.TaskLaunch.Launch != start.Launch ||
		frame.TaskLaunch.Task != start.Task || frame.TaskLaunch.Issue != start.Issue || frame.Message == "" {
		r.t.Fatalf("no observed prompt frame for the agent's received delivery %s on %s/%d: %+v", start.Delivery, start.Attempt, start.Launch, frame)
	}
	if start.BindingID != "" {
		binding, err := composedReportBinding(frame.Message, start)
		if err != nil || binding != start.BindingID {
			r.t.Fatalf("the received prompt did not contain launch %s/%d's report binding: %v", start.Attempt, start.Launch, err)
		}
	}
	composedCapture(r.t, r.name+"-prompt-"+start.Attempt+".json", frame)
	for _, want := range text {
		if !strings.Contains(frame.Message, want) {
			r.t.Fatalf("attempt %s received a prompt without %q: %s", start.Attempt, want, frame.Message)
		}
	}
	return frame.Message
}

//nolint:paralleltest // Each arm owns its live Dispatch server, daemon and evidence directory.
func TestComposedWorkflowReturnLifecycleLive(t *testing.T) {
	cases := map[string]func(*testing.T){
		"failed-review":             testReturnFailedReview,
		"standalone-tester":         testReturnStandaloneTester,
		"six-rounds":                testReturnSixRounds,
		"acceptance-returns-tester": testReturnAcceptance,
		"prerequisite-tester":       testReturnPrerequisiteTester,
		"standalone-planner":        testReturnStandalonePlanner,
		"parallel-copy-replacement": testReturnParallelCopyReplacement,
	}
	selected := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if selected == "" {
		selected = "failed-review,standalone-tester,six-rounds,acceptance-returns-tester,prerequisite-tester,standalone-planner,parallel-copy-replacement"
	}
	names := strings.Split(selected, ",")
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if cases[name] == nil || seen[name] {
			t.Fatalf("unknown or duplicate return lifecycle case %q", name)
		}
		seen[name] = true
	}
	for _, name := range names {
		t.Run(name, cases[name])
	}
}

func testReturnStandaloneTester(t *testing.T) {
	r := newReturnLifecycle(t, "standalone-tester", true)
	task := composedTaskAs("test", "tester")
	task["workspace"] = "worktree"
	r.selectTasks(task)
	tester := r.startSelected("test", claim.RoleTester, true)
	view := r.snapshot("standalone-tester-received")
	a := attestationAttempt(t, view, tester.start.Attempt)
	if len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ID != "test" || len(a.Inputs) != 0 || len(view.PullRequests) != 0 ||
		slices.ContainsFunc(r.workerRuntimes[r.home].launchesFor(r.issue), func(p composedLaunch) bool { return p.spec.Role == claim.RoleImplementer }) {
		t.Fatalf("the standalone tester acquired an implementation or pull request: inputs %+v, plan %+v, pulls %+v", a.Inputs, view.Plan, view.PullRequests)
	}
	revision := r.requireStandaloneCheckout(tester)
	r.requireCheck(revision, "no", "no_result")
	wrong := r.registerRole(r.home, "unbound-"+uuid.NewString(), tester.start.Generation)
	result := r.submit(tester, composedWorkerReportInput{
		Facts:        report.Facts{Summary: "Check the main revision independently", Commit: revision, Body: `{}`},
		OtherSession: wrong.session, OtherSubject: wrong.subject, OtherKeyDir: wrong.keyDir,
	})
	before := attestationAttempt(t, r.snapshot("standalone-tester-before-result"), result.Run)
	if before.Report == nil || before.Report.ID != result.ID || before.Decision != "waiting" || before.PassStands {
		t.Fatalf("the standalone tester's signed report did not wait for its ordinary result: %+v", before)
	}
	serial := r.recordCheck(revision, "pass")
	view = r.requireDecision(result, "pass", serial)
	if len(view.PullRequests) != 0 {
		t.Fatalf("settling the standalone test introduced a pull request: %+v", view.PullRequests)
	}
	r.requireReturnCount(view, "test", 0)
	r.finish(r.starts, r.reports)
}

func testReturnStandalonePlanner(t *testing.T) {
	r := newReturnLifecycle(t, "standalone-planner", false)
	r.selectTasks(composedTaskAs("prepare", "planner"), composedOutsideTask("work", "prepare"), returnLifecycleAttester("review", "reviewer", "work"))
	planner := r.startSelected("prepare", claim.RolePlanner, false)
	before := r.snapshot("before-planner-failure")
	r.requireNotStarted(before, "work", claim.RoleImplementer)
	r.requireNotStarted(before, "review", claim.RoleReviewer)
	if a := attestationAttempt(t, before, planner.start.Attempt); len(a.Inputs) != 0 {
		t.Fatalf("standalone planner has inputs: %+v", a.Inputs)
	}
	r.requirePrompt(planner.start)
	failure := r.submit(planner, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The plan omitted the rollback procedure", Verdict: "fail", Commit: r.main, Body: `{"finding":"Rollback procedure missing"}`}})
	r.requireDecision(failure, "fail", 0)
	retry := r.firstReturn("prepare", planner, failure, 1)
	r.requireNotStarted(r.snapshot("planner-retry-still-running"), "work", claim.RoleImplementer)
	pass := r.submit(retry, composedWorkerReportInput{
		Facts: report.Facts{Summary: "The revised plan explains the rollback procedure", Verdict: "pass", Commit: r.main, Body: `{}`}})
	r.requireDecision(pass, "pass", 0)
	work := r.start("work", claim.RoleImplementer)
	view := r.snapshot("dependent-work-after-plan-pass")
	requireAttestationInputs(t, view, work.start.Attempt, []dispatch.WorkflowInput{{Attempt: pass.Run}})
	r.requirePrompt(work.start, pass.Summary)
	r.requireReturnCount(view, "prepare", 1)
	r.requireReturnCount(view, "work", 0)
	r.finish(r.starts, r.reports)
}

func returnLifecycleAttester(id, role, input string) map[string]any {
	task := composedTaskAs(id, role)
	task["attests"] = []string{input}
	return task
}

func (r *returnLifecycle) openPull() composedPull {
	r.t.Helper()
	pull := r.openDeliveryPull(r.listener, r.issue, claim.IssueBranch(r.issue), "main")
	if pull.head == r.main || pull.head != r.gitHome.Head(r.t, pull.branch) {
		r.t.Fatalf("fixture pull %d did not introduce implementation on %s: %s", pull.number, pull.branch, pull.head)
	}
	r.pull = &pull
	identity := swapPullIdentity(r.t, pull)
	if r.selected {
		awaitComposedPullIntake(r.t, r.composedOutside, pull, identity, r.snapshots, false)
	} else {
		observeSwapPullAttribution(r.t, r.composedOutside, pull, identity)
	}
	return pull
}

func (r *returnLifecycle) waitForCorrectedPull(pull composedPull) {
	t := r.t
	t.Helper()
	want := swapPullIdentity(t, pull)
	matches := func(read dispatch.WorkflowPull) bool {
		return read.Repository == want.Repository && read.RepositoryID == want.RepositoryID &&
			read.PullID == want.PullID && read.Number == want.Number && read.Head == want.Head &&
			read.Base == want.Base && read.State == "open"
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon's authenticated workflow read for "+pull.head, func() bool {
		seen := r.snapshots.Load()
		if seen == nil || seen.Status != http.StatusOK || seen.Refusal != "" || seen.Issue != r.issue ||
			!slices.ContainsFunc(seen.Pulls, matches) {
			return false
		}
		if !slices.ContainsFunc(r.snapshot("corrected-pull-"+pull.head).PullRequests, matches) {
			t.Fatalf("the daemon observed corrected pull %+v but Dispatch did not retain it", want)
		}
		composedCapture(t, r.name+"-corrected-daemon-intake-"+pull.head+".json", seen)
		return true
	})
}

func (r *returnLifecycle) correctPull(pull composedPull, round int) composedPull {
	t := r.t
	t.Helper()
	head := r.gitHome.Commit(t, pull.branch, map[string]string{"change.txt": fmt.Sprintf("Implementation correction %d\n", round)}, fmt.Sprintf("Correct round %d", round))
	return r.observeCorrectedPull(pull, head)
}

func (r *returnLifecycle) observeCorrectedPull(pull composedPull, revision string) composedPull {
	t := r.t
	t.Helper()
	previous := pull.head
	pull.head = revision
	if head := r.gitHome.Head(t, pull.branch); head != revision {
		t.Fatalf("the source branch %s has %s, want the observed correction %s", pull.branch, head, revision)
	}
	if commits, err := r.gitHome.PullCommits(previous, pull.head); err != nil || len(commits) != 1 || commits[0]["sha"] != pull.head {
		t.Fatalf("the correction did not move the original branch %s by one commit: %s..%s, %+v (%v)", pull.branch, previous, pull.head, commits, err)
	}
	pull.object = maps.Clone(pull.object)
	head := maps.Clone(pull.object["head"].(map[string]any))
	head["sha"] = pull.head
	pull.object["head"] = head
	pull.object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	r.deliveryObservation(r.listener, "synchronize", pull, pull.object)
	r.waitForCorrectedPull(pull)
	return pull
}

func (r *returnLifecycle) workReport(worker composedWorker, pull composedPull, summary string, awaitRetry bool) report.Receipt {
	r.t.Helper()
	return r.submit(worker, composedWorkerReportInput{AwaitNextTask: awaitRetry,
		Facts: report.Facts{Summary: summary, Commit: pull.head, Body: `{}`, PullRequest: pull.result()},
	})
}

func (r *returnLifecycle) requireChecker(worker composedWorker, input report.Receipt, pull composedPull) {
	t := r.t
	t.Helper()
	view := r.snapshot("checker-input-" + worker.start.Attempt)
	requireAttestationInputs(t, view, worker.start.Attempt, []dispatch.WorkflowInput{{Attempt: input.Run, Attests: true}})
	placement := r.placement(worker)
	if input.Commit != pull.head || placement.Repository != composedSourceRepo || placement.Revision != input.Commit ||
		placement.PullRequest != 0 && placement.PullRequest != pull.number || worker.start.Session == input.Session {
		t.Fatalf("checker %s was not an independent session on producer receipt %s at %s: %+v", worker.start.Attempt, input.ID, pull.head, placement)
	}
	r.requirePrompt(worker.start, input.Commit, input.ID, input.Summary)
}

func testReturnPrerequisiteTester(t *testing.T) {
	r := newReturnLifecycle(t, "prerequisite-tester", true)
	task := composedTaskAs("preflight", "tester")
	task["workspace"] = "worktree"
	r.selectTasks(task, composedOutsideTask("work", "preflight"), returnLifecycleAttester("test", "tester", "work"))
	preflight := r.startSelected("preflight", claim.RoleTester, true)
	before := r.snapshot("preflight-before-failure")
	r.requireNotStarted(before, "work", claim.RoleImplementer)
	r.requireNotStarted(before, "test", claim.RoleTester)
	if attempt := attestationAttempt(t, before, preflight.start.Attempt); len(attempt.Inputs) != 0 || len(before.PullRequests) != 0 {
		t.Fatalf("the prerequisite tester did not start as standalone work: %+v", attempt)
	}
	revision := r.requireStandaloneCheckout(preflight)
	failedPreflight := r.submit(preflight, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Preflight failed before any implementation", Commit: revision, Body: `{"finding":"Prerequisite missing"}`}})
	failedResult := r.writeCheck(revision, "fail")
	serial := r.requireCheck(revision, "no", "fail")
	view := r.requireDecision(failedPreflight, "fail", serial)
	r.requireNotStarted(view, "work", claim.RoleImplementer)
	r.requireReturnCount(view, "work", 0)
	preflight = r.firstReturn("preflight", preflight, failedPreflight, 1)
	r.requireNotStarted(r.snapshot("preflight-retry-before-pass"), "work", claim.RoleImplementer)
	revision = r.requireStandaloneCheckout(preflight)
	passedResult := r.writeCheck(revision, "pass")
	if passedResult == failedResult {
		t.Fatalf("opposite ordinary results share the same identity %s", passedResult)
	}
	r.requireCheck(revision, "unknown", "pass_and_fail")
	status, answer := dispatchAnswerAs(t, r.board.base, http.MethodPost, "/api/v1/results/"+failedResult+"/retract", map[string]string{
		"reason": "The first run used an invalid preflight setup. The corrected setup tests the same checkout.",
	}, asPerson)
	var retraction struct {
		ResultID string `json:"result_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &retraction) != nil || retraction.ResultID != failedResult {
		t.Fatalf("retract the incorrect preflight result %s: HTTP %d %s", failedResult, status, answer)
	}
	composedCapture(t, r.name+"-retracted-"+failedResult+".json", json.RawMessage(answer))
	serial = r.requireCheck(revision, "yes", "")
	passedPreflight := r.submit(preflight, composedWorkerReportInput{
		Facts: report.Facts{Summary: "Preflight fixed the missing prerequisite", Commit: revision, Body: `{}`}})
	r.requireDecision(passedPreflight, "pass", serial)

	work := r.start("work", claim.RoleImplementer)
	requireAttestationInputs(t, r.snapshot("work-after-preflight"), work.start.Attempt, []dispatch.WorkflowInput{{Attempt: passedPreflight.Run}})
	r.requirePrompt(work.start, passedPreflight.Summary)
	pull := r.openPull()
	implemented := r.workReport(work, pull, "Implement the change after preflight", true)
	awaitComposedPullIntake(t, r.composedOutside, pull, swapPullIdentity(t, pull), r.snapshots, true)
	tester := r.start("test", claim.RoleTester, preflight.start.Claim)
	r.requireChecker(tester, implemented, pull)
	failedTest := r.submit(tester, composedWorkerReportInput{
		Facts: report.Facts{Summary: "The implementation fails its own test", Commit: pull.head, Body: `{"finding":"Incorrect new behavior"}`}})
	serial = r.recordCheck(pull.head, "fail")
	view = r.requireDecision(failedTest, "fail", serial)
	r.requireReturnCount(view, "test", 0)
	fix := r.firstReturn("work", work, failedTest, 1)
	view = r.snapshot("implementation-return-after-preflight-passed")
	requireAttestationResult(t, view, "preflight", passedPreflight)
	r.requireReturnCount(view, "preflight", 1)
	r.requireReturnCount(view, "work", 1)
	r.requirePrompt(fix.start, failedTest.Commit, failedTest.Summary, failedTest.ID)
	r.finish(r.starts, r.reports)
}

func testReturnFailedReview(t *testing.T) {
	r := newReturnLifecycle(t, "failed-review", true)
	pull := r.openPull()
	workTask := composedOutsideTask("work")
	workTask["repository"], workTask["pull_request"] = composedSourceRepo, pull.number
	r.selectTasks(workTask, returnLifecycleAttester("test", "tester", "work"), returnLifecycleAttester("review", "reviewer", "work"))
	work := r.start("work", claim.RoleImplementer)
	implementation := r.workReport(work, pull, "Propose the first implementation", true)
	tester := r.start("test", claim.RoleTester)
	reviewer := r.start("review", claim.RoleReviewer)
	r.requireChecker(tester, implementation, pull)
	r.requireChecker(reviewer, implementation, pull)

	failure := r.submit(reviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Review found the missing widget case", Verdict: "fail", Commit: pull.head, Body: `{"finding":"Handle the missing widget"}`}})
	waiting := r.requireDecision(failure, "fail", 0)
	if slot := typedPlanSlot(t, waiting, "work"); slot.Attempt != work.start.Attempt {
		t.Fatalf("work returned while the first tester still held its confirmed launch: %+v", slot)
	}
	if a := attestationAttempt(t, waiting, tester.start.Attempt); a.Report != nil || !a.Current {
		t.Fatalf("the first confirmed tester was settled before reporting: %+v", a)
	}
	if !slices.ContainsFunc(waiting.FailureRounds, func(round dispatch.WorkflowFailureRound) bool {
		return slices.Equal(round.Failed, []string{work.start.Attempt}) && len(round.Members) == 2 &&
			slices.Contains(round.Members, reviewer.start.Attempt) && slices.Contains(round.Members, tester.start.Attempt) &&
			slices.Contains(round.Reports, failure.ID)
	}) {
		t.Fatalf("the failure did not retain both confirmed checks in the ordinary round: %+v", waiting.FailureRounds)
	}
	r.recordCheck(pull.head, "pass")
	r.submit(tester, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The first independent test passed", Commit: pull.head, Body: `{}`}})
	fix := r.firstReturn("work", work, failure, 1)
	initial, returned := r.placement(work), r.placement(fix)
	if initial.Repository != composedSourceRepo || initial.PullRequest != pull.number ||
		returned.Repository != initial.Repository || returned.PullRequest != initial.PullRequest ||
		returned.Workspace != initial.Workspace || returned.PlaceKey != initial.PlaceKey {
		t.Fatalf("the original implementer was not returned to the same pull and workspace: %+v then %+v", initial, returned)
	}
	r.requirePrompt(fix.start, "Report receipt "+failure.ID+" (attempt "+failure.Run)

	nextPull := r.correctPull(pull, 1)
	corrected := r.workReport(fix, nextPull, "Correct the missing widget case", false)
	freshTester, freshReviewer := r.nextWorkerDelivery(tester), r.restartedWorker(r.home, reviewer, nextPull.head)
	r.observeStart("test", freshTester.start)
	r.observeStart("review", freshReviewer.start)
	r.requireChecker(freshTester, corrected, nextPull)
	r.requireChecker(freshReviewer, corrected, nextPull)
	serial := r.recordCheck(nextPull.head, "pass")
	testPass := r.submit(freshTester, composedWorkerReportInput{
		Facts: report.Facts{Summary: "Independent test passed on the corrected head", Commit: nextPull.head, Body: `{}`}})
	reviewPass := r.submit(freshReviewer, composedWorkerReportInput{
		Facts: report.Facts{Summary: "Independent review passed on the corrected head", Verdict: "pass", Commit: nextPull.head, Body: `{}`}})
	r.requireDecision(testPass, "pass", serial)
	view := r.requireDecision(reviewPass, "pass", 0)
	r.requireReturnCount(view, "work", 1)
	r.requireReturnCount(view, "test", 0)
	r.requireReturnCount(view, "review", 0)
	r.finish(r.starts, r.reports)
}

func provisionReturnTaskCopies(r *returnLifecycle) {
	t := r.t
	t.Helper()
	issue, err := workspace.Location(r.home.cfg.StateDir, ghrepo.MustParse(composedSourceRepo), r.issue)
	if err != nil {
		t.Fatal(err)
	}
	issue.DefaultBranch = "main"
	for _, parent := range []string{filepath.Dir(issue.Clone), filepath.Dir(issue.Dir)} {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := fixturegit.Isolated(t, t.TempDir())
	jj := fixturegit.CompiledJJ(t)
	git.Run(filepath.Dir(issue.Clone), jj, "git", "clone", "--colocate", r.gitHome.Dir(), issue.Clone)
	git.Run(issue.Clone, jj, "config", "set", "--repo", "git.abandon-unreachable-commits", "false")
	git.Run(issue.Clone, jj, "workspace", "add", issue.Dir, "--name", filepath.Base(issue.Dir), "-r", "main", "--sparse-patterns", "empty")
	git.Run(issue.Dir, jj, "sparse", "reset")
	runner := workspace.NewRunnerIn(procgroup.NoReaper, git.Env, workspace.CommandTimeout,
		map[string]string{"git": fixturegit.CompiledGit(t), "jj": jj})
	r.workerRuntimes[r.home].openTaskCopy = func(spec runtime.SpawnSpec) string {
		t.Helper()
		if spec.TaskWorktree == nil || spec.Repository != issue.Repo || spec.Issue != r.issue {
			t.Fatalf("the worker launch did not name its assigned worktree: %+v", spec.TaskWorktree)
		}
		git.Run(issue.Clone, "git", "fetch", "--quiet", "origin")
		copy, err := workspace.ProvisionTaskAt(t.Context(), runner, issue, spec.TaskWorktree.Name, spec.TaskWorktree.Revision,
			func(line string) { t.Log(line) }, nil, workspace.ReviewOrigin{})
		if err != nil {
			t.Fatalf("open the actual worktree of %s at %s: %v", spec.TaskWorktree.Name, spec.TaskWorktree.Revision, err)
		}
		return copy.Dir
	}
}

func testReturnParallelCopyReplacement(t *testing.T) {
	r := newConfiguredReturnLifecycle(t, "parallel-copy-replacement", false, provisionReturnTaskCopies)
	r.name = "parallel-copy-replacement"
	pullA := r.openPull()
	pullB := r.openDeliveryPull(r.listener, r.issue, claim.TaskBranch(r.issue, "b"), "main")
	if pullA.head == pullB.head {
		t.Fatal("the two task branches need different commits")
	}
	task := func(id string, pull composedPull) map[string]any {
		work := composedOutsideTask(id)
		work["repository"], work["pull_request"], work["workspace"] = composedSourceRepo, pull.number, "worktree"
		return work
	}
	r.selectTasks(task("a", pullA), task("b", pullB), returnLifecycleAttester("review-a", "reviewer", "a"),
		returnLifecycleAttester("review-b", "reviewer", "b"))
	a := r.startSelected("a", claim.RoleImplementer, true)
	b := r.startSelected("b", claim.RoleImplementer, true)
	for _, row := range []struct {
		worker composedWorker
		head   string
	}{{a, pullA.head}, {b, pullB.head}} {
		if got := r.placement(row.worker); got.Workspace != "worktree" || got.Revision != row.head || row.worker.start.Checkout != row.head {
			t.Fatalf("worker %s: placement %+v and checkout %s, want its own copy at %s", row.worker.start.Task, got, row.worker.start.Checkout, row.head)
		}
	}
	cwd := func(w composedWorker) string {
		t.Helper()
		ticks, running, err := startTicks(w.start.PID)
		if err != nil || !running || ticks != w.start.StartTicks {
			t.Fatalf("worker %+v: /proc start ticks %d, running %t, error %v", w.start, ticks, running, err)
		}
		dir, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", w.start.PID))
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dirA, dirB := cwd(a), cwd(b)
	if dirA == dirB || a.start.PID == b.start.PID || a.start.Claim == b.start.Claim {
		t.Fatal("A and B did not overlap in different processes and checkouts")
	}
	submit := func(w composedWorker, pull composedPull, next, held bool) report.Receipt {
		t.Helper()
		return r.submit(w, composedWorkerReportInput{AwaitNextTask: next, WaitForStop: held, ReportCheckout: true,
			Facts: report.Facts{Summary: "Report the revision checked out by the worker", PullRequest: pull.result(), Body: `{}`}})
	}
	original := submit(a, pullA, true, false)
	unchanged := submit(b, pullB, false, true)
	const fileB, kept = "b-local.txt", "B's local commit\n"
	localB := b.editCheckout(t, fileB, kept, true)
	const dirty = "B's unsaved edit\n"
	b.editCheckout(t, fileB, dirty, false)
	git := fixturegit.Isolated(t, t.TempDir())
	checkB := func(progress ...string) {
		t.Helper()
		dir := cwd(b)
		body, err := os.ReadFile(filepath.Join(dir, fileB))
		wantStatus := "M " + fileB
		for _, path := range progress {
			wantStatus += "\n?? " + path
		}
		if dir != dirB || err != nil || string(body) != dirty ||
			git.Run(dir, "git", "rev-parse", "HEAD") != localB || git.Run(dir, "git", "rev-parse", "HEAD^") != pullB.head ||
			git.Run(dir, "git", "show", "HEAD:"+fileB) != strings.TrimSpace(kept) || git.Run(dir, "git", "status", "--porcelain", "--untracked-files=all") != wantStatus ||
			r.gitHome.Head(t, pullB.branch) != pullB.head {
			t.Fatalf("B did not keep its unpublished commit and unsaved file: process %+v, cwd %q, file %q (%v)", b.start, dir, body, err)
		}
	}
	checkB()
	reviewer := r.startSelected("review-a", claim.RoleReviewer, false)
	failure := r.submit(reviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Request another revision of A only", Verdict: "fail", Commit: pullA.head, Body: `{}`}})
	r.requireDecision(failure, "fail", 0)
	returned := r.firstReturn("a", a, failure, 1)
	const correctionFile, correction = "change.txt", "A addressed the review\n"
	advanced := returned.changeCheckout(t, composedCheckoutEdit{
		Path: correctionFile, Contents: correction, Commit: true, PushBranch: pullA.branch,
	})
	if dir := cwd(returned); dir != dirA || git.Run(dir, "git", "rev-parse", "HEAD") != advanced {
		t.Fatalf("A did not advance its own checkout %s to %s before replacement: %s", dirA, advanced, dir)
	}
	nextPull := r.observeCorrectedPull(pullA, advanced)
	const draftA, pendingA = "a-uncommitted.txt", "A left a local edit in its original copy\n"
	if head := returned.editCheckout(t, draftA, pendingA, false); head != nextPull.head ||
		git.Run(dirA, "git", "status", "--porcelain", "--", draftA) != "?? "+draftA {
		t.Fatalf("A did not leave an uncommitted file in its own copy at %s", nextPull.head)
	}
	const progressB, progressed = "other-work.txt", "B kept writing while A was replaced\n"
	if got := b.editCheckout(t, progressB, progressed, false); got != localB {
		t.Fatalf("B wrote at %s, want its unpublished %s", got, localB)
	}
	checkB(progressB)

	pods := r.workerRuntimes[r.home]
	locator := func(w composedWorker) runtime.Locator {
		t.Helper()
		var found []runtime.Locator
		for _, launch := range pods.launchesFor(r.issue) {
			if launch.spec.Claim == w.start.Claim && launch.spec.Generation == w.start.Generation && launch.locator.Incarnation != "" {
				found = append(found, launch.locator)
			}
		}
		if len(found) != 1 {
			t.Fatalf("worker %+v has %d matching process locators, want one", w.start, len(found))
		}
		return found[0]
	}
	prior := locator(returned)
	sup := r.supervisor.Load()
	if sup == nil {
		t.Fatal("the daemon did not expose its running supervisor")
	}
	ctx := t.Context()
	m, unpin, found, err := sup.MachineOf(ctx, returned.start.Claim)
	if err != nil || !found {
		t.Fatalf("lookup of A's running claim: found %t (%v)", found, err)
	}
	defer unpin()
	if live := m.View().Claim; live.Generation != returned.start.Generation || live.Locator == nil ||
		composedProcessOf(*live.Locator) != composedProcessOf(prior) {
		t.Fatalf("A's live claim %+v did not name predecessor locator %+v", live, prior)
	}
	requireReplacementStarts := func(want int, generation uint64) {
		t.Helper()
		starts := 0
		for _, call := range pods.Calls() {
			if call.Spec.Claim != returned.start.Claim || call.Spec.Generation <= returned.start.Generation ||
				(call.Method != "Spawn" && call.Method != "Resume") {
				continue
			}
			if call.Spec.Generation != generation || call.Method != "Resume" {
				t.Fatalf("A's replacement used %s at generation %d, want Resume at %d", call.Method, call.Spec.Generation, generation)
			}
			starts++
		}
		if starts != want {
			t.Fatalf("A's claim made %d later starts, want %d", starts, want)
		}
	}
	requireReplacementStarts(0, 0)
	composedCapture(t, "parallel-copy-no-successor-before-exit.json", true)
	if err := pods.StopTaskScope(ctx, prior, returned.start.Generation); err != nil {
		t.Fatalf("end the exact predecessor process: %v", err)
	}
	if ticks, live, err := startTicks(returned.start.PID); err != nil || live && ticks == returned.start.StartTicks {
		t.Fatalf("A's predecessor PID %d at %d ticks still answers: live %t, ticks %d, error %v",
			returned.start.PID, returned.start.StartTicks, live, ticks, err)
	}
	ended, err := pods.Probe(ctx, prior)
	if err != nil || ended.Kind != runtime.Gone || composedProcessOf(ended.Locator) != composedProcessOf(prior) {
		t.Fatalf("the runtime did not observe the predecessor exit: %+v (%v)", ended, err)
	}
	pods.Emit(ended)
	composedCapture(t, "parallel-copy-predecessor-observed.json", true)
	replacement := r.workerForTaskAfter(r.home, r.issue, claim.RoleImplementer, a.start.Task, true, a.start.Generation)
	composedCapture(t, "parallel-copy-replacement-connected.json", true)
	r.observeStart("a", replacement.start)
	if replacement.start.Attempt != returned.start.Attempt || replacement.start.Claim != returned.start.Claim ||
		replacement.start.Session != returned.start.Session || replacement.start.Launch != returned.start.Launch+1 ||
		replacement.start.PID == returned.start.PID || replacement.start.Generation <= returned.start.Generation ||
		replacement.start.BindingID == returned.start.BindingID {
		t.Fatalf("A did not resume the returned task in a new process: initial %+v, returned %+v, replacement %+v", a.start, returned.start, replacement.start)
	}
	if got := r.placement(replacement); got.Revision != nextPull.head || replacement.start.Checkout != nextPull.head {
		t.Fatalf("replacement placement names %s and its physical checkout has %s, want the changed assignment %s", got.Revision, replacement.start.Checkout, nextPull.head)
	}
	dirReplacement := cwd(replacement)
	if dirReplacement != dirA || dirReplacement == dirB {
		t.Fatalf("replacement must reopen A's copy %q, not B's %q or a new one: %q", dirA, dirB, dirReplacement)
	}
	if head := git.Run(dirReplacement, "git", "rev-parse", "--verify", "HEAD"); head != nextPull.head {
		t.Fatalf("the observer read replacement A's actual head %s, want %s", head, nextPull.head)
	}
	if body, err := os.ReadFile(filepath.Join(dirReplacement, draftA)); err != nil || string(body) != pendingA {
		t.Fatalf("A's replacement did not keep its predecessor's unpublished file: %q (%v)", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(dirReplacement, correctionFile)); err != nil || string(body) != correction {
		t.Fatalf("A's replacement did not open the file written by its predecessor: %q (%v)", body, err)
	}
	replacementLoc := locator(replacement)
	if live := m.View().Claim; live.Generation != replacement.start.Generation || live.Locator == nil ||
		composedProcessOf(*live.Locator) != composedProcessOf(replacementLoc) {
		t.Fatalf("A's live claim %+v did not name replacement locator %+v", live, replacementLoc)
	}
	stops := len(pods.CallsOf("Stop"))
	if err := m.StopTaskProcess(ctx, returned.start.Generation); err == nil || len(pods.CallsOf("Stop")) != stops {
		t.Fatalf("stale stop of A's generation %d reached the replacement: error %v", returned.start.Generation, err)
	}
	if err := pods.StopTaskScope(t.Context(), prior, returned.start.Generation); err != nil {
		t.Fatalf("a repeated stop of the ended process: %v", err)
	}
	const afterStop, written = "after-stop.txt", "Replacement still writes\n"
	if head := replacement.editCheckout(t, afterStop, written, false); head != nextPull.head {
		t.Fatalf("replacement wrote after the stale stop at %s, want %s", head, nextPull.head)
	}
	if body, err := os.ReadFile(filepath.Join(cwd(replacement), afterStop)); err != nil || string(body) != written {
		t.Fatalf("replacement's post-stop file = %q (%v), want %q", body, err, written)
	}
	if body, err := os.ReadFile(filepath.Join(cwd(b), progressB)); err != nil || string(body) != progressed {
		t.Fatalf("B's independent progress file = %q (%v), want %q", body, err, progressed)
	}
	const progressAfter, wroteAfter = "other-work-after-replacement.txt", "B wrote after A was replaced\n"
	if got := b.editCheckout(t, progressAfter, wroteAfter, false); got != localB {
		t.Fatalf("B wrote after A's replacement at %s, want its unpublished %s", got, localB)
	}
	if body, err := os.ReadFile(filepath.Join(cwd(b), progressAfter)); err != nil || string(body) != wroteAfter {
		t.Fatalf("B's post-replacement progress = %q (%v), want %q", body, err, wroteAfter)
	}
	checkB(progressAfter, progressB)

	if original.Commit != pullA.head || unchanged.Commit != pullB.head {
		t.Fatalf("the original reports must match their separate checkouts: A %s, B %s", original.Commit, unchanged.Commit)
	}
	r.assertSingleWorkerReport("workspace-receipt-"+original.ID, original)
	changed := submit(replacement, nextPull, false, true)
	if changed.Commit != nextPull.head {
		t.Fatalf("the replacement reported %s, want %s", changed.Commit, nextPull.head)
	}
	r.assertSingleWorkerReport("workspace-receipt-"+changed.ID, changed)
	r.assertSingleWorkerReport("workspace-receipt-"+unchanged.ID, unchanged)
	checker := r.restartedWorker(r.home, reviewer, nextPull.head)
	r.observeStart("review-a", checker.start)
	r.requireChecker(checker, changed, nextPull)
	currentReview := report.Facts{Summary: "Review the replacement's reported revision", Verdict: "pass", Commit: nextPull.head, Body: `{}`}
	staleReview, swappedReview := currentReview, currentReview
	staleReview.Commit, swappedReview.Commit = original.Commit, unchanged.Commit
	r.submit(checker, composedWorkerReportInput{Facts: currentReview, RefusalProbes: []report.Facts{staleReview, swappedReview}})
	view := r.snapshot("parallel-checkout-reports")
	for _, row := range []struct {
		worker  composedWorker
		receipt report.Receipt
	}{{replacement, changed}, {b, unchanged}} {
		a := attestationAttempt(t, view, row.worker.start.Attempt)
		if !a.Current || a.Report == nil || a.Report.ID != row.receipt.ID || a.Report.Commit != row.receipt.Commit {
			t.Fatalf("attempt %s did not retain report %s at %s: %+v", row.worker.start.Attempt, row.receipt.ID, row.receipt.Commit, a)
		}
		t.Logf("receiver kept report %s at %s from attempt %s/launch %d generation %d PID %d start ticks %d",
			row.receipt.ID, row.receipt.Commit, row.worker.start.Attempt, row.worker.start.Launch,
			row.worker.start.Generation, row.worker.start.PID, row.worker.start.StartTicks)
	}
	requireReplacementStarts(1, replacement.start.Generation)
	attempt := attestationAttempt(t, view, returned.start.Attempt)
	if !slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == returned.start.Launch && launch.Retired && launch.EndedAt != nil
	}) || slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number > replacement.start.Launch
	}) {
		t.Fatalf("Dispatch did not retire A's predecessor and keep exactly one successor: %+v", attempt.Launches)
	}
	t.Logf("B kept unpublished commit %s and %s in %s", localB, fileB, dirB)
	composedCapture(t, "parallel-copy-verdict.json", map[string]any{
		"original_a": a.start, "replacement_a": replacement.start, "b": b.start,
		"a_previous_report": original.ID, "a_report": changed.ID, "b_report": unchanged.ID,
		"previous_a_checkout": dirA, "replacement_checkout": dirReplacement, "b_checkout": dirB,
		"a_uncommitted_file_kept": true, "replacement_head_read_independently": true,
		"b_unpushed": localB, "b_dirty": fileB, "b_progress": progressB,
		"b_wrote_after_replacement": true,
		"replacement_still_writes":  true, "stale_stop_refused": true,
		"stale_revision_refused": true, "swapped_revision_refused": true,
		"one_replacement_start": true,
	})
	r.finish(r.starts, r.reports)
}

func testReturnAcceptance(t *testing.T) {
	r := newReturnLifecycle(t, "acceptance", true)
	pull := r.openPull()
	workTask := composedOutsideTask("work")
	workTask["repository"], workTask["pull_request"] = composedSourceRepo, pull.number
	owner := returnLifecycleAttester(composedReviewOwner, "acceptance", "test")
	owner["agent"], owner["needs"] = "owner", []string{"test"}
	prompts := r.watchOwnerPrompts(r.issue)
	r.selectTasks(workTask, returnLifecycleAttester("test", "tester", "work"), owner)
	work := r.start("work", claim.RoleImplementer)
	implementation := r.workReport(work, pull, "Submit work for the acceptance case", false)
	tester := r.start("test", claim.RoleTester)
	r.requireChecker(tester, implementation, pull)
	r.requireNotStarted(r.snapshot("acceptance-awaits-tester-pass"), composedReviewOwner, claim.RoleArchitect)
	serial := r.recordCheck(pull.head, "pass")
	pass := r.submit(tester, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The tester's original check passed", Commit: pull.head, Body: `{}`}})
	r.requireDecision(pass, "pass", serial)
	frame := r.observeOwnerAcceptance("acceptance-after-tester-pass", pull, pass, prompts)
	r.requirePrompt(composedWorkerStart{
		Issue: r.issue, Task: frame.TaskLaunch.Task, Attempt: frame.TaskLaunch.Attempt,
		Launch: frame.TaskLaunch.Launch, Delivery: frame.DeliveryID,
	}, pass.Summary, pass.ID)

	client, session := r.architectClient(composedTeam{rig: r.home, issue: r.issue})
	launch := frame.TaskLaunch
	binding, err := composedReportBinding(frame.Message, composedWorkerStart{Issue: r.issue, Attempt: launch.Attempt, Launch: launch.Launch})
	if err != nil {
		t.Fatal(err)
	}
	write := report.Submission{
		Launch: launch.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "Acceptance needs the tester to exercise the failure path", Commit: pull.head, Verdict: "fail"},
	}
	path := "/api/v2/issues/" + r.issue + "/runs/" + launch.Attempt + "/reports"
	write.FailedTasks = []string{"work"}
	key, err := dispatch.ForwardReportKey(r.issue, launch.Attempt, write)
	if err != nil {
		t.Fatal(err)
	}
	refused := r.callKeyedWith(client, "acceptance-cannot-return-unattested-work", http.MethodPut, path, key, write, http.StatusBadRequest)
	var refusal composedWorkerRefusal
	if err := json.Unmarshal(refused, &refusal); err != nil || refusal.Code != "RUN_REPORT_INPUT" {
		t.Fatalf("the ordinary report route did not refuse the unassigned implementer as a failure target: %s (%v)", refused, err)
	}
	if a := attestationAttempt(t, r.snapshot("acceptance-after-refusal"), launch.Attempt); a.Report != nil {
		t.Fatalf("the refused acceptance report left a durable result: %+v", a.Report)
	}
	write.FailedTasks = []string{"test"}
	key, err = dispatch.ForwardReportKey(r.issue, launch.Attempt, write)
	if err != nil {
		t.Fatal(err)
	}
	answer := r.callKeyedWith(client, "acceptance-names-tester", http.MethodPut, path, key, write, http.StatusOK)
	var failure report.Receipt
	if err := json.Unmarshal(answer, &failure); err != nil || failure.ID == "" || failure.Status != report.Accepted ||
		!failure.ForLaunch(r.issue, launch.Attempt, launch.Launch, session) || !failure.Facts.SameAs(write.Facts) {
		t.Fatalf("Dispatch did not record the bound architect's finding against the tester: %s (%v)", answer, err)
	}
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
	r.requireDecision(failure, "fail", 0)
	returned := r.firstReturn("test", tester, failure, 1)
	r.requireChecker(returned, implementation, pull)
	view := r.snapshot("acceptance-returned-only-the-tester")
	requireAttestationResult(t, view, "work", implementation)
	r.requireReturnCount(view, "work", 0)
	if a := attestationAttempt(t, view, returned.start.Attempt); a.Report != nil || a.PassStands {
		t.Fatalf("the returned tester counted as done before reporting: %+v", a)
	}
	r.finish(r.starts, r.reports)
}

func testReturnSixRounds(t *testing.T) {
	notices := newNoticeListener()
	r := newReturnLifecycle(t, "six-rounds", true, notices)
	pull := r.openPull()
	workTask := composedOutsideTask("work")
	workTask["repository"], workTask["pull_request"] = composedSourceRepo, pull.number
	r.selectTasks(workTask, returnLifecycleAttester("test", "tester", "work"), returnLifecycleAttester("review", "reviewer", "work"))
	work := r.start("work", claim.RoleImplementer)
	var tester, reviewer composedWorker
	const before = "Fixture delivery before the third review failure"
	const after = "Fixture delivery after the third return and fresh check launches"
	var beforeNotices []listenerPublish
	for round := 1; round <= 6; round++ {
		implementation := r.workReport(work, pull, fmt.Sprintf("Propose implementation round %d", round), round < 6)
		if round == 1 {
			tester = r.start("test", claim.RoleTester)
			reviewer = r.start("review", claim.RoleReviewer)
		} else {
			tester, reviewer = r.nextWorkerDelivery(tester), r.restartedWorker(r.home, reviewer, pull.head)
			r.observeStart("test", tester.start)
			r.observeStart("review", reviewer.start)
		}
		r.requireChecker(tester, implementation, pull)
		r.requireChecker(reviewer, implementation, pull)
		r.requireCoordination(tester.start, round-1)
		r.requireCoordination(reviewer.start, round-1)
		if round == 3 {
			beforeNotices = r.noticeBoundary(notices, before)
		}
		if round == 4 {
			afterNotices := r.noticeBoundary(notices, after)
			r.requireNoCountNotice(beforeNotices, afterNotices, before, after)
		}

		reviewVerdict, testVerdict := "pass", "pass"
		if round <= 3 {
			reviewVerdict = "fail"
		} else if round <= 5 {
			testVerdict = "fail"
		}
		review := r.submit(reviewer, composedWorkerReportInput{AwaitNextTask: round < 6,
			Facts: report.Facts{Summary: fmt.Sprintf("Review round %d: %s", round, reviewVerdict), Commit: pull.head,
				Verdict: reviewVerdict, Body: `{"finding":"Review of the proposed widget"}`}})
		if reviewVerdict == "fail" {
			r.requireDecision(review, "fail", 0)
		}
		serial := r.recordCheck(pull.head, testVerdict)
		tested := r.submit(tester, composedWorkerReportInput{AwaitNextTask: round < 6,
			Facts: report.Facts{Summary: fmt.Sprintf("Independent test round %d: %s", round, testVerdict), Commit: pull.head,
				Body: `{"finding":"Behavior of the widget on the assigned revision"}`}})
		if testVerdict == "fail" {
			r.requireDecision(tested, "fail", serial)
		}
		if round == 6 {
			r.requireDecision(review, "pass", 0)
			final := r.requireDecision(tested, "pass", serial)
			r.requireReturnCount(final, "work", 5)
			r.requireReturnCount(final, "test", 0)
			r.requireReturnCount(final, "review", 0)
			break
		}
		finding := review
		if testVerdict == "fail" {
			finding = tested
		}
		work = r.firstReturn("work", work, finding, round)
		r.requireCoordination(work.start, round)
		pull = r.correctPull(pull, round)
	}
	topic := notify.RoleTopicPrefix + string(r.home.architectToken(r.issue))
	r.requireNoCountNotice(beforeNotices, notices.acceptedOn(topic), before, after)
	r.finish(r.starts, r.reports)
}

func (r *returnLifecycle) requireCoordination(start composedWorkerStart, failedRounds int) {
	r.t.Helper()
	prompt := r.requirePrompt(start)
	const coordination = "Plan the fix together"
	if got, want := strings.Contains(prompt, coordination), failedRounds >= 3; got != want {
		r.t.Errorf("task %s attempt %s after %d failed rounds received coordination=%t, want %t. Prompt: %s",
			start.Task, start.Attempt, failedRounds, got, want, prompt)
	}
}

func (r *returnLifecycle) noticeBoundary(listener *noticeListener, marker string) []listenerPublish {
	t := r.t
	t.Helper()
	architect := r.home.architectToken(r.issue)
	topic := notify.RoleTopicPrefix + string(architect)
	row := mustOutboxRow(t, r.issue, record.RoleMessage{Role: string(architect), Body: marker}, time.Now())
	enqueueOutbox(t, r.home.pool, r.records, row)
	var observed []listenerPublish
	testwait.WithinPolling(t, outboxLease+15*time.Second, testwait.Poll, "the architect's listener to accept "+marker, func() bool {
		observed = listener.acceptedOn(topic)
		return slices.ContainsFunc(observed, func(m listenerPublish) bool { return m.Message == marker && m.DedupeKey != "" })
	})
	composedCapture(t, r.name+"-architect-"+strings.ReplaceAll(marker, " ", "-")+".json", observed)
	return observed
}

func (r *returnLifecycle) requireNoCountNotice(before, after []listenerPublish, beforeMarker, afterMarker string) {
	t := r.t
	t.Helper()
	first := slices.IndexFunc(before, func(m listenerPublish) bool { return m.Message == beforeMarker })
	if first < 0 || len(after) <= first || !slices.Equal(before[:first+1], after[:first+1]) {
		t.Fatalf("UNKNOWN: the architect's notice population lost its before marker: %v then %v", before, after)
	}
	if got := slices.DeleteFunc(slices.Clone(after[first+1:]), returnLifecycleTaskDone); len(got) != 1 || got[0].Message != afterMarker {
		t.Fatalf("the architect received a separate notice between the third-round boundary and the capture: %+v", got)
	}
}

func returnLifecycleTaskDone(m listenerPublish) bool {
	var notice record.Notice
	return json.Unmarshal([]byte(m.Payload), &notice) == nil && notice.Kind == record.TaskFinishedNotice &&
		notice.TaskFinished != nil && notice.TaskFinished.Ended == "done"
}
