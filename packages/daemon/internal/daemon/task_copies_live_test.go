//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const taskCopiesControlEnv = "TASK_COPIES_CONTROL"

var taskCopiesControls = map[string]string{
	"rows-deleted":              "two-tasks-two-copies",
	"working-copy-drops-branch": "two-tasks-two-copies",
	"no-needs":                  "d-starts-from-the-join",
	"starts-unrecorded":         "d-starts-from-the-join",
	"no-repair":                 "join-conflict-repaired",
	"lasts-unrecorded":          "join-conflict-repaired",
	"implementer-gone":          "one-pod",
	"calls-unread":              "one-pod",
}

const taskCopiesFaultEnv = "TASK_COPIES_FAULT"

var taskCopiesFaults = map[string]string{
	"plan-unread":       "two-tasks-two-copies",
	"a-results-omitted": "d-starts-from-the-join",
	"a-review-omitted":  "d-starts-from-the-join",
	"one-launch-unread": "one-pod",
	"d-omits-c":         "d-starts-from-the-join",
	"e-wrong-opener":    "e-publishes-tested-delivery",
	"e-tester-main":     "e-publishes-tested-delivery",
}

var taskCopiesInputLine = regexp.MustCompile(`(?m)^Input (\S+) at ([0-9a-f]{40}): `)

type taskCopiesLive struct {
	*liveTasksRun
	fixture      *composedOutside
	processes    *composedWorkerRuntime
	main         string
	a            composedWorker
	receipts     map[string]report.Receipt
	steps        map[string]taskStep
	participants map[string][]composedWorkerStart
	deliverE     bool
}

//nolint:paralleltest // The script supplies one broker and evidence directory.
func TestTaskCopiesLive(t *testing.T) {
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" {
		t.Skip("scripts/e2e/task-copies.sh supplies the real services")
	}
	evidence := os.Getenv(liveDaemonLogEnv)
	if evidence == "" {
		evidence = filepath.Join(t.TempDir(), "daemon.log")
	}
	t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", filepath.Dir(evidence))
	var gitRig atomic.Pointer[tasksRig]
	f := newComposedOutsideWithServices(t, "task-copies", func(w http.ResponseWriter, req *http.Request) bool {
		r := gitRig.Load()
		return r != nil && r.serveTaskGitCommit(w, req, composedSourceRepo)
	}, true, liveCheckout(t), nats)
	f.home.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	tune := f.home.tune
	f.home.tune = func(o *overrides) {
		tune(o)
		o.clock = nil
		o.outboxSweep = time.Second
		o.podLoadSettle = tasksRigLoadSettle
	}
	f.withholdControllerTicks()
	main := f.gitHome.Commit(t, "main", map[string]string{"x.txt": tasksMainLine}, "x.txt holds one line")
	r := &tasksRig{
		ownerStepsRig: &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t}}},
		repo: f.gitHome, root: t.TempDir(),
	}
	r.git = fixturegit.Isolated(t, filepath.Join(r.root, "home"))
	gitRig.Store(r)
	control := liveControlOf(t, taskCopiesControlEnv, taskCopiesControls)
	variable, controls := taskCopiesControlEnv, taskCopiesControls
	if fault := liveControlOf(t, taskCopiesFaultEnv, taskCopiesFaults); fault != "" {
		if control != "" {
			t.Fatal("select one task-copies control at a time")
		}
		variable, controls, control = taskCopiesFaultEnv, taskCopiesFaults, fault
	}
	processes := f.workerRuntimes[f.home]
	r.rt = processes.Runtime
	r.pod = &tasksPod{Runtime: r.rt, rig: r, pods: map[string]string{}, copies: map[string]podCopy{}, dropsBranch: control == "working-copy-drops-branch"}
	processes.taskCopiesPod = r.pod
	l := &taskCopiesLive{
		liveTasksRun: &liveTasksRun{tasksRig: r, variable: variable, controls: controls, control: control},
		fixture: f, processes: processes, main: main, participants: map[string][]composedWorkerStart{},
		deliverE: control == "" || control == "e-wrong-opener" || control == "e-tester-main",
	}
	var listener *statesListener
	if l.deliverE {
		listener = f.deliveryListener()
	}
	example := f.issue(f.home, "Independent tasks and their joined inputs", "backlog", "")
	conflict := f.issue(f.home, "Conflicting task inputs", "backlog", "")
	f.home.boot()
	l.announce()
	l.check("two-tasks-two-copies", func() {
		l.selectPlan(example, false)
		l.twoTasksTwoCopies()
	})
	var finishExample func()
	l.check("d-starts-from-the-join", func() { finishExample = l.dStartsFromTheJoin(listener) })
	l.check("join-conflict-repaired", func() {
		l.selectPlan(conflict, true)
		l.twoTasksTwoCopies()
		l.joinConflictRepaired()
	})
	if l.deliverE {
		l.check("e-publishes-tested-delivery", finishExample)
	}
	l.check("one-pod", func() { l.onePod(example.Key, conflict.Key) })
}

func (l *taskCopiesLive) branch(id string) string {
	if id == "a" {
		return claim.IssueBranch(l.key)
	}
	return claim.TaskBranch(l.key, id)
}

