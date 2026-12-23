// The rig of the whole-daemon tests of an owner's plan of several tasks (tasks_test.go and the
// tests of tasks_*_test.go): the owner's rig (ownerStepsRig, owner_steps_rig_test.go), with its
// issue at admitted and its architect the owner, booted under `runtime: kubernetes` over a runtime
// of its own (tasksPod), with a real git repository behind the fake GitHub (githubtest.GitRepo).
// The architect gives a plan through register_plan (giveTasksPlan's registerPlan) and opens the
// gate (openGate), and the rig then plays every agent the daemon launches (agentOf), each over the
// worker stream as the step records' rig plays one (stepClaimant), whatever its name:
// `implementer-2` and a key's agent as much as a role's own, and the owner's own pane at a step of
// a task it is given, such as the retro of a task with no implementation step
// (stepClaimant.walksSteps). Each agent the rig plays is launched once, and once more for each
// time the daemon starts a reviewer's process again on its session at a new head
// (reviewerRestart): that agent goes on in its session in the new launch's pane, and every other
// launch again of an agent the rig plays fails the walk (attach). The rig of an issue the release
// before left mid-walk (tasks_release_rig_test.go) is this rig over a store that release wrote. A
// restart (restartAttestation, tasks_attestation_test.go) stops the daemon and boots it again on the
// same store, the pod and each pane outliving it, as a deployment's restart leaves them.
//
// tasksPod is the fake runtime grown the issue's pod: every launch of an issue goes into the pod
// of that issue's Sandbox, which the first launch creates, as the Sandbox runtime finds an issue's
// Sandbox by its name (issueSandboxName), and each create is logged (creates). Each issue's pod
// has a separate directory under root: local maps that issue's pod paths onto its simulated disk.
// The pod's creation makes the issue's clone of the GitHub repository and the issue's working copy
// (sandbox.WorkspaceDir) on the issue's branch, as the pod's init container does; each agent whose
// turn starts on a step whose task offers `legion working-copy --branch <task branch>` runs it
// (startChange, runWorkingCopy), which makes that task's working copy beside the issue's
// (workspace.TaskDir), from the branch as GitHub holds it, as that command does, and logs the
// commit it started at (copies). Every git command in the pod
// takes the clone's one lock, as the pod's CloneLock does. The pod's disk holds the session file of
// each agent (keepSessionFile), and a Resume of a session whose file is not there is refused as the
// pod's launcher refuses a session no store holds (Resume).
//
// Each fact of GitHub reaches the daemon through its own reads and its own intake, never through a
// write to its store. An implementer commits in the directory its task's working copy line names,
// pushes its branch to the repository, opens its pull request through GitHub's API against the
// base its task names (main where it names none) and completes; a reviewer's step is a person's
// approval on the stream at the pull request's head and the reviewer's completion at that head, or
// a person's request for changes there (requestChanges); a tester reads its working copy and
// passes; the retro rates the plan; and the merger's step is the merge on GitHub and GitHub's
// envelope on the stream. The repository answers a pull request's merge state as GitHub answers a
// clean one (pullAnswers).
//
// A failure prints what the rig saw (diagnose): the tasks as the store holds them, the starts, the
// directories each task was told and each working copy a role's `legion working-copy` made, the
// commits, every launch with its pod, the pull requests, each step the walk took and its agent's
// session, and the end of the daemon's log.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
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
	"github.com/sjawhar/legion/daemon/internal/intake"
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

const tasksMainLine = "the line main holds\n"

type tasksRig struct {
	*ownerStepsRig
	repo        *githubtest.GitRepo
	githubURL   string
	root        string
	git         fixturegit.Runner
	pod         *tasksPod
	conflicting bool
	omits       *joinOmission

	githubMu                  sync.Mutex
	merged                    map[int]string
	unserved                  []string
	attestationCompareControl string

	queue            []takenPrompt
	prompts          []string
	told             map[string]toldCopy
	firstRunning     map[string]map[string]record.TaskState
	together         map[string]record.TaskState
	conflictsAtStart map[string][]string
	lasts            map[string]string
	repair           string
	joinRepaired     string
	tested           map[string]string
	retroBy          claim.Token
	walked           []walkedStep
	changesAsked     map[string]int
	afterStep        func(c *stepClaimant, step taskStep)
	ended            map[claim.Token]bool
	done             bool
}

