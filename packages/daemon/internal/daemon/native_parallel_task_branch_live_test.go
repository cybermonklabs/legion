//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const nativeBranchWorkerEnv = "LEGION_E2E_NATIVE_TASK_BRANCH_WORKER"

//nolint:paralleltest // The composed fixture owns the scratch services and captures.
func TestNativeParallelTaskBranchesStayStable(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	isLoopback := func(host string) bool {
		return host == "localhost" || net.ParseIP(host).IsLoopback()
	}
	db, err := pgx.ParseConfig(dsn)
	if dsn == "" || err != nil || !isLoopback(db.Host) {
		t.Fatal("LEGION_TEST_PG_DSN must name an isolated PostgreSQL server on loopback")
	}
	for _, fallback := range db.Fallbacks {
		if !isLoopback(fallback.Host) {
			t.Fatal("LEGION_TEST_PG_DSN has a fallback outside loopback")
		}
	}
	t.Setenv("BROKER_TEST_DATABASE_URL", dsn)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", t.TempDir())
	}
	for _, tc := range []struct {
		name, first, second string
		control, amend      bool
	}{
		{name: "control-a-first-uses-issue-branch", first: "a", second: "b", control: true},
		{name: "control-b-first-uses-issue-branch", first: "b", second: "a", control: true},
		{name: "a-first", first: "a", second: "b"},
		{name: "b-first", first: "b", second: "a"},
		{name: "a-first-amend-open-pull-add-c", first: "a", second: "b", amend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nativeParallelTaskBranches(t, tc.name, tc.first, tc.second, tc.control, tc.amend)
		})
	}
}

