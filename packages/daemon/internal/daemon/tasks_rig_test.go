// The rig of the whole-daemon tests of an owner's plan of several tasks (tasks_test.go): the
// owner's rig (ownerStepsRig, owner_steps_rig_test.go), with its issue at admitted and its
// architect the owner, booted under `runtime: kubernetes` over a runtime of its own (tasksPod),
// with a real git repository behind the fake GitHub (githubtest.GitRepo). The architect gives the
// plan through register_plan (givePlan's registerPlan) and opens the gate (openGate), and the rig
// then plays every agent the daemon launches (agentOf), each over the worker stream as the step
// records' rig plays one (stepClaimant), whatever its name: `implementer-2` and a key's agent
// as much as a role's own.
//
// tasksPod is the fake runtime grown the issue's pod: every launch of an issue goes into the pod
// of that issue's Sandbox, which the first launch creates, as the Sandbox runtime finds an issue's
// Sandbox by its name (issueSandboxName), and each create is logged (creates). The pod's disk is a
// directory of the test (root): the pod's own path of each directory, under sandbox.TreeRoot, is
// that path under root. The pod's creation makes the issue's clone of the GitHub repository and
// the issue's working copy (sandbox.WorkspaceDir), as the pod's init container does; each
// adoption of a task's branch makes that task's working copy beside it (workspace.TaskDir), from
// the branch as GitHub holds it, as the shim's adoption does (shim.adoptionDir), and logs the
// commit it started at (copies). Every git command in the pod takes the clone's one lock, as the
// pod's CloneLock does.
//
// Each fact of GitHub reaches the daemon through its own reads and its own intake, never through a
// write to its store. An implementer commits in the directory its task's working copy line names,
// pushes its branch to the repository, opens its pull request through GitHub's API against the
// base its task names (main where it names none) and completes; a reviewer's step is a person's
// approval on the stream at the pull request's head and the reviewer's completion at that head; a
// tester reads its working copy and passes; the retro rates the plan; and the merger's step is the
// merge on GitHub and GitHub's envelope on the stream. The repository answers a pull request's
// merge state as GitHub answers a clean one (pullAnswers).
//
// A failure prints what the rig saw (diagnose): the tasks as the store holds them, the starts, the
// directories each task was told and each adoption made, the commits, every launch with its pod,
// the pull requests, and the end of the daemon's log.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// tasksMainLine is the one line of x.txt that main holds before any task works.
const tasksMainLine = "the line main holds\n"

// tasksRig is one walk of an owner's plan of several tasks: the owner's rig booted under the
// Kubernetes runtime's fake, the repository behind its GitHub, and what the walk saw.
type tasksRig struct {
	*ownerStepsRig
	repo *githubtest.GitRepo
	// githubURL is the fake GitHub the daemon and the rig's agents call (serveGitHub).
	githubURL string
	// root is the pod's disk: the pod's path p is filepath.Join(root, p).
	root string
	// git runs every git command of the pod and of the repository, under an environment of the
	// test's own (fixturegit.Isolated).
	git fixturegit.Runner
	pod *tasksPod
	// conflicting has tasks a and c each change the one line of x.txt main holds.
	conflicting bool

	// githubMu guards what serveGitHub writes: merged and unserved.
	githubMu sync.Mutex
	// merged is the merge commit of each pull request the walk merged, by number.
	merged map[int]string
	// unserved is each request the fake GitHub answered 404 for no route of its own.
	unserved []string

	// What the walk saw.
	// queue holds the prompts nextPrompt took while waiting for others (takeStarts).
	queue []takenPrompt
	// prompts is a line for each prompt an agent was given, in order.
	prompts []string
	// told is the working copy the first step of each task named: its branch and its directory.
	told map[string]toldCopy
	// firstRunning is, for each task, the state of every task at the first moment the walk saw
	// it running or done (observe).
	firstRunning map[string]map[string]record.TaskState
	// together is the state of every task once the first steps of a and b were both taken.
	together map[string]record.TaskState
	// conflictsAtStart is each need of a task that GitHub refused to join, as the store held it
	// when the task's first step was given.
	conflictsAtStart map[string][]string
	// lasts is the last commit each task's implementer pushed, by task.
	lasts map[string]string
	// repair is the text of the first step of d where it told its agent to repair the join, ""
	// where it told none.
	repair string
	// joinRepaired is the head of d's join branch once d's implementer pushed its work.
	joinRepaired string
	// tested is each file of the working copy the tester of e read, by path.
	tested map[string]string
	// retroBy is the claim the retro's task went to, whose completion of it, with a rating of the
	// plan, the daemon took (retroOf); "" before the retro.
	retroBy claim.Token
	// done is whether the issue reached done.
	done bool
}

// toldCopy is the working copy a task's text names: its branch and its directory in the pod.
type toldCopy struct {
	branch, dir string
}

// takenPrompt is a prompt an agent was given, with that agent.
type takenPrompt struct {
	agent  *stepClaimant
	prompt shimwire.Prompt
}