func (l *taskCopiesLive) selectPlan(issue scratchIssue, conflicting bool) {
	l.t.Helper()
	l.key, l.conflicting = issue.Key, conflicting
	l.receipts, l.steps = map[string]report.Receipt{}, map[string]taskStep{}
	l.preparedHeads, l.lasts = map[string]string{}, map[string]string{}
	l.conflictedInput, l.joinRepaired = "", ""

	needs := map[string][]string{
		"c": {"b", "review-b"}, "d": {"a", "review-a", "c", "review-c"}, "e": {"d", "review-d"},
	}
	if !conflicting && l.control == "no-needs" {
		delete(needs, "c")
		needs["e"] = append(needs["e"], "b")
	}
	if !conflicting {
		switch l.control {
		case "a-results-omitted":
			needs["d"] = []string{"c", "review-c"}
		case "a-review-omitted":
			needs["d"] = []string{"a", "c", "review-c"}
		}
	}
	var plan []map[string]any
	var markdown strings.Builder
	for _, id := range examplePlan.order {
		text := fmt.Sprintf("Write %s.txt, the work of task %s.", id, id)
		if id == "e" {
			text = "Prepare the branch from its inputs without changing the tree."
			if !conflicting && l.deliverE {
				text = "Publish the unchanged joined branch and open its pull request into main."
			}
		}
		from := ""
		if id != "a" && id != "b" && (id != "c" || len(needs["c"]) != 0) {
			from = " --from <revision>"
		}
		placement := ""
		if id != "a" {
			placement = ` workspace="worktree"`
		}
		fmt.Fprintf(&markdown, ":::plan_task{#%s%s}\n`legion working-copy --branch %s%s`\n\n%s\n:::\n\n", id, placement, l.branch(id), from, text)
		task := composedOutsideTask(id, needs[id]...)
		task["agent"] = id
		if id == "e" && !conflicting && l.deliverE {
			task["merges"] = true
		}
		plan = append(plan, task)
		if id != "e" {
			review := "review-" + id
			fmt.Fprintf(&markdown, ":::plan_task{#%s}\nReview %s at its reported revision.\n:::\n\n", review, id)
			task := composedTaskAs(review, "reviewer", id)
			task["agent"] = review
			task["attests"] = []string{id}
			plan = append(plan, task)
		}
	}
	if !conflicting && l.deliverE {
		markdown.WriteString(":::plan_task{#test-e}\nTest the published E branch and report its exact head.\n:::\n\n")
		test := composedTaskAs("test-e", "tester", "e")
		test["agent"], test["attests"] = "test-e", []string{"e"}
		plan = append(plan, test)
	}
	doc := l.fixture.home.uploadDocument(l.key, "plan.md", markdown.String())
	selected := l.fixture.ownerPlan("select-"+l.key, l.key, doc, 1, plan...)
	if before := l.workflow("selected"); before.Plan == nil || before.Plan.ID != selected || len(before.Tasks) != len(plan) {
		l.t.Fatalf("Dispatch did not enumerate the selected plan %s and its %d tasks: %+v", selected, len(plan), before)
	}
	if !conflicting && l.control == "rows-deleted" {
		l.deleteSelectedPlan(selected, len(plan))
	}
	after := l.workflow("before-admit")
	if !conflicting && l.control == "plan-unread" {
		after.Plan = nil
	}
	if after.Plan == nil && len(after.Tasks) == 0 {
		l.nothingRead("Dispatch enumerated no selected tasks for %s", l.key)
	}
	gotPlan := ""
	if after.Plan != nil {
		gotPlan = after.Plan.ID
	}
	if gotPlan != selected || len(after.Tasks) != len(plan) {
		l.t.Fatalf("Dispatch enumerated plan %q with %d tasks, want %q with %d", gotPlan, len(after.Tasks), selected, len(plan))
	}
	l.fixture.admitWithApprovedSpec(l.fixture.home, issue)
	architect := l.fixture.home.architects[l.key]
	if architect.session == "" || architect.launch.Claim == "" || architect.launch.Generation == 0 {
		l.nothingRead("no registered architect for %s", l.key)
	}
	l.participants[l.key] = []composedWorkerStart{{Claim: architect.launch.Claim, Generation: architect.launch.Generation}}
}