type toldCopy struct {
	branch, dir string
}

type walkedStep struct {
	taskStep
	token   claim.Token
	session string
	tasks   map[string]taskRow
}

type taskRow struct {
	state record.TaskState
	wait  record.StepWait
	open  bool
}

type takenPrompt struct {
	agent  *stepClaimant
	prompt shimwire.Prompt
}

type tasksPlan struct {
	order []string
	needs map[string][]string
	steps map[string]string
}

var examplePlan = tasksPlan{order: []string{"a", "b", "c", "d", "e"},
	needs: map[string][]string{"a": nil, "b": nil, "c": {"b"}, "d": {"a", "c"}, "e": {"d"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "implementer:cd reviewer:r",
		"d": "implementer:cd reviewer:r", "e": "tester"}}

func newTasksRig(t *testing.T, conflicting bool) *tasksRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := newTasksPodRig(t, &proof, conflicting)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	return r
}

func newTasksPodRig(t *testing.T, proof *liveProof, conflicting bool) *tasksRig {
	t.Helper()
	proof.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	root := t.TempDir()
	r := &tasksRig{repo: githubtest.GitRepository(t, "acme", "widgets", "main"), root: root,
		git: fixturegit.Isolated(t, filepath.Join(root, "home")), conflicting: conflicting,
		merged: map[int]string{}, told: map[string]toldCopy{}, firstRunning: map[string]map[string]record.TaskState{},
		conflictsAtStart: map[string][]string{}, lasts: map[string]string{}, tested: map[string]string{},
		changesAsked: map[string]int{}, ended: map[claim.Token]bool{}}
	r.repo.Commit(t, "main", map[string]string{"x.txt": tasksMainLine}, "x.txt holds one line")
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: r.serveGitHub})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what the tasks rig saw:\n%s", r.diagnose())
		}
	})
	return r
}

func (r *tasksRig) boot() {
	r.t.Helper()
	if r.logs == nil {
		r.logs, r.readClock = &syncBuffer{}, newSwitchClock(supervise.RealClock{})
	}
	if r.pod == nil {
		r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}}
	}
	r.pod.InPod = true
	r.rt, r.built = r.pod.Runtime, &built{}
	o := fakeRuntime(r.pod, r.built)
	o.clock = nil
	o.outboxSweep = time.Second
	o.podLoadSettle = tasksRigLoadSettle
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.githubURL
	o.taskConfirmedApplied = r.confirmations.add
	o.totalsClock = r.readClock
	logger := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, o, logger)
}

const tasksRigLoadSettle = time.Millisecond

func (r *tasksRig) planText(p tasksPlan) string {
	var text strings.Builder
	for _, task := range p.order {
		needs := ""
		if refs := p.needs[task]; len(refs) > 0 {
			named := make([]string, len(refs))
			for i, need := range refs {
				named[i] = "dispatch://" + r.key + "/artifact/plan-md#b-" + need
			}
			needs = ` needs="` + strings.Join(named, " ") + `"`
		}
		fmt.Fprintf(&text, ":::plan_task{#%s%s steps=%q}\nWrite %s.txt, the work of task %s.\n:::\n\n", task, needs, p.steps[task], task, task)
	}
	return text.String()
}

func (r *tasksRig) giveTasksPlan(p tasksPlan) {
	r.t.Helper()
	artifact := r.document("plan.md", r.planText(p))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's plan of the steps %v = %d %s, want 200", r.key, p.steps, status, body)
	}
}

func (r *tasksRig) giveExamplePlan() {
	r.t.Helper()
	r.giveTasksPlan(examplePlan)
}

func (r *tasksRig) issueRepo() ghrepo.Repository { return ghrepo.MustParse(liveRepo) }