// exampleNeeds is the spec's example plan (dispatch://INFRA-3570/spec) by its needs: c needs b,
// d needs a and c, e needs d.
var exampleNeeds = map[string][]string{"a": nil, "b": nil, "c": {"b"}, "d": {"a", "c"}, "e": {"d"}}

// exampleSteps is the steps of each task of the example plan.
var exampleSteps = map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "implementer:cd reviewer:r",
	"d": "implementer:cd reviewer:r", "e": "tester"}

// newTasksRig readies the owner's rig over a repository whose main holds x.txt with one line,
// boots its daemon under the Kubernetes runtime's fake (boot) and registers its architect, the
// issue's owner. conflicting has the implementers of a and c each change that line.
func newTasksRig(t *testing.T, conflicting bool) *tasksRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	// Boot reads runtime.kubernetes' kubeconfig whatever runtime it is given (readSandbox), so the
	// rig names an API address, which nothing dials: the runtime the boot is given is the rig's
	// own (tasksPod), as the pause rig's is.
	proof.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	root := t.TempDir()
	r := &tasksRig{repo: githubtest.GitRepository(t, "acme", "widgets", "main"), root: root,
		git: fixturegit.Isolated(t, filepath.Join(root, "home")), conflicting: conflicting,
		merged: map[int]string{}, told: map[string]toldCopy{}, firstRunning: map[string]map[string]record.TaskState{},
		conflictsAtStart: map[string][]string{}, lasts: map[string]string{}, tested: map[string]string{}}
	r.repo.Commit(t, "main", map[string]string{"x.txt": tasksMainLine}, "x.txt holds one line")
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: r.serveGitHub})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	// Registered before the boot, so it runs after the daemon's stop and reads all it did.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what the tasks rig saw:\n%s", r.diagnose())
		}
	})
	r.boot()
	r.registerArchitects()
	r.worker(claim.RoleArchitect).turnsAtArrival.Store(true)
	return r
}

// boot starts the whole daemon on the store as it stands, as the step records' rig boots it
// (stepRecordsRig.boot), over tasksPod and the rig's GitHub. The machines read the wall clock: the
// pod's start gate (supervise.PodStarts, which a Kubernetes daemon runs) ends a role's session load
// on a timer of that clock, and the next role of the pod starts only then. The outbox sweeps its
// lanes every second, as the idle rig's does.
func (r *tasksRig) boot() {
	r.t.Helper()
	if r.logs == nil {
		r.logs, r.readClock = &syncBuffer{}, newSwitchClock(supervise.RealClock{})
	}
	r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}}
	r.pod.InPod = true
	r.rt, r.built = r.pod.Runtime, &built{}
	o := fakeRuntime(r.pod, r.built)
	o.clock = nil
	o.outboxSweep = time.Second
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.githubURL
	o.taskConfirmedApplied = r.confirmations.add
	o.totalsClock = r.readClock
	logger := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, o, logger)
}

// examplePlan is the plan.md of the spec's example, each task's needs as references to the
// blocks of the issue's own plan.md, each task's text naming the file its work writes.
func (r *tasksRig) examplePlan() string {
	var text strings.Builder
	for _, task := range []string{"a", "b", "c", "d", "e"} {
		needs := ""
		if refs := exampleNeeds[task]; len(refs) > 0 {
			named := make([]string, len(refs))
			for i, need := range refs {
				named[i] = "dispatch://" + r.key + "/artifact/plan-md#b-" + need
			}
			needs = ` needs="` + strings.Join(named, " ") + `"`
		}
		fmt.Fprintf(&text, ":::plan_task{#%s%s steps=%q}\nWrite %s.txt, the work of task %s.\n:::\n\n", task, needs, exampleSteps[task], task, task)
	}
	return text.String()
}

// giveExamplePlan writes the example plan as the issue's plan.md and has its architect give
// version 1 of it, which the daemon must take.
func (r *tasksRig) giveExamplePlan() {
	r.t.Helper()
	artifact := r.document("plan.md", r.examplePlan())
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's example plan = %d %s, want 200", r.key, status, body)
	}
}

// issueRepo is the repository the issue's record names.
func (r *tasksRig) issueRepo() ghrepo.Repository { return ghrepo.MustParse(liveRepo) }