func (l *taskCopiesLive) deleteSelectedPlan(id string, count int) {
	l.t.Helper()
	ctx := l.t.Context()
	db, err := pgx.Connect(ctx, l.fixture.board.database)
	if err != nil {
		l.t.Fatal(err)
	}
	defer db.Close(ctx)
	tx, err := db.Begin(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if deleted, err := tx.Exec(ctx, `delete from workflow_task_slots where issue_key = $1 and task_id <> '@plan'`, l.key); err != nil || deleted.RowsAffected() != int64(count) {
		l.t.Fatalf("delete the fixture's %d selected task slots: %v (%v)", count, deleted, err)
	}
	if deleted, err := tx.Exec(ctx, `delete from workflow_tuples where (from_kind = 'plan' and from_id = $1) or (to_kind = 'plan' and to_id = $1)`, id); err != nil || deleted.RowsAffected() == 0 {
		l.t.Fatalf("delete the fixture's selected plan facts: %v (%v)", deleted, err)
	}
	if deleted, err := tx.Exec(ctx, `delete from workflow_nodes where kind = 'plan' and id = $1`, id); err != nil || deleted.RowsAffected() != 1 {
		l.t.Fatalf("delete the fixture's selected plan record: %v (%v)", deleted, err)
	}
	if err := tx.Commit(ctx); err != nil {
		l.t.Fatal(err)
	}
}

func (l *taskCopiesLive) workflow(label string) composedOutsideWorkflow {
	l.t.Helper()
	return l.fixture.workflow(l.key+"-"+label, l.key)
}

func (l *taskCopiesLive) held(stage string, tasks ...string) {
	l.t.Helper()
	view := l.workflow(stage)
	for _, task := range tasks {
		slot := view.slot(l.t, task)
		if slot.Ready || slot.Attempt != "" {
			l.t.Fatalf("%s: %s started or became ready without its required results: %+v", stage, task, slot)
		}
		for _, launch := range l.processes.launchesFor(l.key) {
			if launch.task == slot.Key {
				l.t.Fatalf("%s: the daemon launched held task %s: %+v", stage, task, launch.locator)
			}
		}
	}
}

func (l *taskCopiesLive) start(id string, role claim.Role, needs ...string) composedWorker {
	l.t.Helper()
	slot := l.workflow("before-connect-" + id).slot(l.t, id)
	w := l.fixture.workerFor(l.fixture.home, l.key, role, slot.Key)
	view := l.workflow("start-" + id)
	l.fixture.assertStart(w, l.key, view.slot(l.t, id))
	l.inTurn(w)
	keys := map[string]string{}
	for _, need := range needs {
		receipt := l.receipts[need]
		if receipt.ID == "" || receipt.Commit == "" {
			l.t.Fatalf("%s started before %s reported its exact commit", id, need)
		}
		keys[view.slot(l.t, need).Key] = receipt.Commit
	}
	var attempt dispatch.WorkflowAttempt
	for _, raw := range view.Attempts {
		if err := json.Unmarshal(raw, &attempt); err != nil {
			l.t.Fatal(err)
		}
		if attempt.ID == w.start.Attempt {
			break
		}
		attempt = dispatch.WorkflowAttempt{}
	}
	wantWorkspace := "issue"
	wantPlace := l.key
	if role == claim.RoleImplementer && id != "a" {
		wantWorkspace, wantPlace = "worktree", l.key+"/"+view.slot(l.t, id).Key
	}
	placeOK := false
	for _, launch := range attempt.Launches {
		if p := launch.Placement; launch.Number == w.start.Launch && p != nil && launch.Session == w.start.Session &&
			p.Workspace == wantWorkspace && p.PlaceKey == wantPlace && p.Repository == composedSourceRepo {
			placeOK = true
		}
	}
	if attempt.ID == "" || !placeOK {
		l.t.Fatalf("task %s has no matching Dispatch %s placement for %s: %+v", id, wantWorkspace, wantPlace, attempt.Launches)
	}
	got := map[string]string{}
	for _, match := range taskCopiesInputLine.FindAllStringSubmatch(w.brief, -1) {
		if _, repeated := got[match[1]]; repeated {
			l.t.Fatalf("task %s names input %s twice", id, match[1])
		}
		got[match[1]] = match[2]
	}
	if !maps.Equal(got, keys) {
		l.t.Fatalf("task %s received input revisions %v, want %v", id, got, keys)
	}
	for _, need := range needs {
		receipt := l.receipts[need]
		var observed bool
		for _, input := range attempt.Inputs {
			observed = observed || input.Attempt == receipt.Run
		}
		if !observed {
			l.t.Fatalf("task %s has no recorded input attempt %s for %s", id, receipt.Run, need)
		}
		l.fixture.assertStandingVerdict(l.key+"-input-"+id+"-"+need, l.key, receipt)
	}
	if len(attempt.Inputs) != len(needs) {
		l.t.Fatalf("task %s recorded %d inputs for %v, want %d", id, len(attempt.Inputs), needs, len(needs))
	}
	l.participants[l.key] = append(l.participants[l.key], w.start)
	return w
}

func (l *taskCopiesLive) inTurn(w composedWorker) {
	l.t.Helper()
	testwait.WithinPolling(l.t, 10*time.Second, testwait.Poll, "the worker's open turn", func() bool {
		c := l.fixture.home.d.claim(w.start.Claim)
		return c.Generation == w.start.Generation && c.Session == w.start.Session && claimHeldIn(c, supervise.StateWorking, nil) && c.InTurn
	})
}

func (l *taskCopiesLive) twoTasksTwoCopies() {
	l.t.Helper()
	a, b := l.start("a", claim.RoleImplementer), l.start("b", claim.RoleImplementer)
	l.inTurn(a)
	l.inTurn(b)
	if a.start.Claim == b.start.Claim || a.start.PID == b.start.PID {
		l.t.Fatalf("A and B did not overlap as distinct workers: %+v, %+v", a.start, b.start)
	}
	if l.conflicting || l.control != "no-needs" {
		l.held("before-b-report", "c", "d", "e")
	}
	left, right := l.prepare("a", a, ""), l.prepare("b", b, "")
	if left.dir == right.dir || l.inPod(left.dir, "rev-parse", "--absolute-git-dir") == l.inPod(right.dir, "rev-parse", "--absolute-git-dir") ||
		l.inPod(left.dir, "rev-parse", "--path-format=absolute", "--git-common-dir") != l.inPod(right.dir, "rev-parse", "--path-format=absolute", "--git-common-dir") {
		l.t.Fatalf("A and B used %+v and %+v, want distinct worktrees of the same issue clone", left, right)
	}
	l.note("%s: A and B held simultaneous turns on %s and %s", l.key, left.dir, right.dir)
	l.a = a
	l.commitAndPush("a", left)
	l.commitAndReport("b", b, right)
	if l.conflicting || l.control != "no-needs" {
		l.held("before-b-review", "c")
	}
	l.review("b")
}

func (l *taskCopiesLive) prepare(id string, worker composedWorker, baseID string, mergeIDs ...string) taskStep {
	l.t.Helper()
	branch, from, offered := workingCopyStart(worker.brief)
	wantBranch := l.branch(id)
	if !offered || branch != wantBranch || (baseID != "" && from != "<revision>") {
		l.t.Fatalf("task %s was not sent a working-copy command for %s: %q", id, wantBranch, worker.brief)
	}
	observed := map[string]string{}
	for _, match := range taskCopiesInputLine.FindAllStringSubmatch(worker.brief, -1) {
		observed[match[1]] = match[2]
	}
	view := l.workflow("checkout-" + id)
	base := l.main
	if baseID != "" {
		base = observed[view.slot(l.t, baseID).Key]
		if base == "" {
			l.nothingRead("task %s was told no revision to start from for %s", id, baseID)
		}
	}
	issueDir, err := sandbox.WorkspaceDir(ghrepo.MustParse(composedSourceRepo), l.key)
	if err != nil {
		l.t.Fatal(err)
	}
	dir, err := workspace.TaskDir(issueDir, branch)
	if err != nil {
		l.t.Fatal(err)
	}
	if branch != claim.IssueBranch(l.key) {
		if _, err := os.Stat(l.local(l.key, dir)); !os.IsNotExist(err) {
			l.t.Fatalf("task %s's copy already exists or could not be checked before the agent opened it: %v", id, err)
		}
		if id == "e" && l.deliverE {
			if remote := l.repo.Head(l.t, branch); remote != "" {
				l.t.Fatalf("E's branch %s already exists on origin at %s before the producer published it", branch, remote)
			}
			if err := l.pod.runWorkingCopyAt(worker.start.Claim, branch, base); err != nil {
				l.t.Fatal(err)
			}
		} else {
			l.git.Run(l.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, base)
			if err := l.pod.runWorkingCopy(worker.start.Claim, branch, false); err != nil {
				l.t.Fatal(err)
			}
		}
		if made, ok := l.copyOf(branch); !ok || made.dir != dir || made.start != base || made.dir == issueDir {
			l.t.Fatalf("task %s's working-copy command made %+v, want %s at %s in its own directory", id, made, dir, base)
		}
	}
	if got := l.inPod(dir, "rev-parse", "--abbrev-ref", "HEAD"); got != branch {
		l.t.Fatalf("task %s checked out %s in %s, want %s", id, got, dir, branch)
	}
	if got := l.inPod(dir, "rev-parse", "HEAD"); got != base {
		l.t.Fatalf("task %s started at %s, want %s", id, got, base)
	}
	step := taskStep{task: id, branch: branch, dir: dir}
	for _, input := range mergeIDs {
		head := observed[view.slot(l.t, input).Key]
		if head == "" {
			l.nothingRead("task %s was told no revision to merge for %s", id, input)
		}
		step.text += fmt.Sprintf(" %s at `%s`.", input, head)
	}
	if step.text != "" {
		step.text = " Input revisions:" + step.text
	}
	if id == "d" && (l.conflicting && l.control == "no-repair" || !l.conflicting && l.control == "d-omits-c") {
		step.text = ""
	}
	l.inPod(dir, "fetch", "--quiet", "origin")
	l.mergeTaskInputs(step)
	l.preparedHeads[id] = l.inPod(dir, "rev-parse", "HEAD")
	l.steps[id] = step
	return step
}

func (l *taskCopiesLive) commitAndReport(id string, worker composedWorker, step taskStep) {
	l.t.Helper()
	l.reportImplementation(id, worker, l.commitAndPush(id, step))
}

func (l *taskCopiesLive) reportImplementation(id string, worker composedWorker, last string) {
	l.t.Helper()
	l.receipts[id] = l.fixture.report(worker, report.Facts{Summary: "Implemented task " + id, Commit: last, Body: "{}"})
	l.fixture.completed(l.key+"-reported-"+id, l.key, worker, l.receipts[id])
}

func (l *taskCopiesLive) commitAndPush(id string, step taskStep) string {
	l.t.Helper()
	if id != "e" {
		for path, contents := range l.workOf(id) {
			if err := os.WriteFile(filepath.Join(l.local(l.key, step.dir), path), []byte(contents), 0o644); err != nil {
				l.t.Fatal(err)
			}
		}
		l.inPod(step.dir, "add", "--all")
		l.inPod(step.dir, "commit", "--quiet", "-m", l.key+": the work of task "+id)
	}
	l.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	last := l.inPod(step.dir, "rev-parse", "HEAD")
	if remote := l.repo.Head(l.t, step.branch); remote != last {
		l.t.Fatalf("task %s pushed %s from %s, origin holds %s", id, last, step.dir, remote)
	}
	l.lasts[id] = last
	return last
}

func (l *taskCopiesLive) review(id string) {
	l.t.Helper()
	name := "review-" + id
	w := l.start(name, claim.RoleReviewer, id)
	head := l.inPod(l.steps[id].dir, "rev-parse", "HEAD")
	if head != l.lasts[id] {
		l.t.Fatalf("review of %s read %s, want %s", id, head, l.lasts[id])
	}
	l.receipts[name] = l.fixture.report(w, report.Facts{Summary: "Reviewed task " + id, Verdict: "pass", Commit: head, Body: "{}"})
	l.fixture.completed(l.key+"-reported-"+name, l.key, w, l.receipts[name])
}

func (l *taskCopiesLive) walkToD() composedWorker {
	l.t.Helper()
	var c composedWorker
	var step taskStep
	if !l.conflicting && l.control == "no-needs" {
		c = l.start("c", claim.RoleImplementer)
		step = l.prepare("c", c, "")
	} else {
		c = l.start("c", claim.RoleImplementer, "b", "review-b")
		step = l.prepare("c", c, "b")
	}
	l.held("before-c-report", "d", "e")
	l.commitAndReport("c", c, step)
	l.held("before-c-review", "d", "e")
	l.review("c")
	l.fixture.assertStandingVerdict(l.key+"-c-before-a-report", l.key, l.receipts["c"])
	l.fixture.assertStandingVerdict(l.key+"-c-review-before-a-report", l.key, l.receipts["review-c"])
	l.held("after-c-review-before-a-report", "d")
	l.reportImplementation("a", l.a, l.lasts["a"])
	l.fixture.assertStandingVerdict(l.key+"-a-before-its-review", l.key, l.receipts["a"])
	l.held("after-a-report-before-a-review", "d")
	l.review("a")
	d := l.start("d", claim.RoleImplementer, "a", "review-a", "c", "review-c")
	l.held("before-d-report", "e")
	return d
}

func (l *taskCopiesLive) dStartsFromTheJoin(listener *statesListener) func() {
	l.t.Helper()
	d := l.walkToD()
	l.commitAndReport("d", d, l.prepare("d", d, "a", "c"))
	l.held("before-d-review", "e")
	l.review("d")
	needs := []string{"d", "review-d"}
	if l.control == "no-needs" {
		needs = append(needs, "b")
	}
	e := l.start("e", claim.RoleImplementer, needs...)
	stepE := l.prepare("e", e, "d")
	starts := maps.Clone(l.preparedHeads)
	if l.control == "starts-unrecorded" {
		delete(starts, "d")
	}
	for _, from := range []struct {
		task  string
		holds []string
	}{{"d", []string{"a", "c", "b"}}, {"e", []string{"a", "b", "c", "d"}}} {
		start := starts[from.task]
		for _, need := range from.holds {
			last := l.lasts[need]
			if start == "" || last == "" {
				l.nothingRead("task %s's start head is %q and task %s's last commit is %q", from.task, start, need, last)
			}
			if !l.ancestor(last, start) {
				l.t.Fatalf("task %s began work at %s, which does not hold %s's last commit %s", from.task, start, need, last)
			}
		}
		l.note("%s: %s began at %s with the commits of %v", l.key, from.task, start, from.holds)
	}
	issue, receipts := l.key, l.receipts
	return func() {
		l.key, l.receipts = issue, receipts
		l.publishAndTestE(listener, e, stepE)
	}
}

func (l *taskCopiesLive) publishAndTestE(listener *statesListener, e composedWorker, step taskStep) {
	l.t.Helper()
	head := l.receipts["d"].Commit
	if remote := l.repo.Head(l.t, step.branch); remote != "" {
		l.t.Fatalf("E's origin branch %s was already published at %s", step.branch, remote)
	}
	l.inTurn(e)
	l.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	if remote := l.repo.Head(l.t, step.branch); head == "" || remote != head {
		l.t.Fatalf("E published %s at %s, want D's unchanged accepted head %s", step.branch, remote, head)
	}
	credential, err := l.pod.producerCredential(e.start.Claim, e.start.Generation)
	if err != nil {
		l.t.Fatal(err)
	}
	token := credential
	if l.control == "e-wrong-opener" {
		token = "fixture-review-credential"
	}
	status, body := dispatchAnswerWith(l.t, l.fixture.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/pulls", map[string]string{
		"head": step.branch, "base": "main", "title": l.key + " joined work", "body": l.key,
	}, func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+token) })
	var object map[string]any
	if status != http.StatusCreated || json.Unmarshal(body, &object) != nil {
		l.t.Fatalf("E's producer could not open the pull request: HTTP %d %s", status, body)
	}
	number, _ := object["number"].(float64)
	matching := 0
	for _, pull := range l.repo.PullRequests() {
		if pull.Head != step.branch {
			continue
		}
		matching++
		if pull.OpenedWith != credential || pull.Base != "main" || pull.Number != int(number) || pull.State != "open" {
			l.t.Fatalf("E's pull request #%d did not record the producer credential and %s into main", pull.Number, step.branch)
		}
	}
	if matching != 1 || number < 1 {
		l.t.Fatalf("E opened %d pull requests from %s, want exactly one numbered pull", matching, step.branch)
	}
	pull := composedPull{issue: l.key, branch: step.branch, base: "main", head: head, number: int(number), object: object}
	object["user"] = map[string]any{"login": "composed-worker", "type": "User"}
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	l.fixture.deliveryObservation(listener, "opened", pull, object)
	l.held("e-pull-open-before-producer-report", "test-e")
	l.receipts["e"] = l.fixture.report(e, report.Facts{Summary: "Published the unchanged joined head", Commit: head, Body: "{}", PullRequest: pull.result()})
	l.fixture.completed(l.key+"-reported-e", l.key, e, l.receipts["e"])
	testwait.WithinPolling(l.t, 30*time.Second, testwait.Poll, "Dispatch to observe E's opened pull at the published head", func() bool {
		return slices.ContainsFunc(l.workflow("e-open-pull").PullRequests, func(got composedOutsidePull) bool {
			return got.Repository == composedSourceRepo && got.Number == pull.number && got.Head == pull.head
		})
	})

	tester := l.start("test-e", claim.RoleTester, "e")
	if tester.start.Claim == e.start.Claim || tester.start.Session == e.start.Session {
		l.t.Fatal("E's tester and producer share a claim or session")
	}
	l.inPod(step.dir, "fetch", "--quiet", "origin")
	revision := "origin/" + step.branch
	if l.control == "e-tester-main" {
		revision = "origin/main"
	}
	dir := step.dir + "-tester"
	l.inPod(step.dir, "worktree", "add", "--quiet", "--detach", l.local(l.key, dir), revision)
	if tested := l.inPod(dir, "rev-parse", "HEAD"); tested != head || tested != l.repo.Head(l.t, step.branch) {
		l.t.Fatalf("E's tester checked out %s at %s, want the published %s at %s", revision, tested, step.branch, head)
	}
	for _, file := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "x.txt"} {
		want := "the work of task " + strings.TrimSuffix(file, ".txt") + "\n"
		if file == "x.txt" {
			want = tasksMainLine
		}
		got, err := os.ReadFile(filepath.Join(l.local(l.key, dir), file))
		if err != nil || string(got) != want {
			l.t.Fatalf("E's tester read %s as %q at %s, want %q (%v)", file, got, head, want, err)
		}
	}
	l.receipts["test-e"] = l.fixture.report(tester, report.Facts{Summary: "Tested E's published joined tree", Verdict: "pass", Commit: head, Body: "{}"})
	l.waitForEReport("e-independent-test", l.receipts["test-e"], func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.PassStands && slices.Contains(attempt.Independent, e.start.Task)
	})
	l.deliverTestedE(listener, pull)
}

