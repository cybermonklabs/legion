// The whole-daemon tests of a task whose work is an existing pull request (spec R30): pull request
// P is open on the branch deps/x, which a bot pushed and no Legion run made, and Dispatch opened the
// walk's issue for P. Each test boots the daemon on the tasks rig (tasks_rig_test.go): the fake
// runtime's pod, a real git repository behind the fake GitHub and a real Dispatch of this checkout.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/pullrequestissue"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// importedBranch is the head branch of the bot's pull request, which no Legion run makes.
const importedBranch = "deps/x"

const createTaskPullRequestOn = "DISPATCH_CREATE_TASK_PULL_REQUEST=on"

// importedRig is the tasks rig of an issue whose task names pull request number, open on
// importedBranch at head, which the bot pushed before the daemon booted.
type importedRig struct {
	*tasksRig
	number int
	head   string
}

// importedRigOptions: project sets the project's default steps; envoyURL and dispatch point the
// daemon and the scratch Dispatch at a live proof's listener, broker and build (the zero values
// keep the package's pool broker and a Dispatch of this checkout); imported holds the walk's issue
// as one Dispatch opened for P.
type importedRigOptions struct {
	project  config.Project
	envoyURL string
	dispatch scratchDispatchOptions
	imported bool
}

// newImportedRig readies the tasks rig as newTasksRig does, but before the boot the bot pushes
// importedBranch and opens its pull request. With options.imported, Dispatch holds the walk's issue
// as one it opened for that pull request: its creator is Dispatch's actor of such issues and its
// one link is the pull request's import URL (pullrequestissue), as INFRA-4843's open writes them.
func newImportedRig(t *testing.T, options importedRigOptions) *importedRig {
	t.Helper()
	natsURL := options.dispatch.natsURL
	if natsURL == "" {
		natsURL = workflowNATS(t)
	}
	proof := newLiveProofWith(t, natsURL, options.dispatch.natsURL == "", true)
	if options.envoyURL != "" {
		proof.cfg.EnvoyURL = options.envoyURL
	}
	r := &importedRig{tasksRig: newTasksPodRig(t, &proof, false)}
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, options.dispatch), 1, options.project, nil)
	r.head = r.repo.Commit(t, importedBranch, map[string]string{"deps.txt": "lodash 4.17.21\n"}, "Bump lodash to 4.17.21")
	var opened struct {
		Number int `json:"number"`
	}
	r.hub("bot", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"title": "Bump lodash to 4.17.21",
		"head": importedBranch, "base": "main", "body": "Bumps lodash."}, http.StatusCreated, &opened)
	r.number = opened.Number
	if options.imported {
		r.dispatch.dispatchSQL(`update issues set created_by = $2::jsonb where key = $1`, r.key,
			fmt.Sprintf(`{"kind":%q,"id":%q}`, pullrequestissue.ActorKind, pullrequestissue.ActorID))
		r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"external_links": []map[string]string{
			{"url": pullrequestissue.ImportURL(liveRepo, int64(r.number))}}}, http.StatusOK, nil)
	}
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	if options.imported {
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon to read "+r.key+"'s opened pull request", func() bool {
			repo, number := r.openedFor()
			return strings.EqualFold(repo, liveRepo) && number == r.number
		})
	}
	return r
}

// openedFor is the pull request the daemon's record holds as the one Dispatch opened the walk's
// issue for.
func (r *importedRig) openedFor() (string, int) {
	r.t.Helper()
	var repo string
	var number int
	if err := r.st.Pool().QueryRow(context.Background(), `select opened_for_repo, opened_for_number from issues where key = $1`, r.key).Scan(&repo, &number); err != nil {
		r.t.Fatalf("read the opened pull request of %s: %v", r.key, err)
	}
	return repo, number
}

// pullRequest is P as a task's pull_request names it.
func (r *importedRig) pullRequest() string {
	return liveRepo + "#" + strconv.Itoa(r.number)
}

// reviewPullRequestPlan is the plan whose one task t has P as its work, with a reviewer and the
// owner's acceptance.
func (r *importedRig) reviewPullRequestPlan() string {
	return fmt.Sprintf(":::plan_task{#t pull_request=%q steps=\"reviewer acceptance:owner\"}\nReview and merge the bot's update.\n:::\n", r.pullRequest())
}