func nativeParallelTaskBranches(t *testing.T, name, first, second string, control, amend bool) {
	t.Helper()
	var authors sync.Map
	var repository atomic.Pointer[githubtest.GitRepo]
	f := newComposedOutsideWithGitHub(t, "native-task-branch-"+name, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPost || req.URL.Path != "/repos/"+composedSourceRepo+"/pulls" {
			return false
		}
		login, ok := authors.Load(req.Header.Get("Authorization"))
		if !ok {
			http.Error(w, "the pull must be opened with the assigned worker's credential", http.StatusUnauthorized)
			return true
		}
		request := req.Clone(req.Context())
		request.Header.Set("Authorization", "Bearer "+login.(string))
		return repository.Load().Handler(w, request)
	})
	repo := f.gitHome
	repository.Store(repo)
	repo.Identify(nativeParallelRepositoryID)
	issue := f.issue(f.home, "Independent implementations that each open a pull request", "backlog", "")
	issueBranch := "legion/" + issue.Key
	want := map[string]string{"a": issueBranch + ".a", "b": issueBranch + ".b", "c": issueBranch + ".c"}
	t.Logf("before launch of %s: a=%s b=%s c=%s; first=%s", issue.Key, want["a"], want["b"], want["c"], first)
	composedCapture(t, f.name+"-expected-branches.json", want)
	for _, branch := range want {
		if head, err := repo.TryHead(branch); err != nil || head != "" {
			t.Fatalf("before launch, origin branch %s should be absent: %q (%v)", branch, head, err)
		}
	}

	permit, blocked := nativeBranchTakeGate(f, issue.Key)
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	owner := f.home.architects[issue.Key]
	grant := sessionGrants(t, f.home.d, owner.session, owner.secret, issue.Key)
	a, b, c := nativeBranchTaskBlock("a"), nativeBranchTaskBlock("b"), nativeBranchTaskBlock("c")
	artifact := f.home.uploadDocument(issue.Key, "plan.md", a+b)
	register := func(version int) api.RegisteredPlan {
		t.Helper()
		status, body := f.home.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: grant(), Issue: issue.Key, ArtifactID: artifact, Version: version,
		}, false)
		var response api.PlanRegisterResponse
		if status != http.StatusOK || json.Unmarshal(body, &response) != nil || response.Plan.Version != version {
			t.Fatalf("the owner could not select plan version %d: HTTP %d %s", version, status, body)
		}
		composedCapture(t, fmt.Sprintf("%s-plan-v%d.json", f.name, version), response)
		return response.Plan
	}
	register(1)
	initial := nativeParallelSnapshot(f, "selected-two-unbound-tasks", issue.Key)
	if initial.Plan == nil || initial.Plan.Source != "owner" || initial.Plan.Version == nil || *initial.Plan.Version != 1 ||
		len(initial.Plan.Tasks) != 2 || initial.OpeningPullRequest != nil || len(initial.PullRequests) != 0 || len(repo.PullRequests()) != 0 {
		t.Fatalf("want two tasks in the owner's first plan and no assigned pull: %+v", initial)
	}
	for _, id := range []string{"a", "b"} {
		if !slices.ContainsFunc(initial.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == id && task.Role == "implementer" && task.Agent == "worker-"+id && task.Merges != nil && *task.Merges &&
				task.PullRequest == 0 && len(task.Needs) == 0 && len(task.QualifiedNeeds) == 0
		}) {
			t.Fatalf("plan did not select independently merging unbound task %s: %+v", id, initial.Plan.Tasks)
		}
	}
	firstSlot, secondSlot := nativeBranchSlot(t, initial, first), nativeBranchSlot(t, initial, second)
	permit(firstSlot.Key)
	run := func(id string, legacy bool) nativeBranchWorkerResult {
		t.Helper()
		result := runNativeBranchWorker(f, &authors, issue.Key, id, legacy)
		if result.Slug != id || result.Author != "worker-"+id {
			t.Fatalf("worker assigned to %s resolved %s with author %s", id, result.Slug, result.Author)
		}
		assertNativeBranchPull(f, result)
		return result
	}
	one := run(first, control)
	if err := one.stableBranch(want[first]); control {
		if err == nil || one.Branch != issueBranch || one.BriefBranch != want[first] {
			t.Fatalf("first-starter control did not isolate the branch choice: %+v, assertion: %v", one, err)
		}
		t.Logf("normal branch assertion caught the first-starter control: %v", err)
		composedCapture(t, f.name+"-control.json", map[string]string{"assertion": err.Error()})
	} else if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the native take of "+second+" to reach the hold", func() bool {
		return blocked(secondSlot.Key)
	})
	held := nativeParallelSnapshot(f, "second-still-held-after-first-pull", issue.Key)
	if slot := nativeBranchSlot(t, held, second); slot.Key != secondSlot.Key || !slot.Ready || slot.Attempt != "" {
		t.Fatalf("second task %s was not ready with its take held: %+v", second, slot)
	}
	for _, launch := range f.workerRuntimes[f.home].launchesFor(issue.Key) {
		if launch.spec.Role == claim.RoleImplementer && launch.task != one.Start.Task {
			t.Fatalf("native start of %s escaped before %s opened pull %d", launch.task, one.Start.Task, one.Pull)
		}
	}
	permit("*")
	two := run(second, false)
	if err := two.stableBranch(want[second]); err != nil {
		t.Fatal(err)
	}
	if one.Pull == two.Pull || one.Head == two.Head || one.Start.Claim == two.Start.Claim || one.Start.Session == two.Start.Session {
		t.Fatalf("the independent tasks shared a pull, commit or worker identity: %+v and %+v", one, two)
	}
	before := nativeParallelSnapshot(f, "both-attempts-active", issue.Key)
	assertNativeBranchAttempt(t, before, one)
	assertNativeBranchAttempt(t, before, two)
	if !amend {
		return
	}

	assertNativeBranchPull(f, one)
	version := f.home.editDocument(artifact, map[string]string{"op": "insert", "after": "end", "markdown": c})
	if version != 2 {
		t.Fatalf("the amendment wrote plan version %d, want version 2", version)
	}
	if selection := register(2); selection.Added == nil || !slices.Equal(*selection.Added, []string{"c"}) {
		t.Fatalf("the amendment should add only c: %+v", selection)
	}
	three := run("c", false)
	if err := three.stableBranch(want["c"]); err != nil {
		t.Fatal(err)
	}
	after := nativeParallelSnapshot(f, "amended-plan", issue.Key)
	if before.Plan == nil || after.Plan == nil || after.Plan.ID != before.Plan.ID || after.Plan.Version == nil || *after.Plan.Version != 2 ||
		after.Plan.ArtifactID == nil || *after.Plan.ArtifactID != artifact || len(after.Plan.Tasks) != 3 {
		t.Fatalf("the owner did not override the selected plan with the amended version: %+v", after.Plan)
	}
	assertNativeBranchAttempt(t, after, one)
	assertNativeBranchAttempt(t, after, three)
	if three.Pull == one.Pull || three.Pull == two.Pull || three.Head == one.Head || three.Head == two.Head || len(repo.PullRequests()) != 3 {
		t.Fatalf("C did not open a distinct pull and head alongside the original two: %+v", repo.PullRequests())
	}
	assertNativeBranchPull(f, one)
	t.Logf("after amendment A still has attempt %s, open pull #%d, branch %s and head %s", one.Start.Attempt, one.Pull, one.Branch, one.Head)
}