func (l *taskCopiesLive) assertEReviewBases() {
	l.t.Helper()
	ctx := l.t.Context()
	db, err := pgx.Connect(ctx, l.fixture.board.database)
	if err != nil {
		l.t.Fatal(err)
	}
	defer db.Close(ctx)
	for _, id := range []string{"a", "b", "c", "d", "review-a", "review-b", "review-c", "review-d"} {
		receipt := l.receipts[id]
		var base string
		err := db.QueryRow(ctx, `select coalesce(review_base, '') from workflow_run_launches
			where issue_key = $1 and run_id = $2::uuid and launch = $3 and session = $4
			and placement->>'repository' = $5`, l.key, receipt.Run, int64(receipt.Launch), receipt.Session, composedSourceRepo).Scan(&base)
		if err != nil || base != l.main {
			l.t.Fatalf("E's joined input %s, receipt %s, launch %d froze review base %q, want %s (%v)",
				id, receipt.ID, receipt.Launch, base, l.main, err)
		}
	}
}

func (l *taskCopiesLive) deliverTestedE(listener *statesListener, pull composedPull) {
	l.t.Helper()
	l.assertEReviewBases()
	if close := l.fixture.readClose("before-e-protected-merge", l.key); close.State != "open" || l.repo.Head(l.t, "main") != l.main {
		l.t.Fatalf("E was delivered before its tested pull request merged: %+v", close)
	}
	e := l.workflow("tested-e").slot(l.t, "e").Key
	need := []string{"e", "review-a", "review-b", "review-c", "review-d", "test-e"}
	mergerID, retroID := "generated/merger/1/"+e, "generated/retro/1/"+e
	var mergerSlot, retroSlot composedOutsideSlot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		view := l.workflow("e-ready-to-merge")
		mergerSlot, retroSlot = composedOutsideSlot{}, composedOutsideSlot{}
		for _, task := range view.Tasks {
			switch task.ID {
			case mergerID:
				mergerSlot = task
			case retroID:
				retroSlot = task
			}
		}
		return (mergerSlot.Ready || mergerSlot.Attempt != "") && (retroSlot.Ready || retroSlot.Attempt != "")
	}) {
		l.t.Fatalf("E's tested pull #%d at %s did not release both generated roles: %s %+v, %s %+v",
			pull.number, pull.head, mergerID, mergerSlot, retroID, retroSlot)
	}
	merger := l.start(mergerID, claim.RoleMerger, need...)
	retro := l.start(retroID, claim.RoleRetro, need...)
	l.fixture.report(retro, report.Facts{Summary: "Recorded the walk through E's independent test"})
	landed := l.fixture.landDeliveryPull(listener, "e-protected-merge", pull, true)
	l.waitForEReport("e-delivered", l.receipts["e"], func(attempt dispatch.WorkflowAttempt) bool { return attempt.Delivered })
	target := pull.result()
	target.MergeCommit = landed.Merge
	receipt := l.fixture.report(merger, report.Facts{Summary: "Delivered the tested joined tree", Commit: pull.head, PullRequest: target})
	l.fixture.completed(l.key+"-reported-e-merge", l.key, merger, receipt)
	l.fixture.verifyClose(composedTeam{rig: l.fixture.home, issue: l.key})
	l.note("%s: E published %s on %s, its separate tester passed the exact head, and protected merge %s verified delivery",
		l.key, pull.head, pull.branch, landed.Merge)
}

