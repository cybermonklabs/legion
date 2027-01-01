//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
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

var taskCopiesInputLine = regexp.MustCompile(`(?m)^Input (\S+) at ([0-9a-f]{40}): `)

type taskCopiesLive struct {
	*liveTasksRun
	fixture   *composedOutside
	processes *composedWorkerRuntime
	main      string
	receipts  map[string]report.Receipt
	steps     map[string]taskStep
}

//nolint:paralleltest // The script supplies one broker and evidence directory.
func TestTaskCopiesLive(t *testing.T) {
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" {
		t.Skip("scripts/e2e/task-copies.sh supplies the real services")
	}
	fixtureRoot := liveCheckout(t)
	t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", filepath.Dir(os.Getenv(liveDaemonLogEnv)))
	f := newComposedOutsideWithServices(t, "task-copies", nil, true, fixtureRoot, nats)
	f.withholdControllerTicks()
	main := f.gitHome.Commit(t, "main", map[string]string{"x.txt": tasksMainLine}, "x.txt holds one line")
	r := &tasksRig{
		ownerStepsRig: &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t}}},
		repo:          f.gitHome, root: t.TempDir(),
	}
	r.git = fixturegit.Isolated(t, filepath.Join(r.root, "home"))
	control := liveControlOf(t, taskCopiesControlEnv, taskCopiesControls)
	processes := f.workerRuntimes[f.home]
	r.rt = processes.Runtime
	r.pod = &tasksPod{Runtime: r.rt, rig: r, pods: map[string]string{}, copies: map[string]podCopy{}, dropsBranch: control == "working-copy-drops-branch"}
	processes.taskCopiesPod = r.pod
	l := &taskCopiesLive{
		liveTasksRun: &liveTasksRun{tasksRig: r, variable: taskCopiesControlEnv, controls: taskCopiesControls, control: control},
		fixture:      f, processes: processes, main: main,
	}
	example := f.issue(f.home, "Independent tasks and their joined inputs", "backlog", "")
	conflict := f.issue(f.home, "Conflicting task inputs", "backlog", "")
	f.home.boot()
	l.announce()
	l.check("two-tasks-two-copies", func() {
		l.selectPlan(example, false)
		l.twoTasksTwoCopies()
	})
	l.check("d-starts-from-the-join", l.dStartsFromTheJoin)
	l.check("join-conflict-repaired", func() {
		l.selectPlan(conflict, true)
		l.twoTasksTwoCopies()
		l.joinConflictRepaired()
	})
	l.check("one-pod", func() { l.onePod(example.Key, conflict.Key) })
}

