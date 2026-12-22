package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestImplementationTypeCompletesOnlyOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{stepOrderModel}
	r := newTasksPodRig(t, &proof, false)
	var pullListUnavailable atomic.Bool
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if pullListUnavailable.Load() && req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/pulls" && req.URL.Query().Has("head") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		r.serveGitHub(w, req)
	}})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)

	registerOrderedPlan(r, stepOrderCoder+planOf("implementer", "coder", "reviewer", "acceptance:owner"))
	r.openGate(phase.Implementing)
	implementer, first := expectOrderedStep(r, "a", 1, phase.Implementing)
	r.implement(implementer, first)
	coder, step := expectOrderedStep(r, "a", 2, phase.Step)
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the implementer opened no pull request on %s", step.branch)
	}
	r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
	before := r.lasts["a"]
	// Without the live pull request read, only the webhook can confirm the new head.
	pullListUnavailable.Store(true)
	r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", "Prepare the coder's work")
	intermediate := r.inPod(step.dir, "rev-parse", "HEAD")
	r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", "Complete the coder's work")
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	r.inPod(step.dir, "push", "--quiet", "origin", head+":refs/heads/"+step.branch)
	finishOrderedImplementation(r, coder, head)
	assertOrderedPlace(r, "a", 2)

	synchronize := func(event, from, to string) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"action": "synchronize", "kind": "pr", "repo": liveRepo, "number": fmt.Sprint(number),
			"base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo, "head_sha": to, "before": from,
			"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			t.Fatal(err)
		}
		r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", event, string(payload)))
	}
	synchronize("coder-intermediate-head", before, intermediate)
	assertOrderedPlace(r, "a", 2)
	pullListUnavailable.Store(false)
	synchronize("coder-head-available", intermediate, head)
	_, review := expectOrderedStep(r, "a", 3, phase.Reviewing)
	if review.branch != step.branch {
		t.Fatalf("review was started on %q, want the coder's branch %q", review.branch, step.branch)
	}
}

// The first step of the type implementation opens the task's pull request whatever its role, and
// each later step of that type works on it. `coder implementer reviewer acceptance:owner` is
// registered through register_plan and driven: the coder, the plan's own role of the type
// implementation, pushes its work, and its pass with no pull request open on the task's branch is
// refused HANDOFF_NO_PULL_REQUEST and leaves the task at the coder's step. The coder opens the
// task's pull request and passes again at the same commit, which moves the task to the
// implementer, whose task names the coder's pull request and tells it to push onto it and open no
// other. Its completion moves the task to its review on the same branch, where the coder's pull
// request is open.
//
// The faults it catches are a step of the type implementation before the built-in implementer
// passing with no pull request (main's rule, under which the coder's first pass answers 200 and the
// implementer opens the task's pull request; its control: api/handoff.go reading GitHub only for
// the built-in implementer, and core/workflow's implementationCompletion answering false at
// StepPhase), and a later built-in implementer told nothing of its task's open pull request, whose
// role prompt then has it open one with its first push. The walk counts no open pull requests: the
// rig's implementer opens one only where none is open on its branch (tasksRig.implement), so the
// count reads the rig, not the daemon.
func TestTheFirstImplementationStepOpensTheTasksPullRequestWhateverItsRole(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false, stepOrderModel)
	registerOrderedPlan(r, stepOrderCoder+planOf("coder", "implementer", "reviewer", "acceptance:owner"))
	r.openGate(phase.Step)
	coder, step := expectOrderedStep(r, "a", 1, phase.Step)
	if want := "Your pass moves this task on only once its own pull request, open from " + step.branch; !strings.Contains(step.text, want) {
		t.Fatalf("the coder's task does not tell it %q: %q", want, step.text)
	}
	at := r.local(r.key, step.dir)
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	if err := os.WriteFile(filepath.Join(at, "coded.txt"), []byte("the coder's work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the coder's work")
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	coded := r.inPod(step.dir, "rev-parse", "HEAD")
	r.lasts["a"] = coded

	pass := api.HandoffCompleteRequest{Summary: "coded", Verdict: "pass", Commit: coded}
	status, body := r.complete(coder, pass)
	var refusal api.Failure
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "HANDOFF_NO_PULL_REQUEST" {
		t.Fatalf("the coder's pass with no pull request open on %s = %d %s, want 409 HANDOFF_NO_PULL_REQUEST", step.branch, status, body)
	}
	assertOrderedPlace(r, "a", 1)

	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"title": r.key + ": " + step.task,
		"head": step.branch, "base": "main", "body": "Dispatch: " + r.key}, http.StatusCreated, nil)
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the coder opened no pull request on %s", step.branch)
	}
	finishOrderedImplementation(r, coder, coded)
	implementer, step := expectOrderedStep(r, "a", 2, phase.Implementing)
	if told := pushesOntoOwnPullRequest.FindStringSubmatch(step.text); told == nil || told[1] != fmt.Sprintf("%s#%d", liveRepo, number) {
		t.Fatalf("the implementer's task, with the coder's #%d open on %s, does not tell it to push onto that pull request and open no other: %q", number, step.branch, step.text)
	}
	r.implement(implementer, step)
	_, review := expectOrderedStep(r, "a", 3, phase.Reviewing)
	if got := r.openPullOf(review.branch); got != number {
		t.Fatalf("the review of task a stands on %s with pull request #%d open, want the coder's #%d", review.branch, got, number)
	}
}