func (l *taskCopiesLive) waitForEReport(label string, receipt report.Receipt, ready func(dispatch.WorkflowAttempt) bool) {
	l.t.Helper()
	testwait.WithinPolling(l.t, 30*time.Second, testwait.Poll, label, func() bool {
		for _, raw := range l.workflow(label).Attempts {
			var attempt dispatch.WorkflowAttempt
			if err := json.Unmarshal(raw, &attempt); err != nil {
				l.t.Fatal(err)
			}
			if attempt.ID == receipt.Run && attempt.Report != nil && attempt.Report.ID == receipt.ID && ready(attempt) {
				return true
			}
		}
		return false
	})
}

func (l *taskCopiesLive) joinConflictRepaired() {
	l.t.Helper()
	d := l.walkToD()
	var recovered *taskCopiesRecovery
	if l.control == "implementer-gone" {
		recovered = l.implementerGone(d)
		d = recovered.worker
	}
	step := l.prepare("d", d, "a", "c")
	if l.conflictedInput != "c" {
		l.t.Fatalf("d's agent hit a conflict merging %q, want c at %s", l.conflictedInput, l.lasts["c"])
	}
	if recovered == nil {
		l.commitAndReport("d", d, step)
	} else {
		last := l.commitAndPush("d", step)
		l.reportRecoveredD(recovered, last)
	}
	lasts := maps.Clone(l.lasts)
	if l.control == "lasts-unrecorded" {
		delete(lasts, "a")
		delete(lasts, "c")
	}
	joined := l.joinRepaired
	if joined == "" {
		l.t.Fatalf("d's agent recorded no repaired merge on %s", step.branch)
	}
	for _, need := range []string{"a", "b", "c"} {
		last := lasts[need]
		if last == "" {
			l.nothingRead("the walk recorded no last commit of %s's task %s", l.key, need)
		}
		if !l.ancestor(last, joined) {
			l.t.Fatalf("the repair on %s at %s lacks task %s's last commit %s", step.branch, joined, need, last)
		}
	}
	if got, want := l.inPod(step.dir, "show", "-s", "--format=%P", joined), lasts["a"]+" "+lasts["c"]; got != want {
		l.t.Fatalf("repaired merge parents = %s, want A and C exactly at %s", got, want)
	}
	x := l.fileAt(joined, "x.txt")
	for _, line := range []string{"the line task a wrote\n", "the line task c wrote\n"} {
		if !strings.Contains(x, line) {
			l.t.Fatalf("x.txt in the repair on %s at %s holds %q, want the lines of a and c", step.branch, joined, x)
		}
	}
	for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
		if strings.Contains(x, marker) {
			l.t.Fatalf("x.txt in the repair on %s at %s holds conflict marker %q", step.branch, joined, marker)
		}
	}
	if !l.ancestor(joined, lasts["d"]) || l.inPod(step.dir, "rev-parse", lasts["d"]+"^") != joined {
		l.t.Fatalf("d's own work %s does not start from its repaired join %s", lasts["d"], joined)
	}
	l.note("%s: repair %s contains both lines and D committed %s from it", l.key, joined, lasts["d"])
}

