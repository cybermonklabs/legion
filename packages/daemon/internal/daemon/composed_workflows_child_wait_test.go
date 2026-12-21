//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func composedChildWaitDefaults(t *testing.T) {
	// The explicit arm puts the new task at its first start before any other boundary can
	// be held. This is where the control that applies the wait to every start must fail.
	if !t.Run("explicit", composedExplicitChildWait) || !t.Run("default", composedDefaultChildWait) {
		return
	}
	composedCapture(t, "child-wait-defaults-complete.json", map[string]any{"case": "child-wait-defaults", "complete": true})
}

type composedChildWaitRig struct {
	*liveTasksRun
	cli  cliShell
	root string
}

func newComposedChildWaitRig(t *testing.T, name string) *composedChildWaitRig {
	t.Helper()
	root, nats := liveCLICheckout(t), os.Getenv(liveNATSURLEnv)
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: root, natsURL: nats,
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "child-wait-"+name+"-dispatch.log"))})
	proof := newLiveProofWith(t, nats, false, true)
	r := newTasksPodRig(t, &proof, false)
	// Take the project and worker rig, but let public admission create the parent and its claim.
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 0, config.Project{}, nil)
	const title = "Assemble the instrument console"
	var issue scratchIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": title, "spec": "Wire the instrument console.", "labels": []string{"legion"},
	}, http.StatusCreated, &issue)
	if issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("parent creation gave no issue or spec: %+v", issue)
	}
	r.issues = []walkIssue{{key: issue.Key, title: title}}
	r.specs[issue.Key] = issue.PrimaryArtifactID
	r.on(issue.Key)
	r.boot()
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "todo"}, http.StatusOK, nil)
	r.waitPhase(phase.Admitted)
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	awaitDispatchStatus(t, board.base, r.key, "in_progress")

	person := personHandoverRig{t: t, baseURL: board.base}
	live := &liveTasksRun{tasksRig: r, played: map[string]map[claim.Token]bool{}}
	live.startWalk(r.key, false)
	return &composedChildWaitRig{
		liveTasksRun: live,
		cli:          cliShell{t: t, dir: t.TempDir(), session: "composed-child-wait", base: board.base, token: person.mintPersonalToken("composed-child-wait", "person")},
		root:         root,
	}
}

