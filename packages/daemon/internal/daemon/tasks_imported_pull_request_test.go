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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pullrequestissue"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const importedBranch = "deps/x"

type importedRig struct {
	*tasksRig
	number int
	head   string
}

type importedRigOptions struct {
	project  config.Project
	envoyURL string
	dispatch scratchDispatchOptions
	imported bool
}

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
		r.dispatchSQL(`update issues set created_by = $2::jsonb where key = $1`, r.key,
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

// Dispatch's import actor is not an identity the scratch server's public API lets the rig assume.
func (r *importedRig) dispatchSQL(statement string, args ...any) {
	r.t.Helper()
	conn, err := pgx.Connect(context.Background(), r.dispatch.database)
	if err != nil {
		r.t.Fatalf("connect to the scratch Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), statement, args...); err != nil {
		r.t.Fatalf("%s: %v", statement, err)
	}
}

func (r *importedRig) openedFor() (string, int) {
	r.t.Helper()
	var repo string
	var number int
	if err := r.st.Pool().QueryRow(context.Background(), `select opened_for_repo, opened_for_number from issues where key = $1`, r.key).Scan(&repo, &number); err != nil {
		r.t.Fatalf("read the opened pull request of %s: %v", r.key, err)
	}
	return repo, number
}

func (r *importedRig) pullRequest() string {
	return liveRepo + "#" + strconv.Itoa(r.number)
}

func (r *importedRig) reviewPullRequestPlan() string {
	return fmt.Sprintf(":::plan_task{#t pull_request=%q steps=\"reviewer acceptance:owner\"}\nReview and merge the bot's update.\n:::\n", r.pullRequest())
}

func (r *importedRig) walkImported(task string) {
	r.t.Helper()
	for !r.done {
		if r.d.state().Issues[r.key].Phase == phase.Accepting && r.took(task, phase.Accepting) == 0 {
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

func (r *importedRig) noImplementer() {
	r.t.Helper()
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleImplementer {
			r.t.Errorf("the daemon launched the implementer %s of %s, whose work is %s", call.Spec.Claim, r.key, r.pullRequest())
		}
	}
}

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

func TestAnArchitectRunsTheImportedPullRequestAsItsTask(t *testing.T) {
	r := newImportedRig(t, importedRigOptions{imported: true})
	artifact := r.document("plan.md", r.reviewPullRequestPlan())
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of a task whose work is %s = %d %s, want 200", r.pullRequest(), status, body)
	}
	r.openGate(phase.Reviewing)
	r.walkImported("t")

	r.noImplementer()
	r.nothingWritten()
	if merged := r.merged[r.number]; merged == "" || !r.ancestor(r.head, "main") {
		t.Errorf("P #%d merged as %q, main holds the bot's head %s: %v", r.number, merged, r.head, r.ancestor(r.head, "main"))
	}
	if got := r.attestationsOf("t"); !slices.Equal(got, []string{"t@1"}) {
		t.Errorf("the passes that attest t are %v, want its reviewer's at step 1", got)
	}
	reviewed := r.stepOf("t", phase.Reviewing, 1)
	if !strings.Contains(reviewed.text, "#"+strconv.Itoa(r.number)) {
		t.Errorf("the reviewer of t is told no P #%d:\n%s", r.number, reviewed.text)
	}
	r.recordsName("t", "step", "merge")
}

func TestAPullRequestTaskThatNoStepAttestsRunsAsWritten(t *testing.T) {
	r := newImportedRig(t, importedRigOptions{imported: true})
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