type taskCopiesRecovery struct {
	worker          composedWorker
	stream          *shim
	previousBinding string
}

func (l *taskCopiesLive) implementerGone(w composedWorker) *taskCopiesRecovery {
	l.t.Helper()
	l.inTurn(w)
	var original runtime.Locator
	for _, launch := range l.processes.launchesFor(l.key) {
		if launch.spec.Claim == w.start.Claim && launch.spec.Generation == w.start.Generation {
			original = launch.locator
			break
		}
	}
	if original.Incarnation == "" {
		l.t.Fatal("control implementer-gone: D has no exact process to end")
	}
	if err := l.processes.Stop(l.t.Context(), original); err != nil {
		l.t.Fatal(err)
	}
	l.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: original})
	var replacement composedLaunch
	testwait.WithinPolling(l.t, 30*time.Second, testwait.Poll, "D to start a replacement process in its session", func() bool {
		for _, launch := range l.processes.launchesFor(l.key) {
			if launch.spec.Claim == w.start.Claim && launch.spec.Generation > w.start.Generation && launch.locator.Incarnation != "" {
				if launch.attempt != w.start.Attempt || launch.locator.Incarnation == original.Incarnation || launch.spec.ResumeSessionID != w.start.Session {
					l.t.Fatalf("D did not resume its exact session and attempt in a new generation: %s, %s, %+v", launch.attempt, launch.spec.ResumeSessionID, launch.locator)
				}
				replacement = launch
				return true
			}
		}
		return false
	})
	return l.receiveRecovery(w, replacement)
}