func (r *tasksRig) issueDir() string {
	r.t.Helper()
	dir, err := sandbox.WorkspaceDir(r.issueRepo(), r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}

func (r *tasksRig) taskDir(branch string) string {
	r.t.Helper()
	dir, err := workspace.TaskDir(r.issueDir(), branch)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}

func (r *tasksRig) local(issue, dir string) string {
	return filepath.Join(r.root, "pods", issue, dir)
}

type tasksPod struct {
	*fake.Runtime
	rig            *tasksRig
	mu             sync.Mutex
	pods           map[string]string
	creates        []string
	launches       []tasksPodLaunch
	copies         map[string]podCopy
	runs           []string
	dropsBranch    bool
	olderImage     bool
	refusedResumes []string
}

type tasksPodLaunch struct {
	claim  claim.Token
	method string
	pod    string
}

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

// Resume records the launch (the embedded fake) and puts it in its issue's pod (launch). A Resume
// of a session file the pod's disk does not hold starts nothing and answers that no session store
// holds the session (runtime.ErrSessionFileMissing), naming the session and its file, as the pod's
// launcher refuses one its table holds no row of (the sandbox runtime's startRefusal); it is no
// launch, so the fake records none.
func (p *tasksPod) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if file := spec.ResumeSessionFile; file != "" {
		if _, err := os.Stat(p.rig.local(spec.Issue, file)); errors.Is(err, fs.ErrNotExist) {
			p.mu.Lock()
			p.refusedResumes = append(p.refusedResumes, string(spec.Claim)+" "+file)
			p.mu.Unlock()
			return runtime.Locator{}, fmt.Errorf("launcher %s start generation %d: the session %s is in no session store, its file %s is not on the pod's disk: %w",
				spec.Claim, spec.Generation, spec.ResumeSessionID, file, runtime.ErrSessionFileMissing)
		}
	}
	if _, err := p.Runtime.Resume(ctx, prev, spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.launch("Resume", spec)
}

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
	p.launches = append(p.launches, tasksPodLaunch{claim: spec.Claim, method: method, pod: pod})
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(pod, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: name, PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}}, nil
}

func (p *tasksPod) provision(spec runtime.SpawnSpec) error {
	located, err := workspace.Location(sandbox.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return err
	}
	clone := p.rig.local(spec.Issue, located.Clone)
	if err := os.MkdirAll(filepath.Dir(clone), 0o755); err != nil {
		return err
	}
	if _, err := p.gitLocked(filepath.Dir(clone), "clone", "--quiet", "--no-checkout", p.rig.repo.Dir(), clone); err != nil {
		return err
	}
	branch, at := claim.IssueBranch(spec.Issue), "origin/main"
	if _, err := p.gitLocked(clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		at = "origin/" + branch
	}
	_, err = p.gitLocked(clone, "worktree", "add", "--quiet", "-B", branch, p.rig.local(spec.Issue, located.Dir), at)
	return err
}

func (p *tasksPod) runWorkingCopy(token claim.Token, branch string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.olderImage {
		err := errors.New(`unknown command "working-copy" for "legion"`)
		p.runs = append(p.runs, fmt.Sprintf("%s %q -> error: %v", token, branch, err))
		return err
	}
	if p.dropsBranch {
		branch = ""
	}
	dir, err := p.copyDir(token, branch)
	if err != nil {
		p.runs = append(p.runs, fmt.Sprintf("%s %q -> error: %v", token, branch, err))
		return err
	}
	p.runs = append(p.runs, fmt.Sprintf("%s %q -> %s", token, branch, dir))
	return nil
}

func (p *tasksPod) copyDir(token claim.Token, branch string) (string, error) {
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
	dir, err := workspace.TaskDir(issueDir, branch)
	if err != nil {
		return "", err
	}
	if dir == issueDir {
		return issueDir, nil
	}
	if _, made := p.copies[branch]; made {
		return dir, nil
	}
	located, err := workspace.Location(sandbox.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return "", err
	}
	clone := p.rig.local(spec.Issue, located.Clone)
	if _, err := p.gitLocked(clone, "fetch", "--quiet", "origin"); err != nil {
		return "", err
	}
	if _, err := p.gitLocked(clone, "worktree", "add", "--quiet", "-B", branch, p.rig.local(spec.Issue, dir), "origin/"+branch); err != nil {
		return "", err
	}
	start, err := p.gitLocked(p.rig.local(spec.Issue, dir), "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	p.copies[branch] = podCopy{dir: dir, start: start}
	return dir, nil
}

func (p *tasksPod) gitLocked(dir string, args ...string) (string, error) {
	out, err := p.rig.git.Try(dir, append([]string{"git"}, args...)...)
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(out), nil
}

func (r *tasksRig) inPod(dir string, args ...string) string {
	r.t.Helper()
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	out, err := r.pod.gitLocked(r.local(r.key, dir), args...)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *tasksRig) copyOf(branch string) (podCopy, bool) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	made, ok := r.pod.copies[branch]
	return made, ok
}