//nolint:paralleltest // The composed services share the process environment.
func TestRepositoryRoleMergeRequiresIndependentExactHeadPass(t *testing.T) {
	const name = "repository-role-merge"
	const builder = "repo-builder"
	const implementerCheck = "repo-implementation-check"
	const reviewer = "repo-reviewer"
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", t.TempDir())
	}
	files := map[string]string{
		roleProfileRoleFiles + "/" + builder + ".md":          "---\ntype: implementation\n---\nBuild the change.\n",
		roleProfileRoleFiles + "/" + implementerCheck + ".md": "---\ntype: implementation\n---\nCheck the change as an implementer.\n",
		roleProfileRoleFiles + "/" + reviewer + ".md":         "---\ntype: review\n---\nReview the change at its exact head.\n",
	}
	var roles atomic.Pointer[roleProfileRun]
	const paths = "/repos/" + composedSourceRepo + "/contents/" + roleProfileRoleFiles
	const actionsPath = "/repos/" + composedSourceRepo + "/actions/"
	var actions sync.Map
	const checksPath = "/repos/" + composedSourceRepo + "/check-runs"
	checks := &rankWindowGitHub{t: t, repo: composedSourceRepo}
	window := &rankWindow{t: t, server: t.TempDir()}
	remote := filepath.Join(window.server, filepath.FromSlash(composedSourceRepo)+".git")
	if err := os.MkdirAll(filepath.Dir(remote), 0o755); err != nil {
		t.Fatal(err)
	}
	f := newComposedOutsideOn(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		path := req.URL.Path
		if path == checksPath || strings.HasPrefix(path, checksPath+"/") ||
			strings.HasPrefix(path, "/repos/"+composedSourceRepo+"/commits/") && strings.HasSuffix(path, "/check-runs") {
			checks.serve(w, req)
			return true
		}
		if req.Method != http.MethodGet {
			return false
		}
		roleFiles := roles.Load()
		switch {
		case path == actionsPath+"workflows/ci.yaml/runs":
			runs := []any{}
			if run, ok := actions.Load(req.URL.Query().Get("head_sha")); ok {
				runs = append(runs, run)
			}
			writeOutsideTaskTestJSON(t, w, map[string]any{"total_count": len(runs), "workflow_runs": runs})
		case strings.HasPrefix(path, actionsPath+"runs/") && strings.HasSuffix(path, "/attempts/1/jobs"):
			jobs := []any{}
			if job, ok := actions.Load(path); ok {
				jobs = append(jobs, job)
			}
			writeOutsideTaskTestJSON(t, w, map[string]any{"total_count": len(jobs), "jobs": jobs})
		case path == "/app/installations/1" || path == "/repos/"+composedSourceRepo+"/installation":
			writeOutsideTaskTestJSON(t, w, map[string]any{
				"id": 1, "account": map[string]string{"login": "example-org"},
				"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write"},
			})
		case req.URL.Path == "/repos/"+composedSourceRepo+"/rules/branches/main":
			writeOutsideTaskTestJSON(t, w, []any{})
		case req.URL.Path == paths && roleFiles != nil:
			roleFiles.serveRepoRoleDirectory(w, req)
		case strings.HasPrefix(req.URL.Path, paths+"/") && roleFiles != nil:
			roleFiles.serveRepoRole(w, req, strings.TrimPrefix(req.URL.Path, paths+"/"))
		default:
			return false
		}
		return true
	}, true,
		"DISPATCH_APP_ID=1",
		"DISPATCH_MERGE_WINDOW_REPOS="+composedSourceRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL="+window.startWorker(),
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s",
		"DISPATCH_MERGE_BOT_MODES="+composedSourceRepo+"=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES="+composedSourceRepo+"=4",
		"DISPATCH_TEST_MERGE_BOT_FAST=1",
	)
	listener := f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	main := f.gitHome.Commit(t, "main", files, "Define repository roles")
	roles.Store(&roleProfileRun{head: main, copies: map[roleProfileCopy]roleProfileCopyTree{
		roleProfileCopyPlain: {files: files},
	}, serving: roleProfileCopyPlain})
	if err := os.Symlink(f.gitHome.Dir(), remote); err != nil {
		t.Fatal(err)
	}
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.withholdControllerTicks()
	f.home.boot()

	for _, tc := range []struct {
		name, workRole, checkRole, checkType string
	}{
		{name: "unattested", workRole: builder},
		{name: "implementation-check", workRole: "implementer", checkRole: implementerCheck, checkType: "implementation"},
		{name: "review-check", workRole: "implementer", checkRole: reviewer, checkType: "review"},
	} {
		issue := f.issue(f.home, "Repository role merge "+tc.name, "backlog", "")
		f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
		f.admitWithApprovedSpec(f.home, issue)
		branch := claim.IssueBranch(issue.Key)
		head := f.gitHome.Commit(t, branch, map[string]string{branch + ".txt": "work for " + issue.Key + "\n"}, "Produce "+branch)
		pull := f.openDeliveryPullWithBody(listener, issue.Key, branch, "main", head, statesClaim(issue.Key))
		f.waitForPullOfIssue(pull, issue.Key)
		now := time.Now()
		ci := statesRun{id: int64(900 + pull.number), name: "ci", status: "completed", conclusion: "success", startedAt: now, completedAt: now}
		run := statesWorkflowRunObject(pull.head, pull.branch, ci)
		run["created_at"] = now.UTC().Format(time.RFC3339Nano)
		run["repository"], run["head_repository"] = statesRepository(composedSourceRepo), statesRepository(composedSourceRepo)
		run["pull_requests"] = []any{map[string]any{"number": pull.number, "head": map[string]string{"sha": pull.head}, "base": map[string]string{"ref": "main"}}}
		actions.Store(fmt.Sprintf("%sruns/%d/attempts/1/jobs", actionsPath, ci.workflowRunID()), map[string]any{
			"id": ci.id, "name": "ci", "head_sha": pull.head, "run_attempt": 1, "status": "completed", "conclusion": "success",
			"steps": []any{},
		})
		actions.Store(pull.head, run)
		f.reviewPassChecks(listener, pull, []composedReviewCheck{
			{name: "ci", state: "completed", conclusion: "success", id: 900 + pull.number},
		})

		work := composedOutsideTask("work")
		work["role"], work["merges"], work["repository"], work["pull_request"] = tc.workRole, true, composedSourceRepo, pull.number
		tasks := []map[string]any{work}
		ids := []string{"work"}
		if tc.checkRole != "" {
			check := composedTaskAs("check", tc.checkRole)
			check["attests"] = []string{"work"}
			tasks = append(tasks, check)
			ids = append(ids, "check")
		}
		team := f.planTeam(f.home, issue.Key)
		doc := f.publishPlan(tc.name+"-plan", team, issue.Key, composedPlanMarkdown(ids...))
		f.selectAs(tc.name+"-selected", team, issue.Key, uuid.NewString(), composedPlanBody("owner", doc, 1, tasks...), http.StatusOK)

		producer := f.worker(f.home, issue.Key, claim.Role(tc.workRole))
		producerKind := ""
		if tc.workRole == builder {
			producerKind = "implementation"
		}
		workAttempt := f.repositoryMergeLaunch(tc.name+"-work", pull, "work", tc.workRole, producerKind, pull.number, producer)
		after := time.Now()
		facts := report.Facts{Summary: "Work is ready", Commit: pull.head, PullRequest: pull.result()}
		if tc.workRole == "implementer" {
			facts.Body = "{}"
		}
		produced := f.report(producer, facts)
		f.assertStandingVerdict(tc.name+"-work-reported", issue.Key, produced)
		approval := composedPersonReview(pull.head, "approved", 810+int64(pull.number))

		if tc.checkType == "review" {
			f.reviewPassGitHubReview(listener, pull, "submitted", approval)
			f.repositoryMergeDecision(tc.name+"-before-report", pull, after, false)
		}
		if tc.checkRole != "" {
			checker := f.worker(f.home, issue.Key, claim.Role(tc.checkRole))
			checkAttempt := f.repositoryMergeLaunch(tc.name+"-check", pull, "check", tc.checkRole, tc.checkType, 0, checker)
			if !slices.ContainsFunc(checkAttempt.Inputs, func(input dispatch.WorkflowInput) bool {
				return input.Attests && input.Attempt == workAttempt.ID
			}) {
				t.Fatalf("%s did not attest the work attempt %s: %+v", tc.name, workAttempt.ID, checkAttempt.Inputs)
			}
			checked := f.report(checker, report.Facts{Summary: "Checked work at head", Verdict: "pass", Commit: pull.head})
			f.completed(tc.name+"-check-reported", issue.Key, checker, checked)
		}
		if tc.checkType != "review" {
			f.reviewPassGitHubReview(listener, pull, "submitted", approval)
		}
		f.repositoryMergeDecision(tc.name, pull, after, tc.checkType == "review")
	}
}