func (l *taskCopiesLive) receiveRecovery(previous composedWorker, replacement composedLaunch) *taskCopiesRecovery {
	l.t.Helper()
	r := l.fixture.home
	boot := l.fixture.streams[r]
	boot.mu.Lock()
	address, st := boot.address, boot.store
	boot.mu.Unlock()
	ctx := l.t.Context()
	spec := replacement.spec
	bound, found, err := st.LatestTaskLaunch(ctx, l.key, previous.start.Task, previous.start.Attempt)
	if err != nil || !found || bound.Launch != previous.start.Launch+1 || bound.Claim != spec.Claim ||
		bound.ProcessGeneration != spec.Generation || bound.BindingID == "" || bound.BindingID == previous.start.BindingID {
		l.t.Fatalf("D has no exact binding for the replacement generation: %+v (%v)", bound, err)
	}
	stream := dialShim(l.t, address, spec.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: previous.start.Session, AgentID: previous.start.Session,
		OmpSessionFile: spec.ResumeSessionFile, PluginContract: api.DaemonAPIVersion(),
	}, false)
	var registered claim.RegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil ||
		registered.ClaimToken != spec.Claim || registered.Generation != spec.Generation || registered.Secret == "" {
		l.t.Fatalf("D's replacement registration returned HTTP %d %s", status, body)
	}
	ready := claim.ReadyRequest{
		ClaimToken: spec.Claim, SessionID: previous.start.Session, Secret: registered.Secret, Generation: spec.Generation,
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/ready", ready, false)
	if status != http.StatusNoContent {
		l.t.Fatalf("D's replacement ready returned HTTP %d %s", status, body)
	}
	recovered := false
	for {
		switch frame := stream.next().(type) {
		case shimwire.NegotiateProtocol:
			stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			stream.answerState(frame.ID, false)
		case shimwire.Prompt:
			if recovered {
				if frame.TaskLaunch == nil || *frame.TaskLaunch != bound.TaskLaunch || frame.DeliveryID != bound.BindingID {
					l.t.Fatalf("D's next delivery %s names launch %+v, want %+v", frame.DeliveryID, frame.TaskLaunch, bound.TaskLaunch)
				}
				var authorized api.ClaimTaskResponse
				status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task", claim.TaskDeliveryRequest{
					BootCaller: claim.BootCaller{BootToken: spec.BootToken}, Generation: spec.Generation,
					DeliveryID: frame.DeliveryID, TaskLaunch: *frame.TaskLaunch,
				}, false)
				if status != http.StatusOK || json.Unmarshal(body, &authorized) != nil || authorized.DeliveryID != frame.DeliveryID {
					l.t.Fatalf("D's replacement delivery was not authorized: HTTP %d %s", status, body)
				}
				w := composedWorker{start: previous.start, brief: frame.Message}
				w.start.PID, w.start.StartTicks = 0, 0
				w.start.Launch, w.start.Generation, w.start.Delivery = bound.Launch, spec.Generation, frame.DeliveryID
				binding, err := composedReportBinding(frame.Message, w.start)
				if err != nil || binding != bound.BindingID ||
					!slices.Equal(taskCopiesInputLine.FindAllString(frame.Message, -1), taskCopiesInputLine.FindAllString(previous.brief, -1)) {
					l.t.Fatalf("D's replacement did not receive its current binding and original revisions: binding %q (%v)", binding, err)
				}
				w.start.BindingID = binding
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
				stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
				l.inTurn(w)
				l.participants[l.key] = append(l.participants[l.key], w.start)
				composedCapture(l.t, l.key+"-d-recovered-start.json", w.start)
				return &taskCopiesRecovery{worker: w, stream: stream, previousBinding: previous.start.BindingID}
			}
			held, found, err := st.ReadClaim(ctx, spec.Claim)
			if err != nil || !found || held.Generation != spec.Generation || held.Session != previous.start.Session ||
				held.Pending == nil || held.Pending.TaskLaunch != nil || !held.Pending.Relaunch() ||
				frame.DeliveryID != held.Pending.ID || frame.TaskLaunch != nil || frame.Message == "" {
				l.t.Fatalf("D's replacement prompt does not match its durable recovery notice: delivery %s, generation %d, session %q, pending %+v (%v)",
					frame.DeliveryID, held.Generation, held.Session, held.Pending, err)
			}
			stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
			stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
			testwait.WithinPolling(l.t, 10*time.Second, testwait.Poll, "D's recovery turn in its original session", func() bool {
				c := r.d.claim(spec.Claim)
				return c.Generation == spec.Generation && c.Session == previous.start.Session && c.InTurn
			})
			l.note("D's session %s received its recovery turn in generation %d after generation %d ended", previous.start.Session, spec.Generation, previous.start.Generation)
			stream.send(shimwire.AgentEnd{})
			testwait.WithinPolling(l.t, 10*time.Second, testwait.Poll, "D to finish the standalone recovery notice", func() bool {
				c := r.d.claim(spec.Claim)
				return c.Generation == spec.Generation && c.Session == previous.start.Session && !c.InTurn &&
					(c.Pending == nil || c.Pending.ID != frame.DeliveryID)
			})
			status, body = r.d.request(http.MethodPost, "/legion/v1/claims/ready", ready, false)
			if status != http.StatusNoContent {
				l.t.Fatalf("D's ready after the recovery turn returned HTTP %d %s", status, body)
			}
			testwait.WithinPolling(l.t, 15*time.Second, testwait.Poll, "the daemon to bind D's replacement launch to the recovered session", func() bool {
				current, err := st.ReadTaskLaunch(ctx, bound.TaskLaunch, bound.TeamRun)
				if err != nil {
					l.t.Fatal(err)
				}
				return current.Session == previous.start.Session && current.ProcessGeneration == spec.Generation && current.BindingID == bound.BindingID
			})
			recovered = true
		}
	}
}