// issueDir is the directory of the issue's own working copy in its pod.
func (r *tasksRig) issueDir() string {
	r.t.Helper()
	dir, err := sandbox.WorkspaceDir(r.issueRepo(), r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}

// taskDir is the directory of the working copy of the task of branch in the issue's pod.
func (r *tasksRig) taskDir(branch string) string {
	r.t.Helper()
	dir, err := workspace.TaskDir(r.issueDir(), branch)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}

// local is the pod's directory dir on the rig's disk.
func (r *tasksRig) local(dir string) string { return filepath.Join(r.root, dir) }

// tasksPod is the fake runtime grown the issue's pod and the working copies its shims make (the
// rig's header says how).
type tasksPod struct {
	*fake.Runtime
	rig *tasksRig
	// mu is the clone's lock: every git command in the pod, and every record below, holds it.
	mu sync.Mutex
	// pods is the pod of each Sandbox, by the Sandbox's name.
	pods map[string]string
	// creates is each pod the runtime created, `<sandbox> <pod>`, in order.
	creates []string
	// launches is each launch, its claim, method and pod, in order.
	launches []podLaunch
	// copies is each task's working copy an adoption made, by its branch.
	copies map[string]podCopy
	// adoptions is each adoption, `<claim> <branch> -> <dir>` or its error, in order.
	adoptions []string
}

// podLaunch is one launch into a pod.
type podLaunch struct {
	claim  claim.Token
	method string
	pod    string
}

// podCopy is a task's working copy in the pod: its directory, and the commit it started at.
type podCopy struct {
	dir, start string
}

// Spawn records the launch (the embedded fake) and puts it in its issue's pod (launch).
func (p *tasksPod) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if _, err := p.Runtime.Spawn(ctx, spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.launch("Spawn", spec)
}

// Resume records the launch (the embedded fake) and puts it in its issue's pod (launch).
func (p *tasksPod) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if _, err := p.Runtime.Resume(ctx, prev, spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.launch("Resume", spec)
}

// launch answers a process of spec in the pod of its issue's Sandbox, which the issue's first
// launch creates, provisioning the issue's clone and working copy on the pod's disk.
func (p *tasksPod) launch(method string, spec runtime.SpawnSpec) (runtime.Locator, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := "sandbox-" + strings.ToLower(spec.Issue)
	pod, ok := p.pods[name]
	if !ok {
		pod = fmt.Sprintf("pod-%d-%s", len(p.pods)+1, strings.ToLower(spec.Issue))
		if err := p.provision(spec); err != nil {
			return runtime.Locator{}, fmt.Errorf("provision the pod of %s: %w", spec.Issue, err)
		}
		p.pods[name] = pod
		p.creates = append(p.creates, name+" "+pod)
		p.ScriptIssuePod(spec.Issue, pod)
	}
	p.launches = append(p.launches, podLaunch{claim: spec.Claim, method: method, pod: pod})
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(pod, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: name, PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}}, nil
}

// provision makes the issue's clone of the repository and the issue's working copy on its own
// branch, at main, as the pod's init container does before the issue's branch is on GitHub. The
// caller holds mu.
func (p *tasksPod) provision(spec runtime.SpawnSpec) error {
	located, err := workspace.Location(sandbox.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return err
	}
	clone := p.rig.local(located.Clone)
	if err := os.MkdirAll(filepath.Dir(clone), 0o755); err != nil {
		return err
	}
	if _, err := p.gitLocked(filepath.Dir(clone), "clone", "--quiet", "--no-checkout", p.rig.repo.Dir(), clone); err != nil {
		return err
	}
	_, err = p.gitLocked(clone, "worktree", "add", "--quiet", "-B", claim.IssueBranch(spec.Issue), p.rig.local(located.Dir), "origin/main")
	return err
}

// AdoptWorkingCopy records the adoption (the embedded fake) and makes the working copy it names
// where it is not there yet (adoptionDir).
func (p *tasksPod) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) error {
	if err := p.Runtime.AdoptWorkingCopy(ctx, loc, id, branch); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	dir, err := p.adoptionDir(loc.Claim, branch)
	if err != nil {
		p.adoptions = append(p.adoptions, fmt.Sprintf("%s %q -> error: %v", loc.Claim, branch, err))
		return err
	}
	p.adoptions = append(p.adoptions, fmt.Sprintf("%s %q -> %s", loc.Claim, branch, dir))
	return nil
}

// adoptionDir is the working copy the adoption of branch by claim's process runs in, as the
// shim's adoption names it (shim.adoptionDir): the process's own workspace for no branch and for
// the issue's own, the reviewer's own clone for the reviewer, and otherwise the task's working
// copy beside the issue's, made here from the branch as GitHub holds it where it is not there
// yet. The caller holds mu.
func (p *tasksPod) adoptionDir(token claim.Token, branch string) (string, error) {
	var spec runtime.SpawnSpec
	for _, call := range p.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			spec = call.Spec
		}
	}
	if spec.Claim == "" {
		return "", fmt.Errorf("no launch of %s", token)
	}
	issueDir, err := sandbox.WorkspaceDir(spec.Repository, spec.Issue)
	if err != nil {
		return "", err
	}
	if branch == "" || branch == claim.IssueBranch(spec.Issue) {
		if spec.Role == claim.RoleReviewer {
			return workspace.ReviewLocation(sandbox.TreeRoot, spec.Repository, spec.Issue)
		}
		return issueDir, nil
	}
	dir, err := workspace.TaskDir(issueDir, branch)
	if err != nil {
		return "", err
	}
	if _, made := p.copies[branch]; made {
		return dir, nil
	}
	located, err := workspace.Location(sandbox.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return "", err
	}
	clone := p.rig.local(located.Clone)
	if _, err := p.gitLocked(clone, "fetch", "--quiet", "origin"); err != nil {
		return "", err
	}
	if _, err := p.gitLocked(clone, "worktree", "add", "--quiet", "-B", branch, p.rig.local(dir), "origin/"+branch); err != nil {
		return "", err
	}
	start, err := p.gitLocked(p.rig.local(dir), "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	p.copies[branch] = podCopy{dir: dir, start: start}
	return dir, nil
}