func nativeBranchTaskBlock(slug string) string {
	return fmt.Sprintf(":::plan_task{#%s role=\"implementer\" agent=\"worker-%s\" merges=\"true\"}\nPublish the change for %s.\n:::\n\n", slug, slug, slug)
}

func nativeBranchTakeGate(f *composedOutside, issue string) (permit func(string), blocked func(string) bool) {
	f.t.Helper()
	upstream, err := url.Parse(f.board.base)
	if err != nil {
		f.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	prefix := "/api/v2/issues/" + issue + "/tasks/"
	var allowed atomic.Value
	var refused sync.Map
	allowed.Store("")
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		rest, taskRoute := strings.CutPrefix(request.URL.Path, prefix)
		task, take := strings.CutSuffix(rest, "/take")
		permit := allowed.Load().(string)
		if request.Method == http.MethodPost && taskRoute && take && task != composedPlanTask && permit != "*" && task != permit {
			refused.Store(task, struct{}{})
			http.Error(w, "fixture holds this task take until the first worker has opened its pull", http.StatusServiceUnavailable)
			return
		}
		forward.ServeHTTP(w, request)
	}))
	f.t.Cleanup(gate.Close)
	f.proxy.forward(gate.URL)
	return func(task string) { allowed.Store(task) }, func(task string) bool {
		_, found := refused.Load(task)
		return found
	}
}