func (r *composedChildWaitRig) fileChild() string {
	r.t.Helper()
	out, code := r.cli.bun(nil, dispatchCLI(r.root), "issue", "--project", r.cfg.Project, "--parent", r.key, "--title", "Collect calibration data")
	line, _, _ := strings.Cut(string(out.stdout), "\n")
	child, _, found := strings.Cut(strings.TrimPrefix(line, "Created "), ": ")
	if code != 0 || !strings.HasPrefix(line, "Created ") || !found || !strings.HasPrefix(child, r.cfg.Project+"-") || child == r.key {
		r.t.Fatalf("filing the ordinary child with Dispatch returned %d: %s%s", code, out.stdout, out.stderr)
	}
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, "the open child and its parent to reach the daemon", func() bool {
		var seen bool
		if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from dispatch_issues where key = $1 and parent = $2 and status = 'triage')`, child, r.key).Scan(&seen); err != nil {
			r.t.Fatal(err)
		}
		return seen
	})
	return child
}

type composedWorkerRun struct {
	Claim claim.Token `json:"claim"`
	Entry int64       `json:"entry"`
	Run   string      `json:"run"`
}

func (r *composedChildWaitRig) implementation(task string) composedWorkerRun {
	r.t.Helper()
	var run composedWorkerRun
	if err := r.st.Pool().QueryRow(r.t.Context(), `select claim, entry, run from step_starts
		where issue = $1 and task = $2 and role = 'implementer' and kind = 'step'
		order by generation desc, starts desc limit 1`, r.key, task).
		Scan(&run.Claim, &run.Entry, &run.Run); err != nil {
		r.t.Fatalf("read %s's implementation of %s: %v", r.key, task, err)
	}
	return run
}

func (r *composedChildWaitRig) fileDuring(worker *stepClaimant, step taskStep, evidence string) (string, composedWorkerRun) {
	r.t.Helper()
	before := r.implementation(step.task)
	launches := r.launchesOfRole(claim.RoleImplementer)
	if before.Claim != worker.token || before.Entry == 0 || before.Run != string(record.RunOpen) || len(launches) != 1 {
		r.t.Fatalf("before filing: task %s has run %+v and launches %v, want one open run of %s", step.task, before, launches, worker.token)
	}
	child := r.fileChild()
	after := r.implementation(step.task)
	if after != before || len(r.launchesOfRole(claim.RoleImplementer)) != len(launches) {
		r.t.Fatalf("filing %s replaced task %s's worker: before %+v, after %+v", child, step.task, before, after)
	}
	composedCapture(r.t, evidence, map[string]any{"parent": r.key, "child": child, "task": step.task, "before": before, "after": after})
	return child, before
}

func (r *composedChildWaitRig) issueRecord() record.Issue {
	r.t.Helper()
	return recordOf(r.t, r.st.Pool(), r.records, r.key)
}

func (r *composedChildWaitRig) requireOpenChild(child string) {
	r.t.Helper()
	shown := scratchIssueOf(r.t, r.dispatch.base, child)
	if shown.Parent == nil || *shown.Parent != r.key || shown.Status != "triage" {
		r.t.Fatalf("Dispatch shows %+v for %s, want an open triage child of %s", shown, child, r.key)
	}
}

func (r *composedChildWaitRig) independentStart(child string) (*stepClaimant, taskStep) {
	r.t.Helper()
	r.requireOpenChild(child)
	if wait := r.issueRecord().ChildrenWait; wait != nil && wait.Owner.String() == "independent" &&
		wait.Start == phase.Implementing && slices.Equal(wait.Children, []string{child}) && r.startsOf("independent") == 0 {
		r.t.Fatalf("child-wait independent start: %s held the new independent task at implementing with no start", child)
	}
	worker, step := r.firstStepOf("independent")
	if step.phase != string(phase.Implementing) || worker.role != claim.RoleImplementer {
		r.t.Fatalf("the independent task was given %s to %s, want implementing on an implementer claim", step.phase, worker.token)
	}
	return worker, step
}

func composedDefaultChildWait(t *testing.T) {
	r := newComposedChildWaitRig(t, "default")
	r.openGate(phase.Planning)
	r.plan()
	worker, step := r.nextStep("the default task's implementation")
	if step.task != "default" || step.phase != string(phase.Implementing) {
		t.Fatalf("default worker received %s/%s, want default/implementing", step.task, step.phase)
	}
	child, before := r.fileDuring(worker, step, "child-wait-default-worker.json")
	r.implement(worker, step)
	ended := r.implementation(step.task)
	if ended.Claim != before.Claim || ended.Entry != before.Entry || ended.Run != string(record.RunEnded) {
		t.Fatalf("the original implementation did not end on the same claim and entry: before %+v, after %+v", before, ended)
	}
	r.requireOpenChild(child)
	// The completion handler returns after the next boundary has been decided, not after delivery.
	after := r.issueRecord()
	if after.Phase == phase.Testing && after.ChildrenWait == nil {
		t.Fatalf("child-wait default readiness: default entered testing with %s still open", child)
	}
	wait := after.ChildrenWait
	var testerStarts int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and task = $2 and role = 'tester'`,
		r.key, step.task).Scan(&testerStarts); err != nil {
		t.Fatal(err)
	}
	if after.Phase != phase.AwaitingChildren || wait == nil || wait.Owner.String() != step.task ||
		wait.Start != phase.Testing || !slices.Equal(wait.Children, []string{child}) || testerStarts != 0 {
		t.Fatalf("after ending default implementation, %s is in %s with wait %+v and starts %v; want its testing boundary held only by %s",
			r.key, after.Phase, wait, r.stepStarts(), child)
	}
	composedCapture(t, "child-wait-default-readiness.json", map[string]any{
		"parent": r.key, "phase": after.Phase, "task": wait.Owner.String(), "held_phase": wait.Start, "child": child, "ended": ended,
	})

	// A later owner's plan keeps default and adds an independent task. In an owner's plan no task
	// waits on an unbound child, so the saved testing start goes back to work and the new task
	// starts, both while the child stays open.
	artifact := r.document("plan.md", textPlan(step.task, "", "Wire the instrument console with the calibration data.")+"\n"+
		r.planText(tasksPlan{order: []string{"independent"}, steps: map[string]string{"independent": "implementer:extra"}}))
	status, answer := r.registerPlan(artifact, 1) // The default plan is version zero.
	if status != http.StatusOK {
		t.Fatalf("registering the owner plan that keeps default beside an independent task returned %d %s", status, answer)
	}
	r.requireOpenChild(child)
	if wait := r.issueRecord().ChildrenWait; wait != nil && wait.Owner.String() == "independent" &&
		wait.Start == phase.Implementing && r.startsOf("independent") == 0 {
		t.Fatalf("child-wait independent start: %s held the new independent task at implementing with no start", child)
	}
	started := map[string]*stepClaimant{}
	steps := map[string]taskStep{}
	for len(steps) < 2 {
		agent, next := r.nextStepOn("the independent task's implementation and the kept default task's testing")
		want := map[string]string{step.task: string(phase.Testing), "independent": string(phase.Implementing)}[next.task]
		if _, again := steps[next.task]; again || next.phase != want {
			t.Fatalf("with %s open the owner's plan gave %s/%s, want %s/testing and independent/implementing once each", child, next.task, next.phase, step.task)
		}
		started[next.task], steps[next.task] = agent, next
	}
	r.requireOpenChild(child)
	later := r.issueRecord()
	if later.Generation != after.Generation || later.ChildrenWait != nil {
		t.Fatalf("after the owner's plan %s is at generation %d with wait %+v, want generation %d and no wait", r.key, later.Generation, later.ChildrenWait, after.Generation)
	}
	composedCapture(t, "child-wait-default-later-plan.json", map[string]any{
		"parent": r.key, "child": child, "plan_version": 1, "task": steps["independent"].task, "claim": started["independent"].token,
		"default_task": steps[step.task].task, "default_phase": steps[step.task].phase, "default_claim": started[step.task].token,
	})
}