func (f *composedOutside) repositoryMergeLaunch(label string, pull composedPull, task, role, kind string, assignedPull int, worker composedWorker) dispatch.WorkflowAttempt {
	t := f.t
	t.Helper()
	view := f.workflow(label+"-launched", pull.issue)
	f.assertStart(worker, pull.issue, view.slot(t, task))
	for _, raw := range view.Attempts {
		var attempt dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID != worker.start.Attempt {
			continue
		}
		if attempt.Definition.Role != role || attempt.Definition.Type != "" || attempt.RoleType != kind {
			t.Fatalf("%s authored role %s has no type and should launch as %q: definition=%+v, launch type=%q",
				label, role, kind, attempt.Definition, attempt.RoleType)
		}
		for _, launch := range attempt.Launches {
			if launch.Number == worker.start.Launch && launch.Session == worker.start.Session &&
				launch.RoleType == kind && launch.Placement != nil &&
				launch.Placement.Repository == composedSourceRepo && launch.Placement.PullRequest == assignedPull &&
				launch.Placement.Revision == pull.head {
				return attempt
			}
		}
		t.Fatalf("%s has no confirmed %q launch in %s at %s with assigned pull %d: %+v", label, kind, composedSourceRepo, pull.head, assignedPull, attempt.Launches)
	}
	t.Fatalf("%s did not enumerate launch attempt %s", label, worker.start.Attempt)
	return dispatch.WorkflowAttempt{}
}