func nativeBranchSlot(t *testing.T, snapshot dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTaskSlot {
	t.Helper()
	for _, slot := range snapshot.Tasks {
		if slot.ID == id && slot.Key != "" {
			return slot
		}
	}
	t.Fatalf("workflow %s does not have a native slot for %s: %+v", snapshot.Issue, id, snapshot.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

func assertNativeBranchAttempt(t *testing.T, snapshot dispatch.WorkflowSnapshot, result nativeBranchWorkerResult) {
	t.Helper()
	start := result.Start
	ticks, running, err := startTicks(start.PID)
	if err != nil || !running || ticks != start.StartTicks {
		t.Fatalf("%s no longer has its original worker process %d at start tick %d: tick=%d running=%t (%v)",
			result.Slug, start.PID, start.StartTicks, ticks, running, err)
	}
	slot := nativeBranchSlot(t, snapshot, result.Slug)
	attempt := nativeParallelAttempt(t, snapshot, start.Attempt)
	if slot.Key != start.Task || slot.Attempt != start.Attempt || slot.ClosedAt != nil || slot.Cancelled ||
		!attempt.Current || attempt.TaskKey != start.Task || attempt.Report != nil || len(attempt.Launches) != 1 {
		t.Fatalf("%s lost its original active attempt and launch %+v: slot=%+v attempt=%+v", result.Slug, start, slot, attempt)
	}
	launch := attempt.Launches[0]
	if launch.Number != start.Launch || launch.Session != start.Session || launch.Retired || launch.EndedAt != nil ||
		launch.ScopeEndedAt != nil || launch.Placement == nil || launch.Placement.Repository != composedSourceRepo || launch.Placement.PullRequest != 0 {
		t.Fatalf("%s lost its live, unassigned launch %+v: %+v", result.Slug, start, launch)
	}
}

type nativeBranchWorkerInput struct {
	composedWorkerInput
	OriginRepo, GitHub, GitToken string
	UseIssueBranch               bool
}

type nativeBranchWorkerResult struct {
	Start                              composedWorkerStart
	Role                               claim.Role
	Slug, BriefAssignment, BriefBranch string
	Branch, Head, Author               string
	Pull                               int
}

func (r nativeBranchWorkerResult) stableBranch(want string) error {
	if r.Branch != want {
		return fmt.Errorf("task %s checked out %s, want stable branch %s", r.Start.Task, r.Branch, want)
	}
	if r.BriefBranch != want {
		return fmt.Errorf("task %s resolved %s, but its JSON brief names %q", r.Start.Task, want, r.BriefBranch)
	}
	return nil
}

func assertNativeBranchPull(f *composedOutside, result nativeBranchWorkerResult) {
	f.t.Helper()
	pulls := f.gitHome.PullRequests()
	i := slices.IndexFunc(pulls, func(pull githubtest.PullRequest) bool { return pull.Number == result.Pull })
	if i < 0 || result.Pull < 1 || result.Head == "" || result.Branch == "" {
		f.t.Fatalf("worker produced no identifiable pull or Git head: %+v, pulls=%+v", result, pulls)
	}
	pull := pulls[i]
	remote := f.gitHome.Head(f.t, result.Branch)
	if pull.State != "open" || pull.Base != "main" || pull.Head != result.Branch || pull.OpenedWith != result.Author || remote != result.Head {
		f.t.Fatalf("the numbered pull and origin disagree with the worker's checkout: worker=%+v pull=%+v origin=%s", result, pull, remote)
	}
	f.t.Logf("task %s role=%s claim=%s session=%s branch=%s head=%s open pull=#%d author=%s brief.branch=%s",
		result.Start.Task, result.Role, result.Start.Claim, result.Start.Session, result.Branch, remote, pull.Number, pull.OpenedWith, result.BriefBranch)
}

func runNativeBranchWorker(f *composedOutside, authors *sync.Map, issue, slug string, legacy bool) nativeBranchWorkerResult {
	t := f.t
	t.Helper()
	rt := f.workerRuntimes[f.home]
	stream := f.streams[f.home]
	stream.mu.Lock()
	address, launches := stream.address, stream.store
	stream.mu.Unlock()
	project, err := claim.ProjectToken(f.home.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	workerClaim, err := claim.AgentToken(project, issue, claim.Agent("worker-"+slug))
	if err != nil {
		t.Fatal(err)
	}
	var launched composedLaunch
	var saved store.SavedTaskLaunch
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to bind the native launch for "+slug, func() bool {
		for _, candidate := range rt.launchesFor(issue) {
			if candidate.spec.Claim != workerClaim || candidate.spec.Role != claim.RoleImplementer ||
				candidate.locator.Incarnation == "" || candidate.task == "" || candidate.attempt == "" {
				continue
			}
			bound, found, err := launches.LatestTaskLaunch(t.Context(), issue, candidate.task, candidate.attempt)
			if err != nil {
				t.Fatal(err)
			}
			if found && bound.EndedAt == nil && bound.Claim == workerClaim && bound.ProcessGeneration == candidate.spec.Generation &&
				bound.ProcessLocator != nil && composedProcessOf(*bound.ProcessLocator) == composedProcessOf(candidate.locator) {
				launched, saved = candidate, bound
				return true
			}
		}
		return false
	})

	session := "native-branch-" + uuid.NewString()
	role := f.registerRole(f.home, session, launched.spec.Generation)
	gitToken := uuid.NewString()
	agent, ok := launched.spec.Claim.Slot()
	if !ok {
		t.Fatalf("the launched worker claim %s has no agent identity", launched.spec.Claim)
	}
	authors.Store("Bearer "+gitToken, string(agent))
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestNativeParallelTaskBranchWorkerProcess$")
	command.Dir = role.home
	command.Env = append(os.Environ(), nativeBranchWorkerEnv+"=1", "HOME="+role.home,
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+role.subject, cipherclient.KeyDirVar+"="+role.keyDir)
	logPath := filepath.Join(composedEvidence(t), f.name+"-worker-"+slug+".log")
	command.Stderr = evidenceFile(t, logPath)
	stdoutPath := filepath.Join(composedEvidence(t), f.name+"-worker-"+slug+".stdout")
	stdoutLog := evidenceFile(t, stdoutPath)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, childOutput, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	command.Stdout = childOutput
	child, err := rt.startWorker(t.Context(), launched.spec, command)
	_ = childOutput.Close()
	if err != nil {
		_ = input.Close()
		_ = output.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		defer output.Close()
		select {
		case <-child.done:
			if child.waitErr != nil && !child.killed.Load() && !t.Failed() {
				t.Errorf("worker %s exited with %v. See %s", session, child.waitErr, logPath)
			}
		case <-time.After(5 * time.Second):
			_ = command.Process.Kill()
			<-child.done
			t.Errorf("worker %s did not exit when its input closed", session)
		}
	})
	if err := json.NewEncoder(input).Encode(nativeBranchWorkerInput{
		composedWorkerInput: composedWorkerInput{
			Stream: address, Daemon: f.home.d.base, Dispatch: f.origin, Broker: f.broker.URL,
			Boot: launched.spec.BootToken, Claim: workerClaim, Generation: launched.spec.Generation,
			Session: session, SessionFile: filepath.Join(role.home, session+".jsonl"),
		},
		OriginRepo: f.gitHome.Dir(), GitHub: f.home.github, GitToken: gitToken, UseIssueBranch: legacy,
	}); err != nil {
		t.Fatal(err)
	}
	var result nativeBranchWorkerResult
	read := make(chan error, 1)
	go func() { read <- json.NewDecoder(io.TeeReader(output, stdoutLog)).Decode(&result) }()
	select {
	case err := <-read:
		if err != nil {
			t.Fatalf("read the branch observation from worker %s: %v. See %s and %s", session, err, stdoutPath, logPath)
		}
	case <-time.After(time.Minute):
		t.Fatalf("worker %s did not observe a native brief and open a pull. See %s and %s", session, stdoutPath, logPath)
	}
	start := result.Start
	current, err := launches.ReadTaskLaunch(t.Context(), saved.TaskLaunch, saved.TeamRun)
	if start.PID != command.Process.Pid || start.Claim != workerClaim || start.Session != session || start.Delivery == "" ||
		start.Issue != issue || start.TeamIssue != issue || start.Task != saved.Task || start.Attempt != saved.Attempt ||
		start.Launch != saved.Launch || start.Generation != saved.ProcessGeneration || result.Role != claim.RoleImplementer ||
		err != nil || current.BindingID != saved.BindingID || current.Session != session || current.EndedAt != nil ||
		current.ProcessGeneration != start.Generation || current.ProcessLocator == nil ||
		composedProcessOf(*current.ProcessLocator) != composedProcessOf(launched.locator) {
		t.Fatalf("worker observation %+v did not keep the daemon's native launch %s/%s (%v)", start, saved.Issue, saved.Task, err)
	}
	ticks, running, err := startTicks(start.PID)
	if err != nil || !running || ticks == 0 {
		t.Fatalf("worker %s disappeared before the process observation: %v", session, err)
	}
	result.Start.StartTicks = ticks
	composedCapture(t, f.name+"-worker-"+slug+".json", result)
	return result
}

func TestNativeParallelTaskBranchWorkerProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv(nativeBranchWorkerEnv) != "1" {
		t.Skip("the branch witness starts this subprocess after a native launch")
	}
	input := json.NewDecoder(os.Stdin)
	var setup nativeBranchWorkerInput
	if err := input.Decode(&setup); err != nil {
		t.Fatal(err)
	}
	stream := dialShim(t, setup.Stream, setup.Boot)
	daemonCall := func(path string, payload, answer any, want int) {
		t.Helper()
		status, body := dispatchAnswerWith(t, setup.Daemon, http.MethodPost, "/legion/v1/claims/"+path, payload, func(*http.Request) {})
		if status != want {
			t.Fatalf("worker claim %s returned HTTP %d, want %d", path, status, want)
		}
		if answer != nil && json.Unmarshal(body, answer) != nil {
			t.Fatalf("worker claim %s returned an invalid response", path)
		}
	}
	var registered claim.RegisterResponse
	daemonCall("register", claim.RegisterRequest{
		BootToken: setup.Boot, SessionID: setup.Session, AgentID: setup.Session,
		OmpSessionFile: setup.SessionFile, PluginContract: api.DaemonAPIVersion(),
	}, &registered, http.StatusOK)
	if registered.ClaimToken != setup.Claim || registered.Role != claim.RoleImplementer || registered.Generation != setup.Generation || registered.Secret == "" {
		t.Fatal("the worker registered under a different claim, role or generation")
	}
	daemonCall("ready", claim.ReadyRequest{
		ClaimToken: registered.ClaimToken, SessionID: setup.Session, Secret: registered.Secret, Generation: registered.Generation,
	}, nil, http.StatusNoContent)
	var prompt shimwire.Prompt
	for prompt.ID == "" {
		switch frame := stream.next().(type) {
		case shimwire.NegotiateProtocol:
			stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			stream.answerState(frame.ID, false)
		case shimwire.Prompt:
			prompt = frame
		}
	}
	launch := prompt.TaskLaunch
	if launch == nil || launch.Issue != registered.Issue || launch.Task == "" || launch.Attempt == "" || launch.Launch == 0 || prompt.DeliveryID == "" {
		t.Fatal("the daemon did not deliver a task launch under the registered issue")
	}
	var authorized api.ClaimTaskResponse
	daemonCall("task", claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: setup.Boot}, Generation: registered.Generation,
		DeliveryID: prompt.DeliveryID, TaskLaunch: *launch,
	}, &authorized, http.StatusOK)
	if authorized.DeliveryID != prompt.DeliveryID {
		t.Fatal("the worker's actual brief did not have delivery authority")
	}
	stream.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	stream.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})

	start := composedWorkerStart{PID: os.Getpid(), Claim: registered.ClaimToken, Session: setup.Session, Generation: registered.Generation,
		Issue: launch.Issue, TeamIssue: registered.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Delivery: prompt.DeliveryID}
	assignment, _, _ := strings.Cut(prompt.Message, "\n")
	key, found := strings.CutPrefix(assignment, "Work on task ")
	key, matchedRole := strings.CutSuffix(key, " of "+launch.Issue+" as "+string(registered.Role)+".")
	if !found || !matchedRole || key != launch.Task || strings.Contains(prompt.Message, "\nAssigned pull request:") {
		t.Fatalf("the worker's brief did not assign the delivered task without a pull: %q", assignment)
	}
	if _, err := composedReportBinding(prompt.Message, start); err != nil {
		t.Fatal(err)
	}
	_, encoded, _ := strings.Cut(prompt.Message, "Task report identity: ")
	var brief struct {
		Branch      string          `json:"branch"`
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if err := json.NewDecoder(strings.NewReader(encoded)).Decode(&brief); err != nil || len(brief.PullRequest) != 0 {
		t.Fatalf("invalid JSON task identity or an assigned pull in the worker's brief: %v", err)
	}
	transport, err := composedRoleTransport(setup.Broker, setup.Session, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second}
	status, body := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodGet,
		"/api/v2/issues/"+launch.Issue+"/workflow", nil, func(*http.Request) {})
	var view dispatch.WorkflowSnapshot
	if status != http.StatusOK || json.Unmarshal(body, &view) != nil || view.Issue != launch.Issue {
		t.Fatalf("the authenticated worker cannot resolve its task in Dispatch: HTTP %d %s", status, body)
	}
	i := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == key && slot.Attempt == launch.Attempt })
	if i < 0 || !claim.IsTaskSlug(view.Tasks[i].ID) {
		t.Fatalf("the assigned task key %q did not resolve to a current task slug", key)
	}
	slug := view.Tasks[i].ID
	agent, ok := registered.ClaimToken.Slot()
	if !ok || agent == "" || !strings.Contains(prompt.Message, "Publish the change for "+slug+".") {
		t.Fatalf("the registered worker did not receive the instructions for %s", slug)
	}
	branch := claim.TaskBranch(launch.Issue, slug)
	if setup.UseIssueBranch {
		branch = claim.IssueBranch(launch.Issue)
	}
	git := fixturegit.Isolated(t, t.TempDir())
	checkout := t.TempDir()
	git.Run(checkout, "git", "clone", "--quiet", setup.OriginRepo, ".")
	startArgs := []string{"git", "switch", "--quiet", "-c", branch}
	if existing := git.Run(checkout, "git", "ls-remote", "--heads", "origin", "refs/heads/"+branch); existing != "" {
		if !setup.UseIssueBranch {
			t.Fatalf("branch %s already exists at origin before the worker's write: %s", branch, existing)
		}
		startArgs = append(startArgs, "origin/"+branch)
	}
	git.Run(checkout, startArgs...)
	file := slug + ".txt"
	if err := os.WriteFile(filepath.Join(checkout, file), []byte(slug+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git.Run(checkout, "git", "add", "--", file)
	git = git.With("GIT_AUTHOR_NAME="+string(agent), "GIT_AUTHOR_EMAIL="+string(agent)+"@example.test")
	git.Run(checkout, "git", "commit", "--quiet", "-m", "Implement "+slug)
	local := git.Run(checkout, "git", "symbolic-ref", "--short", "HEAD")
	head := git.Run(checkout, "git", "rev-parse", "HEAD")
	git.Run(checkout, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+local)
	status, body = dispatchAnswerWith(t, setup.GitHub, http.MethodPost, "/repos/"+composedSourceRepo+"/pulls", map[string]string{
		"title": launch.Issue + ": " + slug, "body": "Dispatch: " + launch.Issue, "head": local, "base": "main",
	}, bearing(setup.GitToken))
	var pull struct {
		Number int `json:"number"`
		Head   struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if status != http.StatusCreated || json.Unmarshal(body, &pull) != nil || pull.Number <= 0 || pull.Head.Ref != local || pull.Head.SHA != head {
		t.Fatalf("worker could not open a numbered pull on %s at %s: HTTP %d %s", local, head, status, body)
	}
	if err := json.NewEncoder(os.Stdout).Encode(nativeBranchWorkerResult{
		Start: start, Role: registered.Role, Slug: slug, BriefAssignment: assignment, BriefBranch: brief.Branch,
		Branch: local, Head: head, Author: git.Run(checkout, "git", "show", "-s", "--format=%an", "HEAD"), Pull: pull.Number,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
