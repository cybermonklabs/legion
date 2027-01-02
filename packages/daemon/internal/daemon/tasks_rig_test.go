package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

	githubMu                  sync.Mutex
	merged                    map[int]string
	unserved                  []string
	attestationCompareControl string

	launchesTaken   map[string]uint64
	told            map[string]toldCopy
	firstRunning    map[string]map[string]record.TaskState
	together        map[string]record.TaskState
	preparedHeads   map[string]string
	lasts           map[string]string
	conflictedInput string
	joinRepaired    string
	tested          map[string]string
	retroBy         claim.Token
	walked          []walkedStep
	changesAsked    map[string]int
	afterStep       func(c *stepClaimant, step taskStep)
	ended           map[claim.Token]bool
	stoppedStarts   []string
	done            bool
	tune            func(*overrides)
}

type toldCopy struct {
	branch, dir string
}

type walkedStep struct {
	taskStep
	token   claim.Token
	session string
	tasks   map[string]taskRow
	run     reportTaskIdentity
}

type taskRow struct {
	state        record.TaskState
	position     int
	wait         record.StepWait
	open         bool
	implementing bool
}

type tasksPlan struct {
	order []string
	needs map[string][]string
	steps map[string]string
	text  map[string]string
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
	logger := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	if r.tune != nil {
		r.tune(&o)
	}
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
		body := p.text[task]
		if body == "" {
			body = fmt.Sprintf("Write %s.txt, the work of task %s.", task, task)
		}
		fmt.Fprintf(&text, ":::plan_task{#%s%s steps=%q}\n%s\n:::\n\n", task, needs, p.steps[task], body)
	}
	return text.String()
}

func (r *tasksRig) issueRepo() ghrepo.Repository { return ghrepo.MustParse(liveRepo) }

func (r *tasksRig) issueDir() string {
	r.t.Helper()
	dir, err := rolestart.WorkspaceDir(r.issueRepo(), r.key)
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
	refusedResumes []string
	hold           func(ctx context.Context, method string, token claim.Token) error
}

type tasksPodLaunch struct {
	claim  claim.Token
	method string
	pod    string
}

type podCopy struct {
	dir, start string
}

func (p *tasksPod) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := p.held(ctx, "Spawn", spec.Claim); err != nil {
		return runtime.Locator{}, err
	}
	if _, err := p.Runtime.Spawn(ctx, spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.launch("Spawn", spec)
}

func (p *tasksPod) Stop(ctx context.Context, loc runtime.Locator) error {
	if err := p.held(ctx, "Stop", loc.Claim); err != nil {
		return err
	}
	return p.Runtime.Stop(ctx, loc)
}

func (p *tasksPod) holdEffects(hold func(ctx context.Context, method string, token claim.Token) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold = hold
}

func (p *tasksPod) held(ctx context.Context, method string, token claim.Token) error {
	p.mu.Lock()
	hold := p.hold
	p.mu.Unlock()
	if hold == nil {
		return nil
	}
	return hold(ctx, method, token)
}

func (p *tasksPod) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := p.held(ctx, "Resume", spec.Claim); err != nil {
		return runtime.Locator{}, err
	}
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