func (r *tasksRig) podLaunches() ([]tasksPodLaunch, []string) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	return slices.Clone(r.pod.launches), slices.Clone(r.pod.creates)
}

func (r *tasksRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	r.githubMu.Lock()
	oldPassControl := r.attestationCompareControl != "" && req.URL.Path == r.attestationCompareControl
	r.githubMu.Unlock()
	if oldPassControl {
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
		return
	}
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
	case req.Method == http.MethodPost && ofRepo && rest == "/pulls":
		r.openPull(w, req)
	case req.Method == http.MethodPost && ofRepo && rest == "/merges" && r.mergeDropped(req):
		w.WriteHeader(http.StatusNoContent)
	case req.Method == http.MethodGet && ofRepo && r.compareFaked(rest):
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
	case r.repo.Handler(w, req):
	default:
		r.githubMu.Lock()
		r.unserved = append(r.unserved, req.Method+" "+req.URL.String())
		r.githubMu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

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

func (r *tasksRig) openPull(w http.ResponseWriter, req *http.Request) {
	recorded := httptest.NewRecorder()
	r.repo.Handler(recorded, req)
	if recorded.Code == http.StatusCreated {
		if err := r.announceOpened(recorded.Body.Bytes()); err != nil {
			r.t.Errorf("send GitHub's opened event of the pull request %s: %v", recorded.Body, err)
		}
	}
	for name, values := range recorded.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(recorded.Body.Bytes())
}

func (r *tasksRig) announceOpened(opened []byte) error {
	var pull struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(opened, &pull); err != nil {
		return fmt.Errorf("decode the pull request: %w", err)
	}
	payload, err := json.Marshal(map[string]string{
		"action": "opened", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(pull.Number),
		"head_sha": pull.Head.SHA, "base_ref": pull.Base.Ref, "head_ref": pull.Head.Ref, "head_repo": liveRepo,
		"title": pull.Title, "body": pull.Body, "url": pull.HTMLURL, "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return fmt.Errorf("encode the opened event of #%d: %w", pull.Number, err)
	}
	_, err = r.tryPublish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), pull.Number), "github",
		fmt.Sprintf("pr-%d-opened", pull.Number), string(payload))
	return err
}

type joinOmission struct {
	into string
	need func(ref string) bool
}

func (r *tasksRig) mergeDropped(req *http.Request) bool {
	if r.omits == nil {
		return false
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		r.t.Errorf("read the merge %s: %v", req.URL, err)
		return false
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	var merge struct {
		Base string `json:"base"`
		Head string `json:"head"`
	}
	if err := json.Unmarshal(body, &merge); err != nil {
		return false
	}
	return merge.Base == r.omits.into && r.omits.need(merge.Head)
}

func (r *tasksRig) compareFaked(rest string) bool {
	compared, ok := strings.CutPrefix(rest, "/compare/")
	base, _, ranged := strings.Cut(compared, "...")
	return r.omits != nil && ok && ranged && r.omits.need(base)
}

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

func (r *tasksRig) openPullOf(branch string) int {
	for _, pull := range r.repo.PullRequests() {
		if pull.Head == branch && pull.State == "open" {
			return pull.Number
		}
	}
	return 0
}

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

func (r *tasksRig) fileAt(rev, path string) string {
	r.t.Helper()
	return r.git.Raw(r.repo.Dir(), "git", "show", rev+":"+path)
}

type taskStep struct {
	text        string
	task        string
	phase       string
	place       int
	branch, dir string
}

var (
	workingCopyLinePattern = regexp.MustCompile(`(?m)^Working copy: branch (\S+?)(?:, directory (\S+?))?\.$`)
	phaseLinePattern       = regexp.MustCompile(`Issue: \S+\. Phase: (\w+)\.`)
	taskLinePattern        = regexp.MustCompile(` Task: ([a-z0-9-]+)\.`)
	stepLinePattern        = regexp.MustCompile(` Step (\d+) of \d+: `)
	pullBasePattern        = regexp.MustCompile(`Open the pull request of this task against (\S+?): gh pr create --base`)
	joinRepairRef          = `'exactly\(remote_bookmarks\(exact:"([^"]+)", exact:"origin"\), 1\)'`
	joinRepairPattern      = regexp.MustCompile(` new ` + joinRepairRef + ` ((?:` + joinRepairRef + ` )+)-m "([^"]+)"`)
	joinRepairHeads        = regexp.MustCompile(joinRepairRef)
)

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

func (s taskStep) copy() toldCopy {
	return toldCopy{branch: s.branch, dir: s.dir}
}

func (r *tasksRig) copyFor(branch string) toldCopy {
	r.t.Helper()
	return toldCopy{branch: branch, dir: r.taskDir(branch)}
}

func (r *tasksRig) attach() {
	r.t.Helper()
	calls := r.rt.Calls()
	last := map[claim.Token]runtime.SpawnSpec{}
	var order []claim.Token
	for _, call := range calls {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		if _, seen := last[call.Spec.Claim]; !seen {
			order = append(order, call.Spec.Claim)
		}
		last[call.Spec.Claim] = call.Spec
	}
	for _, token := range order {
		spec := last[token]
		c, ok := r.claims[token]
		switch {
		case !ok:
			r.agentOf(spec)
		case c.bootToken == spec.BootToken:
		case r.ended[token]:
			delete(r.ended, token)
			c.closeConn()
			r.agentOf(spec)
		case restartsReviewer(calls, c, spec):
			r.paneAgain(c)
		default:
			r.t.Fatalf("the daemon launched %s again (generation %d) after the rig met its agent", token, spec.Generation)
		}
	}
}

func reviewerRestart(session string, from, spec runtime.SpawnSpec) bool {
	return spec.Role == claim.RoleReviewer && resumedSession(spec) == session && spec.ReviewHead != from.ReviewHead
}

func restartsReviewer(calls []fake.Call, c *stepClaimant, spec runtime.SpawnSpec) bool {
	i := slices.IndexFunc(calls, func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.BootToken == c.bootToken
	})
	return i >= 0 && reviewerRestart(c.session, calls[i].Spec, spec)
}