// walkImported works every step the daemon gives an agent of the issue until the issue is done:
// the owner signs off the task that merges where it stands in accepting, and every other step is
// the tasks rig's (workStep). A step of the implementation phase fails the test: no agent of the
// task makes its work.
func (r *importedRig) walkImported(task string) {
	r.t.Helper()
	for !r.done {
		// These plans put owner acceptance after the final review, or first when there is no
		// review. Review completion can return before the mergeability read opens acceptance.
		// Do not wait for an agent task in that gap: the owner receives a notice, not a task.
		if r.took(task, phase.Accepting) == 0 &&
			(r.took(task, phase.Reviewing) > 0 || r.d.state().Issues[r.key].Phase == phase.Accepting) {
			r.waitPhase(phase.Accepting)
			r.signOff(r.key)
			r.walked = append(r.walked, walkedStep{taskStep: taskStep{task: task, phase: string(phase.Accepting)}})
			continue
		}
		c, step := r.nextStep("the next step of " + r.key)
		if step.phase == string(phase.Implementing) {
			r.t.Fatalf("%s was given an implementation step of task %s, whose work is %s: %q", c.token, step.task, r.pullRequest(), step.text)
		}
		r.workStep(c, step)
	}
}

// nothingWritten fails the test unless importedBranch stands at the bot's head, the repository holds
// no branch but importedBranch and main, and GitHub holds no pull request but P: no write of the
// daemon or of an agent created, moved or reset a branch, or opened a pull request.
func (r *importedRig) nothingWritten() {
	r.t.Helper()
	if head := r.repo.Head(r.t, importedBranch); head != r.head {
		r.t.Errorf("%s stands at %s, want the bot's %s: something wrote the pull request's branch", importedBranch, head, r.head)
	}
	branches, err := r.git.Try(r.repo.Dir(), "git", "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if err != nil {
		r.t.Fatalf("list branches of %s: %v: %s", liveRepo, err, branches)
	}
	if got := strings.Fields(branches); !slices.Equal(got, []string{importedBranch, "main"}) {
		r.t.Errorf("GitHub holds branches %v, want only %s and main", got, importedBranch)
	}
	if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Number != r.number {
		r.t.Errorf("GitHub holds pull requests %+v, want only %s", pulls, r.pullRequest())
	}
}

// noImplementer fails the test unless the daemon launched no implementer of the issue.
func (r *importedRig) noImplementer() {
	r.t.Helper()
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleImplementer {
			r.t.Errorf("the daemon launched the implementer %s of %s, whose work is %s", call.Spec.Claim, r.key, r.pullRequest())
		}
	}
}

// recordsName fails the test unless Dispatch's step records of the walk's issue name P on each
// record of a step of task, of its merge among them.
func (r *importedRig) recordsName(task string, kinds ...string) {
	r.t.Helper()
	r.waitStepsOf(r.key, "the step records of "+task+" naming "+r.pullRequest(), func(read stepRecordsRead) error {
		var seen []string
		for _, record := range read.records() {
			if record.Task != task {
				continue
			}
			if record.Repo == nil || record.PullRequest == nil || !strings.EqualFold(*record.Repo, liveRepo) || *record.PullRequest != r.number {
				return fmt.Errorf("the record of %s step %d of %s names %v#%v, want %s", record.Kind, record.Step, task, record.Repo, record.PullRequest, r.pullRequest())
			}
			seen = append(seen, record.Kind)
		}
		for _, kind := range kinds {
			if !slices.Contains(seen, kind) {
				return fmt.Errorf("no record of kind %s of %s yet: %v", kind, task, seen)
			}
		}
		return nil
	})
}

// reviewAndMergePullRequest walks the plan of reviewPullRequestPlan once it is registered: the
// reviewer of t's step 1 is told P and launched at P's head, in a checkout of importedBranch at the
// bot's head; its pass attests t; the owner accepts t once and the merger merges P, whose head
// main then holds. No implementer starts, nothing writes a branch or opens a pull request, and
// Dispatch's records of t's steps and merge name P.
func (r *importedRig) reviewAndMergePullRequest() {
	t := r.t
	t.Helper()
	r.openGate(phase.Reviewing)
	reviewer, step := r.nextStep("the reviewer of task t")
	if step.task != "t" || step.phase != string(phase.Reviewing) || step.place != 1 || step.branch != importedBranch ||
		step.dir == "" || !strings.Contains(step.text, "#"+strconv.Itoa(r.number)) || r.openPullOf(step.branch) != r.number {
		t.Fatalf("reviewer received %+v, want step 1 of t on %s for %s", step, importedBranch, r.pullRequest())
	}
	var launchHead string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleReviewer && call.Spec.BootToken == reviewer.bootToken {
			launchHead = call.Spec.ReviewHead
		}
	}
	if checkout := r.inPod(step.dir, "rev-parse", "HEAD"); checkout != r.head || launchHead != r.head {
		t.Fatalf("reviewer checkout at %s and launch head %s, want %s at %s", checkout, launchHead, r.pullRequest(), r.head)
	}
	t.Logf("reviewer received %s at %s in its checkout of %s", r.pullRequest(), r.head, step.branch)
	r.workStep(reviewer, step)
	r.walkImported("t")
	r.noImplementer()
	r.nothingWritten()
	if got := r.took("t", phase.Accepting); got != 1 {
		t.Errorf("owner accepted task t %d times, want 1", got)
	}
	if got := r.attestationsOf("t"); !slices.Equal(got, []string{"t@1"}) {
		t.Errorf("task t has attestations %v, want only its review at step 1", got)
	}
	if merged := r.merged[r.number]; merged == "" || !r.ancestor(r.head, "main") {
		t.Errorf("%s merged as %q; want its head %s on main", r.pullRequest(), merged, r.head)
	}
	r.recordsName("t", "step", "merge")
	t.Logf("steps: %s; merge of %s: %s", strings.Join(r.walkedLines(), "; "), r.pullRequest(), r.merged[r.number])
}