// gitLocked runs git with args in dir, the caller holding mu, and answers its output trimmed, or
// an error naming the command and what it printed.
func (p *tasksPod) gitLocked(dir string, args ...string) (string, error) {
	out, err := p.rig.git.Try(dir, append([]string{"git"}, args...)...)
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(out), nil
}

// inPod runs git with args in the pod's directory dir under the clone's lock, failing the test
// on an error.
func (r *tasksRig) inPod(dir string, args ...string) string {
	r.t.Helper()
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	out, err := r.pod.gitLocked(r.local(dir), args...)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

// copyOf is the working copy an adoption made for branch, and whether one did.
func (r *tasksRig) copyOf(branch string) (podCopy, bool) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	made, ok := r.pod.copies[branch]
	return made, ok
}

// podLaunches is every launch so far, and every pod the runtime created.
func (r *tasksRig) podLaunches() ([]podLaunch, []string) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	return slices.Clone(r.pod.launches), slices.Clone(r.pod.creates)
}

// serveGitHub is GitHub's API as the daemon and the rig's agents call it: the repository's own
// routes (githubtest.GitRepo), a pull request answered with its merge state (pullAnswers), the
// person of the reviews with write access, no review of the reviewer's own, and a GraphQL root
// that knows no pull request, as the step records' GitHub answers them. Every other request is
// a 404, noted for diagnose.
func (r *tasksRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	rest, ofRepo := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo)
	pull := strings.TrimPrefix(rest, "/pulls/")
	_, numbered := strconv.Atoi(pull)
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/graphql":
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
	case req.Method == http.MethodGet && ofRepo && rest == "/collaborators/"+stepRecordsPerson+"/permission":
		_, _ = io.WriteString(w, `{"permission":"write","user":{"login":"`+stepRecordsPerson+`"}}`)
	case req.Method == http.MethodGet && ofRepo && strings.HasPrefix(rest, "/pulls/") && strings.HasSuffix(rest, "/reviews"):
		_, _ = io.WriteString(w, `[]`)
	case req.Method == http.MethodGet && ofRepo && (rest == "/pulls" || (strings.HasPrefix(rest, "/pulls/") && numbered == nil)):
		r.pullAnswers(w, req)
	case r.repo.Handler(w, req):
	default:
		r.githubMu.Lock()
		r.unserved = append(r.unserved, req.Method+" "+req.URL.String())
		r.githubMu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