func (r *tasksRig) paneAgain(c *stepClaimant) {
	r.t.Helper()
	c.closeConn()
	c.relaunched()
}

func resumedSession(spec runtime.SpawnSpec) string {
	if spec.ResumeSessionFile == "" {
		return ""
	}
	return strings.TrimSuffix(path.Base(spec.ResumeSessionFile), ".jsonl")
}

func (r *tasksRig) agentOf(spec runtime.SpawnSpec) *stepClaimant {
	t := r.t
	t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	_, name, _ := spec.Claim.Cut()
	session := r.newSession(string(name))
	if resumed := resumedSession(spec); resumed != "" {
		session = resumed
	}
	r.keepSessionFile(spec.Issue, session)
	c := &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: spec.Issue, tree: spec.Tree, role: spec.Role,
		session: session, model: stepRecordsModel, setModel: stepRecordsModel,
		bootToken: spec.BootToken, sh: dialCountingShim(t, address, spec.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.walksSteps.Store(spec.Role == claim.RoleArchitect)
	c.turnsAtArrival.Store(true)
	c.secret = c.register(spec.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(spec.Generation)
	r.claims[spec.Claim] = c
	return c
}

func (r *tasksRig) keepSessionFile(issue, session string) {
	r.t.Helper()
	file := r.local(issue, sessionFile(session))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"type":"session","id":"`+session+`"}`+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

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

func (r *tasksRig) taskRows() map[string]taskRow {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select t.task, t.state, t.step_wait, exists (select 1 from step_starts s
			where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.run = $2)
		from plan_tasks t where t.issue = $1 and t.generation = (select max(generation) from plan_tasks where issue = $1)`,
		r.key, string(record.RunOpen))
	if err != nil {
		r.t.Fatalf("read the tasks of %s: %v", r.key, err)
	}
	defer rows.Close()
	tasks := map[string]taskRow{}
	for rows.Next() {
		var task, state, wait string
		var open bool
		if err := rows.Scan(&task, &state, &wait, &open); err != nil {
			r.t.Fatal(err)
		}
		tasks[task] = taskRow{state: record.TaskState(state), wait: record.StepWait(wait), open: open}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return tasks
}

func (r *tasksRig) joinConflicts(task string) []string {
	r.t.Helper()
	var conflicts []string
	if err := r.st.Pool().QueryRow(context.Background(), `select join_conflicts from plan_tasks where issue = $1 and task = $2
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).Scan(&conflicts); err != nil {
		r.t.Fatalf("read the join conflicts of task %s of %s: %v", task, r.key, err)
	}
	return conflicts
}

func (r *tasksRig) observe() {
	r.t.Helper()
	states := r.taskStates()
	for task, state := range states {
		if _, seen := r.firstRunning[task]; !seen && (state == record.TaskRunning || state == record.TaskDone) {
			r.firstRunning[task] = states
		}
	}
}

func (r *tasksRig) take(c *stepClaimant, prompt shimwire.Prompt, step taskStep) {
	r.t.Helper()
	if before, begun := c.begunAt(prompt); begun {
		c.awaitTurn(prompt, before)
	} else {
		c.answer()
		c.startTurn(prompt)
	}
	r.walked = append(r.walked, walkedStep{taskStep: step, token: c.token, session: c.session, tasks: r.taskRows()})
	r.startChange(c, step)
	if step.place == 1 && step.phase != string(phase.Retro) && step.phase != string(phase.Merging) {
		if _, ok := r.told[step.task]; !ok {
			r.told[step.task] = step.copy()
			r.conflictsAtStart[step.task] = r.joinConflicts(step.task)
		}
	}
}

func workingCopyBranch(task string) (string, bool) {
	_, rest, found := strings.Cut(task, "`legion working-copy --branch ")
	if !found {
		return "", false
	}
	line, _, _ := strings.Cut(rest, "`")
	branch, more, _ := strings.Cut(line, " ")
	return branch, more == ""
}

func (r *tasksRig) startChange(c *stepClaimant, step taskStep) {
	r.t.Helper()
	if adopted := r.rt.CallsOf("AdoptWorkingCopy"); len(adopted) != 0 {
		r.t.Fatalf("the daemon asked the runtime to adopt a working copy %d times (%+v): want each send to change no copy, and each role to make its own with `legion working-copy`", len(adopted), adopted)
	}
	branch, offered := workingCopyBranch(step.text)
	if !offered || branch == claim.IssueBranch(r.key) {
		return
	}
	if _, made := r.copyOf(branch); !made {
		if _, err := os.Stat(r.local(r.key, r.taskDir(branch))); err == nil {
			r.t.Fatalf("the working copy of %s stood on the pod's disk before %s ran `legion working-copy --branch %s`: want the send to make none", branch, c.token, branch)
		}
	}
	if err := r.pod.runWorkingCopy(c.token, branch); err != nil {
		r.t.Fatalf("%s's `legion working-copy --branch %s`: %v", c.token, branch, err)
	}
}

func (r *tasksRig) passOver(c *stepClaimant, prompt shimwire.Prompt) {
	r.t.Helper()
	if _, begun := c.begunAt(prompt); !begun {
		c.answer()
		c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	}
	c.waitState(supervise.StateWorking)
	c.endTurn()
}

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

func (r *tasksRig) walk() {
	r.t.Helper()
	r.giveExamplePlan()
	r.openGate(phase.Implementing)
	r.walkFromGate()
}

func (r *tasksRig) walkFromGate() {
	r.t.Helper()
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.workStep(starts[task].agent, step)
	}
	r.walkOn(nil)
}

func (r *tasksRig) walkOn(until func() bool) {
	r.t.Helper()
	for !r.done && (until == nil || !until()) {
		c, step := r.nextStep("the next step of " + r.key)
		r.workStep(c, step)
	}
}

func (r *tasksRig) nextStep(what string) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere(what, func(taskStep) bool { return true })
}