func (l *taskCopiesLive) reportRecoveredD(recovery *taskCopiesRecovery, head string) {
	l.t.Helper()
	w := recovery.worker
	role := l.fixture.registerRole(l.fixture.home, w.start.Session, w.start.Generation)
	transport, err := composedRoleTransport(l.fixture.broker.URL, role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject, cipherclient.KeyDirVar: role.keyDir,
	}))
	if err != nil {
		l.t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	path := "/api/v2/issues/" + w.start.Issue + "/runs/" + w.start.Attempt + "/reports"
	facts := report.Facts{Summary: "Implemented task d", Commit: head, Body: "{}"}
	submission := report.Submission{Launch: w.start.Launch, BindingID: recovery.previousBinding, Facts: facts}
	l.fixture.callKeyedWith(client, l.key+"-d-stale-binding", http.MethodPut, path, uuid.NewString(), submission, http.StatusConflict)
	submission.BindingID = w.start.BindingID
	body := l.fixture.callKeyedWith(client, l.key+"-d-recovered-report", http.MethodPut, path, uuid.NewString(), submission, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.ID == "" || receipt.Status != report.Accepted ||
		!receipt.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) || !receipt.Facts.SameAs(facts) {
		l.t.Fatalf("D's repaired head %s did not receive an accepted launch %d receipt: %s (%v)", head, w.start.Launch, body, err)
	}
	recovery.stream.send(shimwire.AgentEnd{})
	l.receipts["d"] = receipt
	l.fixture.completed(l.key+"-reported-d", l.key, w, receipt)
	l.fixture.assertStandingVerdict(l.key+"-recovered-d-stands", l.key, receipt)
	l.note("%s: Dispatch accepted D's repaired head %s in original session %s on launch %d", l.key, head, w.start.Session, w.start.Launch)
}

func (l *taskCopiesLive) onePod(issues ...string) {
	l.t.Helper()
	launches, creates := l.podLaunches()
	calls := l.rt.Calls()
	if l.control == "calls-unread" {
		launches, creates, calls = nil, nil, nil
	}
	if l.control == "one-launch-unread" {
		b := l.fixture.workflow("pod-control-participant", issues[0]).slot(l.t, "b").Key
		for _, expected := range l.participants[issues[0]] {
			if expected.Task == b {
				launches = slices.DeleteFunc(launches, func(launch tasksPodLaunch) bool {
					return launch.claim == expected.Claim && launch.generation == expected.Generation
				})
				break
			}
		}
	}
	for _, issue := range issues {
		var pods []string
		for _, creation := range creates {
			if name, pod, _ := strings.Cut(creation, " "); name == "sandbox-"+strings.ToLower(issue) {
				pods = append(pods, pod)
			}
		}
		byWorker := map[claim.Token]int{}
		byGeneration := map[claim.Token]map[uint64]int{}
		for _, launch := range launches {
			if key, ok := launch.claim.Issue(); ok && key == issue {
				if len(pods) != 1 || launch.pod != pods[0] {
					l.t.Fatalf("%s of %s went to %s, want the issue's one pod: %v", launch.method, launch.claim, launch.pod, pods)
				}
				byWorker[launch.claim]++
				if byGeneration[launch.claim] == nil {
					byGeneration[launch.claim] = map[uint64]int{}
				}
				byGeneration[launch.claim][launch.generation]++
			}
		}
		if len(byWorker) == 0 {
			l.nothingRead("the runtime recorded no launch of %s", issue)
		}
		for _, launch := range l.processes.launchesFor(issue) {
			if launch.task != "" && (launch.locator.Sandbox == nil || launch.locator.Sandbox.PodUID != pods[0]) {
				l.t.Fatalf("native task %s did not start in %s's one pod %s: %+v", launch.task, issue, pods[0], launch.locator)
			}
		}
		expected := l.participants[issue]
		if len(expected) == 0 {
			l.nothingRead("no participating claims were observed for %s", issue)
		}
		for _, worker := range expected {
			if count := byGeneration[worker.Claim][worker.Generation]; count != 1 {
				l.t.Fatalf("%s generation %d has %d launch records in %s's pod %s, want one among %d recorded claims",
					worker.Claim, worker.Generation, count, issue, pods[0], len(byWorker))
			}
		}
		for worker, count := range byWorker {
			if count != 1 {
				l.t.Fatalf("%s was launched %d times in %s's pod %s, want once", worker, count, issue, pods[0])
			}
		}
		l.note("%s: %d workers each launched once in %s", issue, len(byWorker), pods[0])
	}
	for _, call := range calls {
		switch call.Method {
		case "ReplacePod", "ReplaceIssuePod", "ReplaceRoundPodAtLaunch":
			l.t.Fatalf("the daemon asked to replace a pod: %s of %s", call.Method, call.PodUID)
		}
	}
}