// pullAnswers is the repository's answer to a read of pull requests, each with its merge state
// as GitHub answers it: an open one mergeable and clean, and one the walk merged closed, merged,
// with its merge commit and its merge state unknown.
func (r *tasksRig) pullAnswers(w http.ResponseWriter, req *http.Request) {
	recorded := httptest.NewRecorder()
	r.repo.Handler(recorded, req)
	if recorded.Code != http.StatusOK {
		w.WriteHeader(recorded.Code)
		_, _ = w.Write(recorded.Body.Bytes())
		return
	}
	var answer any
	if err := json.Unmarshal(recorded.Body.Bytes(), &answer); err != nil {
		r.t.Errorf("decode the repository's pull requests %s: %v", recorded.Body, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	pulls, listed := answer.([]any)
	if !listed {
		pulls = []any{answer}
	}
	r.githubMu.Lock()
	for _, each := range pulls {
		pull, ok := each.(map[string]any)
		if !ok {
			continue
		}
		number, _ := pull["number"].(float64)
		if merge, ok := r.merged[int(number)]; ok {
			pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = true, time.Now().UTC().Format(time.RFC3339), merge
			pull["mergeable"], pull["mergeable_state"] = nil, "unknown"
			continue
		}
		if pull["state"] == "open" {
			pull["mergeable"], pull["mergeable_state"] = true, "clean"
		}
	}
	r.githubMu.Unlock()
	body, err := json.Marshal(answer)
	if err != nil {
		r.t.Errorf("encode the pull requests: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// hub sends one request to the fake GitHub as the agent of task, its bearer naming it, requires
// want, and decodes the answer into into when it is not nil.
func (r *tasksRig) hub(task, method, path string, body any, want int, into any) {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(method, r.githubURL+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+task)
	request.Header.Set("Content-Type", "application/json")
	status, answer := r.send(request)
	if status != want {
		r.t.Fatalf("%s %s as the agent of %s = %d %s, want %d", method, path, task, status, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			r.t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
}

// openPullOf is the number of the pull request open on branch, 0 for none.
func (r *tasksRig) openPullOf(branch string) int {
	for _, pull := range r.repo.PullRequests() {
		if pull.Head == branch && pull.State == "open" {
			return pull.Number
		}
	}
	return 0
}

// ancestor is whether commit is an ancestor of, or is, of, in the repository.
func (r *tasksRig) ancestor(commit, of string) bool {
	r.t.Helper()
	out, err := r.git.Try(r.repo.Dir(), "git", "merge-base", "--is-ancestor", commit, of)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false
	}
	r.t.Fatalf("git merge-base --is-ancestor %s %s: %v: %s", commit, of, err, out)
	return false
}

// fileAt is the content of path at rev in the repository.
func (r *tasksRig) fileAt(rev, path string) string {
	r.t.Helper()
	return r.git.Raw(r.repo.Dir(), "git", "show", rev+":"+path)
}

// taskStep is what a prompt tells its agent, as the walk reads it.
type taskStep struct {
	text  string
	task  string
	phase string
	place int
	// branch and dir are the working copy its line names.
	branch, dir string
}

var (
	workingCopyLinePattern = regexp.MustCompile(`(?m)^Working copy: branch (\S+?)(?:, directory (\S+?))?\.$`)
	phaseLinePattern       = regexp.MustCompile(`Issue: \S+\. Phase: (\w+)\.`)
	taskLinePattern        = regexp.MustCompile(` Task: ([a-z0-9-]+)\.`)
	stepLinePattern        = regexp.MustCompile(` Step (\d+) of \d+: `)
	pullBasePattern        = regexp.MustCompile(`Open the pull request of this task against (\S+?): gh pr create --base`)
	joinRepairPattern      = regexp.MustCompile(` new (\S+)@origin ((?:\S+@origin )+)-m "([^"]+)"`)
)

// taskStepOf reads prompt as a step of a task; ok is false for a prompt that names no working copy,
// no phase or no task.
func taskStepOf(prompt shimwire.Prompt) (taskStep, bool) {
	step := taskStep{text: prompt.Message}
	copyLine := workingCopyLinePattern.FindStringSubmatch(prompt.Message)
	phaseLine := phaseLinePattern.FindStringSubmatch(prompt.Message)
	taskLine := taskLinePattern.FindStringSubmatch(prompt.Message)
	if copyLine == nil || phaseLine == nil || taskLine == nil {
		return step, false
	}
	step.branch, step.dir, step.phase, step.task = copyLine[1], copyLine[2], phaseLine[1], taskLine[1]
	if place := stepLinePattern.FindStringSubmatch(prompt.Message); place != nil {
		step.place, _ = strconv.Atoi(place[1])
	}
	return step, true
}

// attach makes an agent of each claim the daemon launched that the rig plays none of yet
// (agentOf).
func (r *tasksRig) attach() {
	r.t.Helper()
	for _, call := range r.rt.Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		c, ok := r.claims[call.Spec.Claim]
		if !ok {
			r.agentOf(call.Spec)
			continue
		}
		if c.bootToken != call.Spec.BootToken {
			r.t.Fatalf("the daemon launched %s again (%s at generation %d) after the rig met its agent", call.Spec.Claim, call.Method, call.Spec.Generation)
		}
	}
}

// agentOf is the agent of spec's launch as its pane reaches the daemon, as workerOf makes a
// role's: the shim connected with the launch's boot token, the session registered under a name
// of the claim's agent, and the agent ready at the launch's generation. Its pane begins the turn of
// a prompt that arrives while it is in no turn at once (stepClaimant.turnsAtArrival), which the
// walk then takes (take).
func (r *tasksRig) agentOf(spec runtime.SpawnSpec) *stepClaimant {
	t := r.t
	t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	_, name, _ := spec.Claim.Cut()
	c := &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: spec.Issue, tree: r.key, role: spec.Role,
		session: "ses_" + string(name) + "_" + randomSuffix(t)[:6], model: stepRecordsModel, setModel: stepRecordsModel,
		bootToken: spec.BootToken, sh: dialCountingShim(t, address, spec.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.turnsAtArrival.Store(true)
	c.secret = c.register(spec.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(spec.Generation)
	r.claims[spec.Claim] = c
	return c
}

// nextPrompt waits for the next prompt any agent of the issue is given, meeting each launch on
// the way (attach), and answers it with its agent: a prompt held back first (queue), then the
// agents in token order. It observes the tasks at the prompt (observe).
func (r *tasksRig) nextPrompt(what string) (*stepClaimant, shimwire.Prompt) {
	r.t.Helper()
	if len(r.queue) > 0 {
		next := r.queue[0]
		r.queue = r.queue[1:]
		return next.agent, next.prompt
	}
	var got takenPrompt
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		r.attach()
		r.observe()
		tokens := make([]claim.Token, 0, len(r.claims))
		for token := range r.claims {
			tokens = append(tokens, token)
		}
		slices.Sort(tokens)
		for _, token := range tokens {
			select {
			case prompt := <-r.claims[token].prompts:
				got = takenPrompt{agent: r.claims[token], prompt: prompt}
				return true
			default:
			}
		}
		return false
	}) {
		r.t.Fatalf("no agent of %s was given %s within %s", r.key, what, stepRecordsWait)
	}
	first, _, _ := strings.Cut(got.prompt.Message, "\n")
	step, _ := taskStepOf(got.prompt)
	r.prompts = append(r.prompts, fmt.Sprintf("%s: task %s, %s step %d (%s)", got.agent.token, step.task, step.phase, step.place, first))
	r.observe()
	return got.agent, got.prompt
}

// taskStates is the state of each task of the issue's plan as the store holds it now.
func (r *tasksRig) taskStates() map[string]record.TaskState {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, state from plan_tasks where issue = $1
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key)
	if err != nil {
		r.t.Fatalf("read the tasks of %s: %v", r.key, err)
	}
	defer rows.Close()
	states := map[string]record.TaskState{}
	for rows.Next() {
		var task, state string
		if err := rows.Scan(&task, &state); err != nil {
			r.t.Fatal(err)
		}
		states[task] = record.TaskState(state)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return states
}

// joinConflicts is each need of task that GitHub refused to join, as the store holds it now.
func (r *tasksRig) joinConflicts(task string) []string {
	r.t.Helper()
	var conflicts []string
	if err := r.st.Pool().QueryRow(context.Background(), `select join_conflicts from plan_tasks where issue = $1 and task = $2
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).Scan(&conflicts); err != nil {
		r.t.Fatalf("read the join conflicts of task %s of %s: %v", task, r.key, err)
	}
	return conflicts
}

// observe keeps, for each task the store holds running or done for the first time, the state
// of every task at that moment (firstRunning).
func (r *tasksRig) observe() {
	r.t.Helper()
	states := r.taskStates()
	for task, state := range states {
		if _, seen := r.firstRunning[task]; !seen && (state == record.TaskRunning || state == record.TaskDone) {
			r.firstRunning[task] = states
		}
	}
}

// take is c's turn on prompt, which tells step: the turn the pane began as the prompt arrived
// (stepClaimant.turnsAtArrival), once the daemon holds it (awaitTurn), or else one it starts now, as
// take does. It keeps the working copy a task's first step names (told) and the needs GitHub
// refused to join for it then (conflictsAtStart).
func (r *tasksRig) take(c *stepClaimant, prompt shimwire.Prompt, step taskStep) {
	r.t.Helper()
	if before, begun := c.begunAt(prompt); begun {
		c.awaitTurn(prompt, before)
	} else {
		c.answer()
		c.startTurn(prompt)
	}
	if step.place == 1 && step.phase != string(phase.Retro) && step.phase != string(phase.Merging) {
		if _, ok := r.told[step.task]; !ok {
			r.told[step.task] = toldCopy{branch: step.branch, dir: step.dir}
			r.conflictsAtStart[step.task] = r.joinConflicts(step.task)
		}
	}
}

// passOver is c's agent taking prompt, which tells no step of a task, in a turn that ends at
// once, as an agent that has nothing to do for it: the turn the pane began as the prompt arrived,
// or else one it starts now.
func (r *tasksRig) passOver(c *stepClaimant, prompt shimwire.Prompt) {
	r.t.Helper()
	if _, begun := c.begunAt(prompt); !begun {
		c.answer()
		c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	}
	c.waitState(supervise.StateWorking)
	c.endTurn()
}

// takeStarts takes the first steps of tasks, each given to its own agent, holding back every
// other prompt given meanwhile (queue), and keeps the state of every task once all are taken
// (together).
func (r *tasksRig) takeStarts(tasks ...string) map[string]takenPrompt {
	r.t.Helper()
	taken := map[string]takenPrompt{}
	var held []takenPrompt
	for len(taken) < len(tasks) {
		c, prompt := r.nextPrompt("the first steps of tasks " + strings.Join(tasks, ", "))
		step, ok := taskStepOf(prompt)
		if _, dup := taken[step.task]; !ok || step.place != 1 || !slices.Contains(tasks, step.task) || dup {
			held = append(held, takenPrompt{agent: c, prompt: prompt})
			continue
		}
		taken[step.task] = takenPrompt{agent: c, prompt: prompt}
	}
	r.queue = append(held, r.queue...)
	for _, task := range tasks {
		step, _ := taskStepOf(taken[task].prompt)
		r.take(taken[task].agent, taken[task].prompt, step)
	}
	r.together = r.taskStates()
	return taken
}

// walk runs the example plan to its merge: it takes the first steps of a and b together, works
// a's and then b's, and then works each step the daemon gives, in the order given, until the
// issue is done.
func (r *tasksRig) walk() {
	r.t.Helper()
	r.giveExamplePlan()
	r.openGate(phase.Implementing)
	r.walkFromGate()
}

// walkFromGate is walk from the moment the gate opened.
func (r *tasksRig) walkFromGate() {
	r.t.Helper()
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.implement(starts[task].agent, step)
	}
	for !r.done {
		c, prompt := r.nextPrompt("the next step of " + r.key)
		step, ok := taskStepOf(prompt)
		if !ok {
			r.passOver(c, prompt)
			continue
		}
		r.take(c, prompt, step)
		switch phase.Phase(step.phase) {
		case phase.Implementing:
			r.implement(c, step)
		case phase.Reviewing:
			r.review(c, step)
		case phase.Testing:
			r.test(c, step)
		case phase.Retro:
			r.retroOf(c, step)
		case phase.Merging:
			r.mergeOf(step)
		default:
			r.t.Fatalf("%s was given task %s in %s, a phase the example plan runs no step in: %q", c.token, step.task, step.phase, step.text)
		}
	}
}

// workOf is the files the implementer of task writes: <task>.txt, and, for a and c of a
// conflicting walk, x.txt with its one line changed.
func (r *tasksRig) workOf(task string) map[string]string {
	files := map[string]string{task + ".txt": "the work of task " + task + "\n"}
	if r.conflicting && (task == "a" || task == "c") {
		files["x.txt"] = "the line task " + task + " wrote\n"
	}
	return files
}

// implement is the implementer of step's task: in the directory its task names, which must be the
// working copy of its branch, it brings that branch up to origin, repairs the join its task names
// (repairJoin), commits the task's work, pushes the branch, opens its pull request against the
// base its task names, writes its handoff record and completes.
func (r *tasksRig) implement(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	at := r.local(step.dir)
	on, err := r.git.Try(at, "git", "rev-parse", "--abbrev-ref", "HEAD")
	if step.dir == "" || err != nil || strings.TrimSpace(on) != step.branch {
		t.Fatalf("the implementer of task %s is told the directory %q on %s, which holds no working copy of that branch in the issue's pod (git answered %q, %v)",
			step.task, step.dir, step.branch, strings.TrimSpace(on), err)
	}
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	if _, err := r.git.Try(at, "git", "merge-base", "--is-ancestor", "HEAD", "origin/"+step.branch); err == nil {
		r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	}
	if step.task == "d" && step.place == 1 {
		r.repairJoin(step)
	}
	for path, content := range r.workOf(step.task) {
		if err := os.WriteFile(filepath.Join(at, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the work of task "+step.task)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	last := r.inPod(step.dir, "rev-parse", "HEAD")
	if head := r.repo.Head(t, step.branch); head != last {
		t.Fatalf("GitHub holds %s at %s after the implementer of task %s pushed %s from %s", step.branch, head, step.task, last, step.dir)
	}
	r.lasts[step.task] = last
	if step.task == "d" && r.conflicting {
		r.joinRepaired = r.repo.Head(t, step.branch+claim.JoinBranchSuffix)
	}
	if r.openPullOf(step.branch) == 0 {
		base := "main"
		if named := pullBasePattern.FindStringSubmatch(step.text); named != nil {
			base = named[1]
		}
		r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"title": r.key + ": " + step.task,
			"head": step.branch, "base": base, "body": "Dispatch: " + r.key}, http.StatusCreated, nil)
	}
	req := api.HandoffCompleteRequest{Summary: "implemented task " + step.task, Commit: last}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "implement")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the completion of the implementer of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

// repairJoin is the repair of the join that the first step of d is told, where it is told one
// (joinToRepair): in d's working copy, a merge of the join branch at its head on GitHub with the
// head of each need GitHub could not join, x.txt holding the line of each, pushed to the join
// branch; d's own work then starts from it on d's branch. It keeps the text that told it (repair).
func (r *tasksRig) repairJoin(step taskStep) {
	t := r.t
	t.Helper()
	told := joinRepairPattern.FindStringSubmatch(step.text)
	if told == nil {
		return
	}
	r.repair = step.text
	join, heads, message := told[1], strings.Fields(told[2]), told[3]
	r.inPod(step.dir, "checkout", "--quiet", "--detach", "origin/"+join)
	merge := []string{"merge", "--quiet", "--no-ff", "--no-commit"}
	for _, head := range heads {
		merge = append(merge, "origin/"+strings.TrimSuffix(head, "@origin"))
	}
	// The merge stops at the conflict, which is what the repair is for.
	r.pod.mu.Lock()
	_, _ = r.pod.gitLocked(r.local(step.dir), merge...)
	r.pod.mu.Unlock()
	lines := ""
	for _, task := range []string{"a", "c"} {
		lines += "the line task " + task + " wrote\n"
	}
	if err := os.WriteFile(filepath.Join(r.local(step.dir), "x.txt"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", message)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+join)
	r.inPod(step.dir, "checkout", "--quiet", "-B", step.branch, "HEAD")
}

// review is the reviewer of step's task: a person approves the head of the task's pull request
// on the stream, and the reviewer writes its handoff record and completes at that head.
func (r *tasksRig) review(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the reviewer of task %s is given its review with no pull request open on %s", step.task, step.branch)
	}
	head := r.repo.Head(t, step.branch)
	r.waitProcessed(r.personReviews(number, "APPROVED", head))
	req := api.HandoffCompleteRequest{Summary: "approved task " + step.task, Commit: head}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "review")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the completion of the reviewer of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

// personReviews publishes a person with write access submitting state on pull request number at
// head, as Envoy relays GitHub's review (stepRecordsRig.publishReviewBy), and answers its event.
func (r *tasksRig) personReviews(number int, state, head string) string {
	r.t.Helper()
	r.reviews++
	payload, err := json.Marshal(map[string]string{
		"action": "submitted", "kind": "review", "repo": liveRepo, "number": strconv.Itoa(number), "state": state,
		"commit_id": head, "head_sha": head, "author": stepRecordsPerson, "body": "round " + strconv.Itoa(r.reviews),
		"review_id": strconv.Itoa(number*1000 + r.reviews), "submitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d.review", r.subjectRepo(), number)
	return r.publish(subject, "github", fmt.Sprintf("review-%d-%d", number, r.reviews), string(payload))
}

// test is the tester of step's task: it reads every file of the working copy its task names
// (tested), writes its handoff record and passes.
func (r *tasksRig) test(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	at := r.local(step.dir)
	for _, path := range strings.Fields(r.inPod(step.dir, "ls-files")) {
		content, err := os.ReadFile(filepath.Join(at, path))
		if err != nil {
			t.Fatalf("the tester of task %s reads %s in %s: %v", step.task, path, step.dir, err)
		}
		r.tested[path] = string(content)
	}
	req := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass"}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "test")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the tester's completion of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

// retroOf is the retro of the task that merges, rating the plan at the head of its branch, by c,
// the agent the retro's task went to, which it keeps (retroBy) once the daemon took the completion.
func (r *tasksRig) retroOf(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	req := r.retroCompletion(&record.PlanRating{Rating: 4, Reason: "The plan fit the work."})
	req.Commit = r.repo.Head(t, step.branch)
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the retro of task %s by %s = %d %s, want 200", step.task, c.token, status, body)
	}
	r.retroBy = c.token
	c.endTurn()
}

// mergeOf is the merge of the pull request of step's task, the task that merges: GitHub merges it
// into main, closes it, and Envoy relays its merge; the issue then reaches done.
func (r *tasksRig) mergeOf(step taskStep) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the merger of task %s is given its merge with no pull request open on %s", step.task, step.branch)
	}
	head := r.repo.Head(t, step.branch)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": step.branch,
		"commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, step.branch)}, http.StatusCreated, &merge)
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
	r.publish(fmt.Sprintf("notifications.github.%s.pr.%d", r.subjectRepo(), number), "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
	r.waitPhase(phase.Done)
	r.done = true
}

// diagnose is what the rig saw, for a failure: the tasks as the store holds them, the order the
// walk saw each task first run in, what each task's first step was told, the working copies the
// pod's adoptions made, the commits each implementer pushed, every launch with its pod and every
// pod created, the pull requests, the requests GitHub had no route for, every prompt, and the
// last of the daemon's log.
func (r *tasksRig) diagnose() string {
	var out strings.Builder
	if r.st != nil {
		rows, err := r.st.Pool().Query(context.Background(), `select task, state, branch, needs, join_conflicts, step_wait from plan_tasks
			where issue = $1 order by generation, task`, r.key)
		if err == nil {
			for rows.Next() {
				var task, state, branch, wait string
				var needs, conflicts []string
				if rows.Scan(&task, &state, &branch, &needs, &conflicts, &wait) == nil {
					fmt.Fprintf(&out, "task %s: %s on %q, needs %v, join conflicts %v, step wait %q\n", task, state, branch, needs, conflicts, wait)
				}
			}
			rows.Close()
		} else {
			fmt.Fprintf(&out, "the tasks could not be read: %v\n", err)
		}
	}
	fmt.Fprintf(&out, "the states when each task first ran: %v\nthe states once a and b were both taken: %v\n", r.firstRunning, r.together)
	fmt.Fprintf(&out, "the working copies the first steps were told: %v\nthe join conflicts at each start: %v\n", r.told, r.conflictsAtStart)
	fmt.Fprintf(&out, "the last commit of each task: %v\nthe head of d's join branch after d's work: %q\nthe files e's tester read: %v\n", r.lasts, r.joinRepaired, r.tested)
	if r.pod != nil {
		r.pod.mu.Lock()
		fmt.Fprintf(&out, "the working copies the adoptions made: %v\nthe adoptions: %s\nthe pods created: %v\nthe launches:\n",
			r.pod.copies, strings.Join(r.pod.adoptions, "; "), r.pod.creates)
		for _, launch := range r.pod.launches {
			fmt.Fprintf(&out, "  %s %s in %s\n", launch.method, launch.claim, launch.pod)
		}
		r.pod.mu.Unlock()
	}
	for _, pull := range r.repo.PullRequests() {
		fmt.Fprintf(&out, "pull request #%d: %s into %s, %s, opened with %q\n", pull.Number, pull.Head, pull.Base, pull.State, pull.OpenedWith)
	}
	r.githubMu.Lock()
	fmt.Fprintf(&out, "the requests GitHub had no route for: %v\n", r.unserved)
	r.githubMu.Unlock()
	fmt.Fprintf(&out, "the prompts:\n  %s\n", strings.Join(r.prompts, "\n  "))
	if r.logs != nil {
		lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
		if len(lines) > 120 {
			lines = lines[len(lines)-120:]
		}
		fmt.Fprintf(&out, "the daemon's log, its last %d lines:\n%s\n", len(lines), strings.Join(lines, "\n"))
	}
	return out.String()
}