// pushesOntoOwnPullRequest is what the task of a step of the type implementation says where its
// task's own pull request is open: the line that names that pull request, then that the step
// pushes its work onto it and opens no other.
var pushesOntoOwnPullRequest = regexp.MustCompile(` Pull request: (\S+)\. Push your work onto it and open no other pull request\.`)

// A later step of the type implementation of a stacked task works on the task's open pull request
// and is told no base to open one against. a runs `implementer reviewer`, b needs a and runs `coder
// implementer reviewer`, and c needs b and runs `tester`, so b's pull request is against a's
// branch. b's coder is told to open its pull request against a's branch, which is the control that
// the plan stacks b; it opens it there and passes. b's implementer is then told to push onto that
// pull request and open no other, and is told no base to open a pull request against.
//
// The fault it catches is the base of the pull request (workflow's pullRequestBase) told to each
// step of the type implementation, so a later step whose pull request is open is told to open one.
func TestALaterImplementationStepOfAStackedTaskPushesOntoItsOpenPullRequest(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false, stepOrderModel)
	registerOrderedPlan(r, stepOrderCoder+r.planText(tasksPlan{order: []string{"a", "b", "c"},
		needs: map[string][]string{"b": {"a"}, "c": {"b"}},
		steps: map[string]string{"a": "implementer reviewer", "b": "coder implementer reviewer", "c": "tester"}}))
	r.openGate(phase.Implementing)
	at := func(task string, place int, p phase.Phase) (*stepClaimant, taskStep) {
		return r.stepWhere(fmt.Sprintf("task %s step %d (%s)", task, place, p), func(s taskStep) bool {
			return s.task == task && s.place == place && s.phase == string(p)
		})
	}
	implementer, step := at("a", 1, phase.Implementing)
	r.implement(implementer, step)
	base := step.branch
	reviewer, step := at("a", 2, phase.Reviewing)
	r.review(reviewer, step)

	coder, step := at("b", 1, phase.Step)
	if told := pullBasePattern.FindStringSubmatch(step.text); told == nil || told[1] != base {
		t.Fatalf("b's coder is told the base %v, want a's branch %s: %q", told, base, step.text)
	}
	dir := r.local(r.key, step.dir)
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	if _, err := r.git.Try(dir, "git", "merge-base", "--is-ancestor", "HEAD", "origin/"+step.branch); err == nil {
		r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("the coder's work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the coder's work on b")
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	coded := r.inPod(step.dir, "rev-parse", "HEAD")
	r.lasts["b"] = coded
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"title": r.key + ": " + step.task,
		"head": step.branch, "base": base, "body": "Dispatch: " + r.key}, http.StatusCreated, nil)
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the coder opened no pull request on %s", step.branch)
	}
	finishOrderedImplementation(r, coder, coded)

	_, step = at("b", 2, phase.Implementing)
	if told := pullBasePattern.FindStringSubmatch(step.text); told != nil {
		t.Fatalf("b's implementer, with #%d open against %s, is told to open a pull request against %s: %q", number, base, told[1], step.text)
	}
	if told := pushesOntoOwnPullRequest.FindStringSubmatch(step.text); told == nil || told[1] != fmt.Sprintf("%s#%d", liveRepo, number) {
		t.Fatalf("b's implementer, with #%d open on %s, is not told to push onto it and open no other: %q", number, step.branch, step.text)
	}
}