func (f *composedOutside) repositoryMergeDecision(label string, pull composedPull, after time.Time, wantReady bool) {
	t := f.t
	t.Helper()
	var observed string
	found := testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		query := url.Values{"repo": {composedSourceRepo}, "day": {time.Now().UTC().Format(time.DateOnly)}}
		status, body := dispatchAnswerAs(t, f.board.base, http.MethodGet, "/api/v2/merge-bot/groups?"+query.Encode(), nil, asPerson)
		var answer struct {
			Groups []statesAppGroup `json:"groups"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Groups == nil {
			t.Fatalf("read Dispatch merge bot groups: HTTP %d %s", status, body)
		}
		for i := len(answer.Groups) - 1; i >= 0; i-- {
			group := answer.Groups[i]
			if group.Mode != "print" || group.PassAt.Before(after) {
				continue
			}
			for _, member := range group.Members {
				if member.Number == pull.number && member.Head == pull.head {
					if member.Rank.IssueKey != pull.issue {
						observed = fmt.Sprintf("included under issue %q", member.Rank.IssueKey)
						continue
					}
					observed = "included"
					composedCapture(t, f.name+"-"+label+"-decision.json", group)
					return true
				}
			}
			for _, left := range group.LeftOut {
				if left.Number == pull.number && left.Head == pull.head {
					observed = left.Reason
					if left.Fact != "" {
						observed += " (" + left.Fact + ")"
					}
					if left.Rank.IssueKey != pull.issue {
						observed = fmt.Sprintf("%s under issue %q", observed, left.Rank.IssueKey)
						continue
					}
					if !wantReady && observed == "issue_results_not_passed" {
						composedCapture(t, f.name+"-"+label+"-decision.json", group)
						return true
					}
				}
			}
		}
		return false
	})
	if !found {
		t.Fatalf("%s: no matching Dispatch merge decision for %s#%d at %s after %s (last reason %q)",
			label, composedSourceRepo, pull.number, pull.head, after, observed)
	}
	t.Logf("%s: Dispatch judged %s#%d at %s as %s", label, composedSourceRepo, pull.number, pull.head, observed)
	if ready := observed == "included"; ready != wantReady {
		t.Errorf("%s: Dispatch included %s#%d at %s without an independent pass for task work at that head",
			label, composedSourceRepo, pull.number, pull.head)
	}
}

func (l *taskCopiesLive) branch(id string) string {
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
	var plan []map[string]any
	var markdown strings.Builder
	for _, id := range examplePlan.order {
		text := fmt.Sprintf("Write %s.txt, the work of task %s.", id, id)
		if id == "e" {
			text = "Prepare the branch from its inputs without changing the tree."
		}
		from := ""
		if id != "a" && id != "b" && (id != "c" || len(needs["c"]) != 0) {
			from = " --from <revision>"
		}
		placement, command := "", ""
		if id != "a" {
			placement = ` workspace="worktree"`
			command = fmt.Sprintf("`\"$(which legion)\" working-copy --branch %s%s`\n\n", l.branch(id), from)
		}
		fmt.Fprintf(&markdown, ":::plan_task{#%s%s}\n%s%s\n:::\n\n", id, placement, command, text)
		task := composedOutsideTask(id, needs[id]...)
		task["agent"] = id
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
	doc := l.fixture.home.uploadDocument(l.key, "plan.md", markdown.String())
	selected := l.fixture.ownerPlan("select-"+l.key, l.key, doc, 1, plan...)
	if before := l.workflow("selected"); before.Plan == nil || before.Plan.ID != selected || len(before.Tasks) != len(plan) {
		l.t.Fatalf("Dispatch did not enumerate the selected plan %s and its %d tasks: %+v", selected, len(plan), before)
	}
	if !conflicting && l.control == "rows-deleted" {
		l.deleteSelectedPlan(selected, len(plan))
	}
	if after := l.workflow("before-admit"); after.Plan == nil || len(after.Tasks) == 0 {
		l.nothingRead("Dispatch enumerated no selected tasks for %s", l.key)
	} else if after.Plan.ID != selected || len(after.Tasks) != len(plan) {
		l.t.Fatalf("Dispatch enumerated plan %s with %d tasks, want %s with %d", after.Plan.ID, len(after.Tasks), selected, len(plan))
	}
	l.fixture.admitWithApprovedSpec(l.fixture.home, issue)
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
	slot := l.workflow("before-connect-"+id).slot(l.t, id)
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
	return w
}