func (r *tasksRig) stepWhere(what string, want func(taskStep) bool) (*stepClaimant, taskStep) {
	r.t.Helper()
	var held []takenPrompt
	for {
		c, prompt := r.nextPrompt(what)
		step, ok := taskStepOf(prompt)
		switch {
		case !ok:
			r.passOver(c, prompt)
		case want(step):
			r.queue = append(held, r.queue...)
			r.take(c, prompt, step)
			return c, step
		default:
			held = append(held, takenPrompt{agent: c, prompt: prompt})
		}
	}
}

func (r *tasksRig) workStep(c *stepClaimant, step taskStep) {
	r.t.Helper()
	switch phase.Phase(step.phase) {
	case phase.Implementing:
		r.implement(c, step)
	case phase.Reviewing:
		if r.changesAsked[step.task] > 0 {
			r.changesAsked[step.task]--
			r.requestChanges(c, step)
		} else {
			r.review(c, step)
		}
	case phase.Testing:
		r.test(c, step)
	case phase.Retro:
		r.retroOf(c, step)
	case phase.Merging:
		r.mergeOf(step)
	default:
		r.t.Fatalf("%s was given task %s in %s, a phase the rig's plans run no step in: %q", c.token, step.task, step.phase, step.text)
	}
	if r.afterStep != nil {
		r.afterStep(c, step)
	}
}