// Check v-existing-pr (first part). The architect gives task t P as its work with the steps reviewer
// and acceptance:owner; Legion takes the plan and starts no implementer. The reviewer of t reads P's
// head on deps/x and its pass attests t; the owner accepts that head and the merger merges P. The
// branch is never written or reset, and Legion opens no pull request; Dispatch's step records of t
// name P.
func TestAnArchitectRunsTheImportedPullRequestAsItsTask(t *testing.T) {
	r := newImportedRig(t, importedRigOptions{
		imported: true,
		dispatch: scratchDispatchOptions{env: []string{createTaskPullRequestOn}},
	})
	artifact := r.document("plan.md", r.reviewPullRequestPlan())
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of a task whose work is %s = %d %s, want 200", r.pullRequest(), status, body)
	}
	r.reviewAndMergePullRequest()
}

// Check v-refusal, case 14 as amended: a task whose work is P and that no step attests runs as
// written. The architect gives t P with the owner's acceptance alone; Legion takes the plan, starts
// no implementer and no step of its own, and the owner's acceptance moves t to its merge, which
// merges P.
func TestAPullRequestTaskThatNoStepAttestsRunsAsWritten(t *testing.T) {
	r := newImportedRig(t, importedRigOptions{
		imported: true,
		dispatch: scratchDispatchOptions{env: []string{createTaskPullRequestOn}},
	})
	artifact := r.document("plan.md", fmt.Sprintf(":::plan_task{#t pull_request=%q steps=\"acceptance:owner\"}\nAccept and merge the bot's update.\n:::\n", r.pullRequest()))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of a task whose work is %s with no attesting step = %d %s, want 200", r.pullRequest(), status, body)
	}
	r.openGate(phase.Accepting)
	r.walkImported("t")

	r.noImplementer()
	r.nothingWritten()
	for _, at := range []phase.Phase{phase.Testing, phase.Reviewing} {
		if n := r.took("t", at); n != 0 {
			t.Errorf("t took %d steps of %s, a step its plan names none of", n, at)
		}
	}
	if merged := r.merged[r.number]; merged == "" {
		t.Errorf("P #%d was not merged", r.number)
	}
}

// Check v-existing-pr (first part, its second run). The issue's owner gives no plan: the default
// task has P as its work and runs the project's default steps less the implementer, so no
// implementer starts beside P, and the tester, the reviewer and the owner's acceptance read P.
func TestAnImportedPullRequestRunsTheDefaultWithoutAnImplementer(t *testing.T) {
	defaults, err := planmodel.ParseSteps("implementer tester reviewer acceptance:owner")
	if err != nil {
		t.Fatal(err)
	}
	r := newImportedRig(t, importedRigOptions{imported: true, project: config.Project{DefaultSteps: defaults}})
	r.openGate(phase.Testing)
	r.walkImported(planmodel.DefaultTask)

	r.noImplementer()
	r.nothingWritten()
	for _, at := range []phase.Phase{phase.Testing, phase.Reviewing} {
		if r.took(planmodel.DefaultTask, at) != 1 {
			t.Errorf("the default task took %d steps of %s, want 1: %v", r.took(planmodel.DefaultTask, at), at, r.walkedLines())
		}
	}
	if r.tested["deps.txt"] != "lodash 4.17.21\n" {
		t.Errorf("the tester read %v, want P's deps.txt", r.tested)
	}
	if merged := r.merged[r.number]; merged == "" {
		t.Errorf("P #%d was not merged", r.number)
	}
	r.recordsName(planmodel.DefaultTask, "step", "merge")
}