func (p *tasksPod) runWorkingCopy(token claim.Token, branch string, checkoutOnly bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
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
	issueDir, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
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

func (r *tasksRig) podLaunches() ([]tasksPodLaunch, []string) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	return slices.Clone(r.pod.launches), slices.Clone(r.pod.creates)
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

func (r *tasksRig) hub(agent, method, path string, body any, want int, into any) {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(method, r.githubURL+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+agent)
	request.Header.Set("Content-Type", "application/json")
	status, answer := r.send(request)
	if status != want {
		r.t.Fatalf("%s %s as fixture agent %s = %d %s, want %d", method, path, agent, status, answer, want)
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

type taskStep struct {
	text        string
	task        string
	phase       string
	place       int
	branch, dir string
}

func (s taskStep) copy() toldCopy {
	return toldCopy{branch: s.branch, dir: s.dir}
}

func (r *tasksRig) copyFor(branch string) toldCopy {
	r.t.Helper()
	return toldCopy{branch: branch, dir: r.taskDir(branch)}
}

func (r *tasksRig) attach(roles ...claim.Role) {
	r.t.Helper()
	calls := r.rt.Calls()
	last := map[claim.Token]runtime.SpawnSpec{}
	var order []claim.Token
	for _, call := range calls {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		if len(roles) != 0 && !slices.Contains(roles, call.Spec.Role) {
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
		if ok && c.bootToken == spec.BootToken || slices.Contains(r.stoppedStarts, spec.BootToken) {
			continue
		}
		agent := r.newTaskAgent(spec)
		if !r.d.joins(token, spec.Generation, agent.session) {
			if r.taskAgentStopped(spec) {
				r.stoppedStarts = append(r.stoppedStarts, spec.BootToken)
			}
			continue
		}
		if ok && !r.ended[token] && !restartsReviewer(calls, c, spec) {
			r.t.Fatalf("the daemon launched %s again (generation %d) after the rig met its agent", token, spec.Generation)
		}
		delete(r.ended, token)
		r.claims[token] = agent
	}
}

func reviewerRestart(session string, from, spec runtime.SpawnSpec) bool {
	return spec.Role == claim.RoleReviewer && spec.ResumeSession == session && spec.ReviewHead != from.ReviewHead
}

func restartsReviewer(calls []fake.Call, c *stepClaimant, spec runtime.SpawnSpec) bool {
	i := slices.IndexFunc(calls, func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.BootToken == c.bootToken
	})
	return i >= 0 && reviewerRestart(c.session, calls[i].Spec, spec)
}

func (r *tasksRig) newTaskAgent(spec runtime.SpawnSpec) *stepClaimant {
	r.t.Helper()
	session := spec.ResumeSession
	if session == "" {
		_, name, _ := spec.Claim.Cut()
		session = r.newSession(string(name))
	}
	return &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: spec.Issue, tree: spec.Tree, role: spec.Role,
		session: session, model: stepRecordsModel, bootToken: spec.BootToken, generation: spec.Generation}
}

func (r *tasksRig) taskAgentStopped(spec runtime.SpawnSpec) bool {
	r.t.Helper()
	held, found, err := r.st.ReadClaim(r.t.Context(), spec.Claim)
	if err != nil {
		r.t.Fatalf("read the claim after the daemon refused the agent of %s: %v", spec.Claim, err)
	}
	return found && held.State == supervise.StateQueued && held.Generation == spec.Generation &&
		bytes.Equal(held.BootTokenHash, supervise.HashBootToken(spec.BootToken)) && !held.ProcessEndedAt().IsZero() &&
		held.EndCause.Kind == supervise.EndRequested && held.EndCause.Generation == spec.Generation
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

func (r *tasksRig) observe() {
	r.t.Helper()
	states := r.taskStates()
	for task, state := range states {
		if _, seen := r.firstRunning[task]; !seen && (state == record.TaskRunning || state == record.TaskDone) {
			r.firstRunning[task] = states
		}
	}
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
	fmt.Fprintf(&out, "the working copies the first steps were told: %v\nthe heads implementers began work at: %v\n", r.told, r.preparedHeads)
	fmt.Fprintf(&out, "the last commit of each task: %v\nthe repaired merge on d's branch: %q\nthe files e's tester read: %v\n", r.lasts, r.joinRepaired, r.tested)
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
		preparedHeads: map[string]string{}, lasts: map[string]string{}, tested: map[string]string{},
		changesAsked: map[string]int{}, ended: map[claim.Token]bool{}}
	r.repo.Commit(t, "main", map[string]string{"x.txt": tasksMainLine}, "x.txt holds one line")
	permissions := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if r.repo.Handler(w, req) {
			return
		}
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/repos/acme/widgets/installation":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "account": map[string]string{"login": "acme"}, "permissions": permissions,
			})
		case req.Method == http.MethodPost && req.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "tasks-rig-installation-token", permissions)
		default:
			r.githubMu.Lock()
			r.unserved = append(r.unserved, req.Method+" "+req.URL.String())
			r.githubMu.Unlock()
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what the tasks rig saw:\n%s", r.diagnose())
		}
	})
	return r
}