func (r *tasksRig) workOf(task string) map[string]string {
	work := "the work of task " + task + "\n"
	if attempt := r.took(task, phase.Implementing); attempt > 1 {
		work += fmt.Sprintf("revision %d\n", attempt-1)
	}
	files := map[string]string{task + ".txt": work}
	if r.conflicting && (task == "a" || task == "c") {
		files["x.txt"] = "the line task " + task + " wrote\n"
	}
	return files
}

func (r *tasksRig) implement(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	at := r.local(r.key, step.dir)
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
	req.Report = r.report(c.session, "implement")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the completion of the implementer of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

func (r *tasksRig) repairJoin(step taskStep) {
	t := r.t
	t.Helper()
	told := joinRepairPattern.FindStringSubmatch(step.text)
	if told == nil {
		return
	}
	r.repair = step.text
	join, heads, message := told[1], joinRepairHeads.FindAllStringSubmatch(told[2], -1), told[4]
	r.inPod(step.dir, "checkout", "--quiet", "--detach", "origin/"+join)
	merge := []string{"merge", "--quiet", "--no-ff", "--no-commit"}
	for _, head := range heads {
		merge = append(merge, "origin/"+head[1])
	}
	r.pod.mu.Lock()
	_, _ = r.pod.gitLocked(r.local(r.key, step.dir), merge...)
	r.pod.mu.Unlock()
	lines := ""
	for _, task := range []string{"a", "c"} {
		lines += "the line task " + task + " wrote\n"
	}
	if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), "x.txt"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", message)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+join)
	r.inPod(step.dir, "checkout", "--quiet", "-B", step.branch, "HEAD")
}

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
	req.Report = r.report(c.session, "review")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the completion of the reviewer of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

func (r *tasksRig) requestChanges(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the reviewer of task %s is given its review with no pull request open on %s", step.task, step.branch)
	}
	c.endTurn()
	r.waitProcessed(r.personReviews(number, "CHANGES_REQUESTED", r.repo.Head(t, step.branch)))
}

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
	subject := fmt.Sprintf("%s.pr.%d.review", intake.GitHubRepositoryPrefix(r.issueRepo()), number)
	return r.publish(subject, "github", fmt.Sprintf("review-%d-%d", number, r.reviews), string(payload))
}

func (r *tasksRig) test(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	at := r.local(r.key, step.dir)
	for _, path := range strings.Fields(r.inPod(step.dir, "ls-files")) {
		content, err := os.ReadFile(filepath.Join(at, path))
		if err != nil {
			t.Fatalf("the tester of task %s reads %s in %s: %v", step.task, path, step.dir, err)
		}
		r.tested[path] = string(content)
	}
	req := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: r.inPod(step.dir, "rev-parse", "HEAD")}
	req.Report = r.report(c.session, "test")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the tester's completion of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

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
	r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
	r.waitPhase(phase.Done)
	r.done = true
}

func (r *tasksRig) diagnose() string {
	var out strings.Builder
	if r.ownerStepsRig == nil {
		return "the rig failed before its daemon's store and Dispatch were set up\n"
	}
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
		fmt.Fprintf(&out, "the working copies `legion working-copy` made: %v\nits runs: %s\nthe Resumes refused for a session file not on the pod's disk: %v\nthe pods created: %v\nthe launches:\n",
			r.pod.copies, strings.Join(r.pod.runs, "; "), r.pod.refusedResumes, r.pod.creates)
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
	fmt.Fprintf(&out, "the steps the walk took:\n")
	for _, step := range r.walked {
		fmt.Fprintf(&out, "  task %s, %s step %d on %s in %s, taken by %s in session %s; the tasks then: %v\n",
			step.task, step.phase, step.place, step.branch, step.dir, step.token, step.session, step.tasks)
	}
	if r.logs != nil {
		lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
		if len(lines) > 120 {
			lines = lines[len(lines)-120:]
		}
		fmt.Fprintf(&out, "the daemon's log, its last %d lines:\n%s\n", len(lines), strings.Join(lines, "\n"))
	}
	return out.String()
}