func composedExplicitChildWait(t *testing.T) {
	r := newComposedChildWaitRig(t, "explicit")
	plan := tasksPlan{
		order: []string{"build", "integrate"}, needs: map[string][]string{"integrate": {"build"}},
		steps: map[string]string{"build": "implementer tester", "integrate": "implementer:join"},
	}
	artifact := r.givePlanText(r.planText(plan))
	r.openGate(phase.Implementing)
	worker, step := r.firstStepOf("build")
	child, _ := r.fileDuring(worker, step, "child-wait-explicit-worker.json")
	plan.order = []string{"build", "independent", "integrate"}
	plan.needs["integrate"] = []string{"build", "independent"}
	plan.steps["independent"] = "implementer:extra"
	version := r.nextVersion(artifact, r.planText(plan))
	if status, body := r.registerPlan(artifact, version); status != http.StatusOK {
		t.Fatalf("registering the later owner plan with an independent task returned %d %s", status, body)
	}
	independent, first := r.independentStart(child)
	composedCapture(t, "child-wait-explicit-later-plan.json", map[string]any{
		"parent": r.key, "child": child, "plan_version": version, "task": first.task, "claim": independent.token,
	})
	r.implement(independent, first)
	r.implement(worker, step)
	tester, test := r.nextStep("the unrelated build's testing step while its child is open")
	if test.task != "build" || test.phase != string(phase.Testing) || r.issueRecord().ChildrenWait != nil {
		t.Fatalf("the explicit plan did not start build/testing without a child wait: %+v", test)
	}
	r.test(tester, test)
	integrator, integration := r.firstStepOf("integrate")
	r.implement(integrator, integration)
	for {
		agent, next := r.nextStep("the integration task's retro or merge")
		if next.task != "integrate" {
			t.Fatalf("the final task was %s/%s, want integrate", next.task, next.phase)
		}
		switch phase.Phase(next.phase) {
		case phase.Retro:
			r.retroOf(agent, next)
		case phase.Merging:
			r.mergeWithOpenChild(next, child)
			return
		default:
			t.Fatalf("unexpected integration boundary %s", next.phase)
		}
	}
}

// The ordinary task rig waits for done after a merge. This merge must instead reach a positive
// close decision naming the child; finding the parent not done before the decision proves nothing.
func (r *composedChildWaitRig) mergeWithOpenChild(step taskStep, child string) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the merger of %s has no pull request on %s", step.task, step.branch)
	}
	head := r.repo.Head(t, step.branch)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{
		"base": "main", "head": step.branch, "commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, step.branch),
	}, http.StatusCreated, &merge)
	if merge.SHA == "" {
		t.Fatalf("merging pull request #%d returned no merge commit", number)
	}
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge.SHA
	r.githubMu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "merged": "true",
		"merge_commit_sha": merge.SHA, "head_sha": head, "base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
	var stored record.StoredWait
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "aggregate close to name the open child after the parent merged", func() bool {
		issue := r.issueRecord()
		if issue.Phase == phase.Done {
			t.Fatalf("%s closed after merge while its included child %s was still open", r.key, child)
		}
		if issue.Phase != phase.Verifying || len(issue.CloseWait) == 0 {
			return false
		}
		stored = record.StoredWait{}
		if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
			t.Fatal(err)
		}
		return len(stored.OpenChildren) == 1 && stored.OpenChildren[0].Key == child
	})
	r.requireOpenChild(child)
	if shown := scratchIssueOf(t, r.dispatch.base, r.key); shown.Status == "done" {
		t.Fatalf("Dispatch closed %s while %s still held the aggregate close", r.key, child)
	}
	composedCapture(t, "child-wait-explicit-close.json", map[string]any{
		"parent": r.key, "child": child, "merge": merge.SHA, "issue_phase": phase.Verifying, "wait": stored,
	})
}