func (l *taskCopiesLive) inTurn(w composedWorker) {
	l.t.Helper()
	testwait.WithinPolling(l.t, 10*time.Second, testwait.Poll, "the worker's open turn", func() bool {
		c := l.fixture.home.d.claim(w.start.Claim)
		return c.Session == w.start.Session && claimHeldIn(c, supervise.StateWorking, nil) && c.InTurn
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
	l.commitAndReport("a", a, left)
	l.commitAndReport("b", b, right)
	if l.conflicting || l.control != "no-needs" {
		l.held("before-b-review", "c")
	}
	l.review("a")
	l.review("b")
}

func (l *taskCopiesLive) prepare(id string, worker composedWorker, baseID string, mergeIDs ...string) taskStep {
	l.t.Helper()
	branch, from, offered := workingCopyStart(worker.brief)
	wantBranch := l.branch(id)
	if !offered || branch != wantBranch || (baseID != "" && from != "<revision>") {
		l.t.Fatalf("task %s was not sent a working-copy command for %s: %q", id, wantBranch, worker.brief)
	}
	if named := "Your task's branch is `" + wantBranch + "`."; !strings.Contains(worker.brief, named) {
		l.t.Fatalf("the daemon's brief of task %s does not name its branch with %q: %q", id, named, worker.brief)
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
	issueDir, err := rolestart.WorkspaceDir(ghrepo.MustParse(composedSourceRepo), l.key)
	if err != nil {
		l.t.Fatal(err)
	}
	dir, err := workspace.TaskDir(issueDir, branch)
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := os.Stat(l.local(l.key, dir)); !os.IsNotExist(err) {
		l.t.Fatalf("task %s's copy already exists or could not be checked before the agent opened it: %v", id, err)
	}
	l.git.Run(l.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, base)
	if err := l.pod.runWorkingCopy(worker.start.Claim, branch, false); err != nil {
		l.t.Fatal(err)
	}
	if made, ok := l.copyOf(branch); !ok || made.dir != dir || made.start != base || made.dir == issueDir {
		l.t.Fatalf("task %s's working-copy command made %+v, want %s at %s in its own directory", id, made, dir, base)
	}
	if got := l.inPod(dir, "rev-parse", "--abbrev-ref", "HEAD"); got != branch {
		l.t.Fatalf("task %s checked out %s in %s, want %s", id, got, dir, branch)
	}
	if got := l.inPod(dir, "rev-parse", "HEAD"); got != base {
		l.t.Fatalf("task %s started at %s, want %s", id, got, base)
	}
	step := taskStep{task: id, branch: branch, dir: dir}
	var inputs []taskInput
	for _, input := range mergeIDs {
		head := observed[view.slot(l.t, input).Key]
		if head == "" {
			l.nothingRead("task %s was told no revision to merge for %s", id, input)
		}
		inputs = append(inputs, taskInput{id: input, head: head})
	}
	if l.conflicting && l.control == "no-repair" && id == "d" {
		inputs = nil
	}
	l.inPod(dir, "fetch", "--quiet", "origin")
	l.mergeInputs(step, inputs)
	l.preparedHeads[id] = l.inPod(dir, "rev-parse", "HEAD")
	l.steps[id] = step
	return step
}

func (l *taskCopiesLive) commitAndReport(id string, worker composedWorker, step taskStep) {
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
	if l.conflicting && id == "d" && l.control == "implementer-gone" {
		return
	}
	l.receipts[id] = l.fixture.report(worker, report.Facts{Summary: "Implemented task " + id, Commit: last, Body: "{}"})
	l.fixture.completed(l.key+"-reported-"+id, l.key, worker, l.receipts[id])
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
	d := l.start("d", claim.RoleImplementer, "a", "review-a", "c", "review-c")
	l.held("before-d-report", "e")
	return d
}

func (l *taskCopiesLive) dStartsFromTheJoin() {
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
	l.prepare("e", e, "d")
	starts := maps.Clone(l.preparedHeads)
	if l.control == "starts-unrecorded" {
		delete(starts, "d")
	}
	for _, from := range []struct {
		task  string
		holds []string
	}{{"d", []string{"a", "b", "c"}}, {"e", []string{"a", "b", "c", "d"}}} {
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
}

func (l *taskCopiesLive) joinConflictRepaired() {
	l.t.Helper()
	d := l.walkToD()
	if l.control == "implementer-gone" {
		l.implementerGone(d)
	}
	step := l.prepare("d", d, "a", "c")
	if l.conflictedInput != "c" {
		l.t.Fatalf("d's agent hit a conflict merging %q, want c at %s", l.conflictedInput, l.lasts["c"])
	}
	l.commitAndReport("d", d, step)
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

func (l *taskCopiesLive) implementerGone(w composedWorker) {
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
	l.receiveRecovery(w, replacement)
}

// receiveRecovery serves D's replacement process. D's process ended in its task's turn, so the
// daemon takes the task back from that turn, binds D's next Dispatch launch of the same attempt to
// the replacement, and first sends the resumed session a relaunch notice that its process died.
// That second launch is what the control makes one-pod count.
func (l *taskCopiesLive) receiveRecovery(previous composedWorker, replacement composedLaunch) {
	l.t.Helper()
	r := l.fixture.home
	boot := l.fixture.streams[r]
	boot.mu.Lock()
	address, st := boot.address, boot.store
	boot.mu.Unlock()
	ctx := l.t.Context()
	spec := replacement.spec
	read := func() store.SavedTaskLaunch {
		saved, found, err := st.LatestTaskLaunch(ctx, l.key, previous.start.Task, previous.start.Attempt)
		if err != nil || !found {
			l.t.Fatalf("D's launches of attempt %s cannot be read: found %t (%v)", previous.start.Attempt, found, err)
		}
		return saved
	}
	bound := testwait.Until(l.t, "D's next launch bound to its replacement process", func() (store.SavedTaskLaunch, bool) {
		saved := read()
		return saved, saved.Launch == previous.start.Launch+1 && saved.ProcessGeneration == spec.Generation
	})
	if bound.Claim != spec.Claim || bound.Session != "" || bound.RecoveryNotice != "" {
		l.t.Fatalf("D's replacement launch is not an unregistered launch of its claim that owes its task again: %+v", bound)
	}
	stream := dialShim(l.t, address, spec.BootToken)
	l.t.Cleanup(stream.end)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: previous.start.Session, AgentID: previous.start.Session,
		OmpSessionFile: spec.ResumeSessionFile, PluginContract: api.DaemonAPIVersion(),
	}, false)
	var registered claim.RegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil ||
		registered.ClaimToken != spec.Claim || registered.Generation != spec.Generation || registered.Secret == "" {
		l.t.Fatalf("D's replacement registration returned HTTP %d %s", status, body)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: spec.Claim, SessionID: previous.start.Session, Secret: registered.Secret, Generation: spec.Generation,
	}, false)
	if status != http.StatusNoContent {
		l.t.Fatalf("D's replacement ready returned HTTP %d %s", status, body)
	}
	for {
		switch frame := stream.next().(type) {
		case shimwire.NegotiateProtocol:
			stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			stream.answerState(frame.ID, false)
		case shimwire.Prompt:
			prior := bound.TaskLaunch
			prior.Launch = previous.start.Launch
			ended, err := st.ReadTaskLaunch(ctx, prior, bound.TeamRun)
			if frame.TaskLaunch != nil || !strings.HasPrefix(frame.DeliveryID, "relaunch:") || frame.Message == "" ||
				err != nil || ended.EndedAt == nil || ended.ProcessGeneration != previous.start.Generation {
				l.t.Fatalf("D's replacement under launch %+v was not first sent a relaunch notice after launch %d's process ended: %+v; launch %d %+v (%v)",
					bound.TaskLaunch, previous.start.Launch, frame, previous.start.Launch, ended, err)
			}
			stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
			stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
			testwait.WithinPolling(l.t, 10*time.Second, testwait.Poll, "D's relaunch turn in its original session", func() bool {
				c := r.d.claim(spec.Claim)
				return c.Generation == spec.Generation && c.Session == previous.start.Session && c.InTurn
			})
			l.note("D's session %s, now in generation %d under launch %d, was first sent prompt %s, a relaunch delivery with a message and no task launch, after launch %d recorded its end of generation %d; the session then took its turn",
				previous.start.Session, spec.Generation, bound.Launch, frame.DeliveryID, previous.start.Launch, previous.start.Generation)
			return
		}
	}
}

func (l *taskCopiesLive) onePod(issues ...string) {
	l.t.Helper()
	launches, creates := l.podLaunches()
	calls := l.rt.Calls()
	if l.control == "calls-unread" {
		launches, creates, calls = nil, nil, nil
	}
	for _, issue := range issues {
		var pods []string
		for _, creation := range creates {
			if name, pod, _ := strings.Cut(creation, " "); name == "sandbox-"+strings.ToLower(issue) {
				pods = append(pods, pod)
			}
		}
		byWorker := map[claim.Token]int{}
		for _, launch := range launches {
			if key, ok := launch.claim.Issue(); ok && key == issue {
				if len(pods) != 1 || launch.pod != pods[0] {
					l.t.Fatalf("%s of %s went to %s, want the issue's one pod: %v", launch.method, launch.claim, launch.pod, pods)
				}
				byWorker[launch.claim]++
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
