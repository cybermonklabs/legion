//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const nativePushRestartWorkerEnv = "LEGION_E2E_NATIVE_PUSH_RESTART_WORKER"

//nolint:paralleltest // The composed fixture owns its scratch services and environment.
func TestNativeWorkerPushSurvivesDaemonRestart(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	loopback := func(host string) bool { return host == "localhost" || net.ParseIP(host).IsLoopback() }
	db, err := pgx.ParseConfig(dsn)
	if dsn == "" || err != nil || !loopback(db.Host) {
		t.Fatal("LEGION_TEST_PG_DSN must name an isolated loopback PostgreSQL server")
	}
	for _, fallback := range db.Fallbacks {
		if !loopback(fallback.Host) {
			t.Fatal("LEGION_TEST_PG_DSN has a fallback outside loopback")
		}
	}
	t.Setenv("BROKER_TEST_DATABASE_URL", dsn)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", t.TempDir())
	}

	var httpMu sync.Mutex
	var repositoryRequests []string
	f := newComposedOutsideWithGitHub(t, "native-worker-push-restart", func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/repos/") || strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			httpMu.Lock()
			repositoryRequests = append(repositoryRequests, r.Method+" "+r.URL.Path)
			httpMu.Unlock()
		}
		return false
	})
	repo := f.gitHome
	repo.Identify(nativeParallelRepositoryID)
	trace := nativePushRestartHooks(t, repo.Dir())
	r := f.home
	issue := f.issue(r, "Retain the worker's published task through a daemon restart", "backlog", "")
	const slug = "publish"
	branch := "legion/" + issue.Key + "." + slug
	if head, err := repo.TryHead(branch); err != nil || head != "" {
		t.Fatalf("scratch task branch %s must be absent before launch: %q (%v)", branch, head, err)
	}
	base := repo.Head(t, "main")
	git := fixturegit.Isolated(t, t.TempDir())
	readRefs := func() []string {
		return strings.Split(git.Run(repo.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)"), "\n")
	}
	initialRefs := readRefs()
	fixtureTicks, running, err := startTicks(os.Getpid())
	if err != nil || !running || fixtureTicks == 0 {
		t.Fatalf("could not identify the in-process daemon and test fixture: %d (%v)", fixtureTicks, err)
	}
	fixtureIdentity := fmt.Sprintf("%d:%d", os.Getpid(), fixtureTicks)
	rt, built := f.workerRuntimes[r], f.streams[r]
	rt.ScriptPodRepository(r.architectToken(issue.Key), composedSourceRepo)
	r.boot()
	f.admitWithApprovedSpec(r, issue)
	owner := r.architects[issue.Key]
	grant := sessionGrants(t, r.d, owner.session, owner.secret, issue.Key)
	artifact := r.uploadDocument(issue.Key, "plan.md", `:::plan_task{#publish role="implementer" workspace="worktree" merges="false"}
Publish a commit on the assigned branch and report its exact revision.
:::
`)
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant(), Issue: issue.Key, ArtifactID: artifact, Version: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("select the authored task: HTTP %d %s", status, body)
	}
	selected := nativeParallelSnapshot(f, "selected", issue.Key)
	slot := nativeBranchSlot(t, selected, slug)
	if selected.Plan == nil || selected.Plan.Source != "owner" || len(selected.Plan.Tasks) != 1 {
		t.Fatalf("the authored plan is not the selected single-task plan: %+v", selected.Plan)
	}

	built.mu.Lock()
	address, originalStore := built.address, built.store
	built.mu.Unlock()
	var launched composedLaunch
	var bound store.SavedTaskLaunch
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to bind the task's real worker launch", func() bool {
		for _, candidate := range rt.launchesFor(issue.Key) {
			if candidate.task != slot.Key || candidate.attempt == "" || candidate.spec.Role != claim.RoleImplementer || candidate.locator.Incarnation == "" {
				continue
			}
			saved, found, err := originalStore.LatestTaskLaunch(t.Context(), issue.Key, candidate.task, candidate.attempt)
			if err != nil {
				t.Fatal(err)
			}
			if found && saved.EndedAt == nil && saved.Claim == candidate.spec.Claim && saved.ProcessGeneration == candidate.spec.Generation &&
				saved.ProcessLocator != nil && composedProcessOf(*saved.ProcessLocator) == composedProcessOf(candidate.locator) {
				launched, bound = candidate, saved
				return true
			}
		}
		return false
	})
	bootsBefore, firstBoot, err := originalStore.Boots(t.Context(), r.cfg.Project)
	if err != nil || bootsBefore < 1 || firstBoot.IsZero() {
		t.Fatalf("read the original boot from the daemon's store: %d, %v (%v)", bootsBefore, firstBoot, err)
	}

	session := "push-restart-" + uuid.NewString()
	role := f.registerRole(r, session, launched.spec.Generation)
	gate := filepath.Join(t.TempDir(), "report-may-proceed")
	child, read := startNativePushRestartWorker(f, role, launched, nativePushRestartInput{
		composedWorkerInput: composedWorkerInput{
			Stream: address, Daemon: r.d.base, Dispatch: f.origin, Broker: f.broker.URL,
			Boot: launched.spec.BootToken, Claim: launched.spec.Claim, Generation: launched.spec.Generation,
			Session: session, SessionFile: filepath.Join(role.home, session+".jsonl"),
		}, Origin: repo.Dir(), Gate: gate,
	})
	pushed := read("pushed")
	start := pushed.Start
	if start == nil || start.PID != child.command.Process.Pid || start.Issue != issue.Key || start.TeamIssue != issue.Key ||
		start.Claim != bound.Claim || start.Task != bound.Task || start.Attempt != bound.Attempt || start.Launch != bound.Launch ||
		start.Generation != bound.ProcessGeneration || start.Session != session || start.Delivery == "" ||
		pushed.Binding != bound.BindingID || pushed.Branch != branch || pushed.Parent != base || pushed.Head == "" || pushed.Head == base {
		t.Fatalf("the subprocess did not publish the assigned task at a new revision: %+v", pushed)
	}
	workerIdentity := fmt.Sprintf("%d:%d", start.PID, start.StartTicks)
	pushTrace := func() string {
		t.Helper()
		lines, err := os.ReadFile(trace)
		if err != nil {
			t.Fatalf("read the scratch origin's receive hooks: %v", err)
		}
		return string(lines)
	}
	events := pushTrace()
	composedCapture(t, f.name+"-git-receive-before-restart.json", events)
	if err := verifyNativePushRestartTrace(events, "legion/"+issue.Key, pushed.Head, workerIdentity, fixtureIdentity); err == nil {
		t.Fatal("the receive trace accepted the issue branch as the assigned task branch")
	}
	if err := verifyNativePushRestartTrace(events, branch, pushed.Head, fixtureIdentity, workerIdentity); err == nil {
		t.Fatal("the receive trace attributed the actual worker push to the daemon/test process")
	}
	if err := verifyNativePushRestartTrace(events, branch, pushed.Head, workerIdentity, fixtureIdentity); err != nil {
		t.Fatal(err)
	}
	expectedRefs := append(slices.Clone(initialRefs), "refs/heads/"+branch+" "+pushed.Head)
	slices.Sort(expectedRefs)
	requireOrigin := func(label string) {
		t.Helper()
		if refs := readRefs(); !slices.Equal(refs, expectedRefs) || pushTrace() != events || len(repo.PullRequests()) != 0 {
			t.Fatalf("%s: scratch origin changed outside the original worker push: refs=%v, want %v; pulls=%+v",
				label, refs, expectedRefs, repo.PullRequests())
		}
	}
	refPath := "/repos/" + composedSourceRepo + "/git/ref/heads/" + branch
	status, body = dispatchAnswerWith(t, r.github, http.MethodGet, refPath, nil, func(*http.Request) {})
	var providerRef struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &providerRef) != nil || providerRef.Object.SHA != pushed.Head {
		t.Fatalf("the scratch provider did not observe the worker's pushed ref: HTTP %d %s", status, body)
	}

	reportPath := "/api/v2/issues/" + issue.Key + "/runs/" + start.Attempt + "/reports"
	reportWrites := func() []proxyRecord {
		return slices.DeleteFunc(f.proxy.since(t, 0), func(record proxyRecord) bool {
			return record.Method != http.MethodPut || !strings.HasPrefix(record.Route, "/api/v2/issues/"+issue.Key+"/runs/") ||
				!strings.HasSuffix(record.Route, "/reports")
		})
	}
	dispatchDB, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer dispatchDB.Close(t.Context())
	observe := func(label string, st *store.Store) {
		t.Helper()
		var live api.OperatorClaim
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the daemon to see the original worker in its turn", func() bool {
			live = r.d.claim(start.Claim)
			return live.Session == start.Session && live.Generation == start.Generation && live.InTurn &&
				live.Locator != nil && composedProcessOf(*live.Locator) == composedProcessOf(launched.locator)
		})
		view := nativeParallelSnapshot(f, label, issue.Key)
		assertNativeBranchAttempt(t, view, nativeBranchWorkerResult{Start: *start, Slug: slug})
		attempt := nativeParallelAttempt(t, view, start.Attempt)
		// The public workflow snapshot carries the launch but keeps its binding in Dispatch.
		var dispatchBinding string
		err := dispatchDB.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
			where issue_key = $1 and run_id = $2 and launch = $3 and session = $4`,
			issue.Key, start.Attempt, start.Launch, start.Session).Scan(&dispatchBinding)
		if err != nil || dispatchBinding == "" || dispatchBinding != pushed.Binding {
			t.Fatalf("%s: the original worker's binding did not match the stored Dispatch launch (%v)", label, err)
		}
		process, found, err := st.LatestTaskLaunch(t.Context(), issue.Key, start.Task, start.Attempt)
		if err != nil || !found || process.TaskLaunch != bound.TaskLaunch || process.BindingID != pushed.Binding ||
			process.TeamRun != bound.TeamRun || process.Claim != start.Claim || process.Session != start.Session ||
			process.ProcessGeneration != start.Generation || process.EndedAt != nil || process.ExecutionEndedAt != nil || process.ScopeEnd != nil ||
			!reflect.DeepEqual(process.ProcessLocator, bound.ProcessLocator) || attempt.TeamRun != bound.TeamRun ||
			attempt.Launches[0].ReportWriteRoute != report.DurableWriteRoute ||
			attempt.Launches[0].Placement.Workspace != "worktree" || attempt.Launches[0].Placement.Revision != base {
			t.Fatalf("%s: original Dispatch and daemon launch no longer agree: attempt=%+v local=%+v (%v)", label, attempt, process, err)
		}
		launches := rt.launchesFor(issue.Key)
		if len(slices.DeleteFunc(slices.Clone(launches), func(l composedLaunch) bool {
			return l.task != start.Task && l.spec.Claim != start.Claim
		})) != 1 {
			t.Fatalf("%s: runtime started or resumed another process for the task: %+v", label, launches)
		}
		if writes := reportWrites(); len(writes) != 0 {
			t.Fatalf("%s: report attempted before release of the worker's report barrier: %+v", label, writes)
		}
		requireOrigin(label)
		composedCapture(t, f.name+"-"+label+"-worker.json", pushed)
		composedCapture(t, f.name+"-"+label+"-daemon-launch.json", process)
		composedCapture(t, f.name+"-"+label+"-daemon-claim.json", live)
	}
	observe("pushed-before-report", originalStore)

	r.restart()
	reconnected := read("reconnected")
	built.mu.Lock()
	restartedAddress, restartedStore := built.address, built.store
	built.mu.Unlock()
	bootsAfter, retainedFirstBoot, err := restartedStore.Boots(t.Context(), r.cfg.Project)
	if err != nil || restartedStore == originalStore || restartedAddress != address || bootsAfter != bootsBefore+1 || !retainedFirstBoot.Equal(firstBoot) {
		t.Fatalf("expected a new daemon on the same durable store and worker listener: boots %d -> %d, address %q -> %q (%v)",
			bootsBefore, bootsAfter, address, restartedAddress, err)
	}
	if !reflect.DeepEqual(reconnected.Start, pushed.Start) {
		t.Fatalf("the worker reconnected under a different identity: %+v", reconnected)
	}
	observe("restarted-before-report", restartedStore)
	composedCapture(t, f.name+"-boots.json", map[string]any{"before": bootsBefore, "after": bootsAfter, "first_boot": firstBoot})
	composedCapture(t, f.name+"-worker-reconnected.json", reconnected)

	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	completed := read("reported")
	if receipt := completed.Receipt; receipt == nil || !receipt.ForLaunch(issue.Key, start.Attempt, start.Launch, start.Session) ||
		receipt.Status != report.Accepted && receipt.Status != report.Applied || receipt.Commit != pushed.Head ||
		!reflect.DeepEqual(completed.Start, start) || completed.Binding != pushed.Binding || completed.RequestKey == "" ||
		completed.Branch != branch || completed.Head != pushed.Head {
		t.Fatalf("the original worker did not complete with a current report of its retained commit: %+v", completed)
	}
	f.completed("report-in-dispatch", issue.Key, composedWorker{start: *start}, *completed.Receipt)
	composedCapture(t, f.name+"-worker-report.json", completed)
	select {
	case <-child.done:
		if child.waitErr != nil {
			t.Fatalf("reporting worker %d: %v", start.PID, child.waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("reporting worker %d did not finish", start.PID)
	}
	if writes := reportWrites(); len(writes) != 1 || writes[0].Route != reportPath || writes[0].Status != http.StatusOK || writes[0].Scheme != "DPoP" {
		t.Fatalf("expected one authenticated report on the original run: %+v", writes)
	}
	requireOrigin("after-report")
	httpMu.Lock()
	requests := slices.Clone(repositoryRequests)
	httpMu.Unlock()
	composedCapture(t, f.name+"-repository-http.json", requests)
	if !slices.Contains(requests, "GET "+refPath) {
		t.Fatal("the scratch provider recorder missed the read of the newly published ref")
	}
	for _, request := range requests {
		if !strings.HasPrefix(request, "GET ") && !strings.HasPrefix(request, "HEAD ") {
			t.Errorf("unexpected write attempt to the scratch provider: %s", request)
		}
	}
}

type nativePushRestartInput struct {
	composedWorkerInput
	Origin, Gate string
}

type nativePushRestartFrame struct {
	Stage                string
	Start                *composedWorkerStart
	Binding, RequestKey  string
	Branch, Parent, Head string
	Receipt              *report.Receipt
	Error                string
}

func startNativePushRestartWorker(f *composedOutside, role *rigRole, launched composedLaunch, setup nativePushRestartInput) (*composedChild, func(string) nativePushRestartFrame) {
	t := f.t
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(setup)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestNativeWorkerPushRestartProcess$")
	command.Dir, command.Stdin = role.home, bytes.NewReader(input)
	command.Env = append(fixtureenv.Isolated(role.home), nativePushRestartWorkerEnv+"=1",
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+role.subject, cipherclient.KeyDirVar+"="+role.keyDir)
	logs := filepath.Join(composedEvidence(t), f.name+"-worker.log")
	command.Stderr = evidenceFile(t, logs)
	stdout, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdout.Close() })
	command.Stdout = output
	child, err := f.workerRuntimes[f.home].startWorker(t.Context(), launched.spec, command)
	_ = output.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := child.stop(ctx); err != nil {
			t.Errorf("stop worker %d: %v", command.Process.Pid, err)
		}
	})
	raw := evidenceFile(t, filepath.Join(composedEvidence(t), f.name+"-worker.stdout"))
	decoder := json.NewDecoder(io.TeeReader(stdout, raw))
	return child, func(stage string) nativePushRestartFrame {
		t.Helper()
		var frame nativePushRestartFrame
		done := make(chan error, 1)
		go func() { done <- decoder.Decode(&frame) }()
		select {
		case err := <-done:
			if err != nil || frame.Error != "" || frame.Stage != stage {
				t.Fatalf("worker %d at %s: got %+v (%v); see %s", command.Process.Pid, stage, frame, err, logs)
			}
		case <-time.After(time.Minute):
			t.Fatalf("worker %d did not reach %s; see %s", command.Process.Pid, stage, logs)
		}
		return frame
	}
}

func TestNativeWorkerPushRestartProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv(nativePushRestartWorkerEnv) != "1" {
		t.Skip("the worker restart scenario starts this process for a bound daemon launch")
	}
	var setup nativePushRestartInput
	if err := json.NewDecoder(os.Stdin).Decode(&setup); err != nil {
		t.Fatal(err)
	}
	output := json.NewEncoder(os.Stdout)
	if err := nativePushRestartProcess(t, setup, output); err != nil {
		_ = output.Encode(nativePushRestartFrame{Error: err.Error()})
		t.Fatal(err)
	}
}

func nativePushRestartProcess(t *testing.T, setup nativePushRestartInput, output *json.Encoder) error {
	stream := dialShim(t, setup.Stream, setup.Boot)
	client := &http.Client{Timeout: 20 * time.Second}
	call := func(path string, input, answer any, want int) error {
		status, body := dispatchAnswerWithClient(t, client, setup.Daemon, http.MethodPost, "/legion/v1/claims/"+path, input, func(*http.Request) {})
		if status != want {
			return fmt.Errorf("claim %s returned HTTP %d, want %d", path, status, want)
		}
		if answer != nil {
			return json.Unmarshal(body, answer)
		}
		return nil
	}
	var registered claim.RegisterResponse
	if err := call("register", claim.RegisterRequest{
		BootToken: setup.Boot, SessionID: setup.Session, AgentID: setup.Session,
		OmpSessionFile: setup.SessionFile, PluginContract: api.DaemonAPIVersion(),
	}, &registered, http.StatusOK); err != nil {
		return err
	}
	if registered.ClaimToken != setup.Claim || registered.Role != claim.RoleImplementer || registered.Generation != setup.Generation || registered.Secret == "" {
		return errors.New("registered as a different claim, role or generation")
	}
	if err := call("ready", claim.ReadyRequest{ClaimToken: setup.Claim, SessionID: setup.Session, Secret: registered.Secret,
		Generation: setup.Generation}, nil, http.StatusNoContent); err != nil {
		return err
	}
	prompt := stream.prompt()
	launch := prompt.TaskLaunch
	if launch == nil || launch.Issue != registered.Issue || prompt.DeliveryID == "" || launch.Task == "" || launch.Attempt == "" || launch.Launch == 0 {
		return errors.New("the actual daemon prompt did not identify its task delivery")
	}
	var allowed api.ClaimTaskResponse
	if err := call("task", claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: setup.Boot}, Generation: setup.Generation,
		DeliveryID: prompt.DeliveryID, TaskLaunch: *launch}, &allowed, http.StatusOK); err != nil {
		return err
	}
	if allowed.DeliveryID != prompt.DeliveryID {
		return errors.New("daemon authorized a different delivery")
	}
	start := composedWorkerStart{PID: os.Getpid(), Claim: setup.Claim, Session: setup.Session, Generation: setup.Generation,
		Issue: launch.Issue, TeamIssue: registered.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Delivery: prompt.DeliveryID}
	ticks, alive, err := startTicks(start.PID)
	if err != nil || !alive || ticks == 0 {
		return fmt.Errorf("read worker process %d start ticks: %d (%v)", start.PID, ticks, err)
	}
	start.StartTicks = ticks
	binding, err := composedReportBinding(prompt.Message, start)
	if err != nil {
		return err
	}
	_, raw, _ := strings.Cut(prompt.Message, "Task report identity: ")
	var brief struct {
		Branch      string          `json:"branch"`
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&brief); err != nil ||
		!strings.HasPrefix(brief.Branch, "legion/"+start.Issue+".") || len(brief.PullRequest) != 0 ||
		!strings.Contains(prompt.Message, "Publish a commit on the assigned branch and report its exact revision.") {
		return fmt.Errorf("the brief lacks the assigned branch and publication instructions: %+v (%v)", brief, err)
	}
	stream.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	stream.send(shimwire.AgentStart{DeliveryID: start.Delivery})
	git := fixturegit.Isolated(t, t.TempDir())
	checkout := t.TempDir()
	git.Run(checkout, "git", "clone", "--quiet", "--", setup.Origin, ".")
	git.Run(checkout, "git", "switch", "--quiet", "-c", brief.Branch)
	parent := git.Run(checkout, "git", "rev-parse", "HEAD")
	if !strings.Contains(prompt.Message, "Use "+composedSourceRepo+" at revision "+parent+".") {
		return fmt.Errorf("the daemon's brief did not assign the checked-out revision %s", parent)
	}
	if err := os.WriteFile(filepath.Join(checkout, "worker-publication.txt"), []byte(start.Attempt+"\n"), 0o644); err != nil {
		return err
	}
	git.Run(checkout, "git", "add", "--", "worker-publication.txt")
	git.Run(checkout, "git", "commit", "--quiet", "-m", "Publish the assigned task")
	head := git.Run(checkout, "git", "rev-parse", "HEAD")
	ref := "refs/heads/" + brief.Branch
	git.Run(checkout, "git", "push", "--porcelain", "origin", "HEAD:"+ref)
	if err := output.Encode(nativePushRestartFrame{Stage: "pushed", Start: &start, Binding: binding,
		Branch: brief.Branch, Parent: parent, Head: head}); err != nil {
		return err
	}
	if err := stream.conn.SetReadDeadline(time.Now().Add(time.Minute)); err != nil {
		return err
	}
	if err := nativePushRestartServeTurn(stream); !errors.Is(err, io.EOF) {
		return fmt.Errorf("expected the old connection to close before continuing the task: %v", err)
	}
	restarted, err := ackedHello(t, setup.Stream, shimwire.Hello2{BootToken: setup.Boot})
	if err != nil {
		return fmt.Errorf("the same worker could not reconnect to the restarted daemon: %w", err)
	}
	streamErrors := make(chan error, 1)
	restarted.serve(func() { streamErrors <- nativePushRestartServeTurn(restarted) })
	if err := output.Encode(nativePushRestartFrame{Stage: "reconnected", Start: &start}); err != nil {
		return err
	}
	testwait.WithinPolling(t, time.Minute, testwait.Poll, "the pre-report restart observations to finish", func() bool {
		select {
		case err := <-streamErrors:
			t.Fatalf("the reconnected worker could not remain in the original turn: %v", err)
		default:
		}
		if _, err := os.Stat(setup.Gate); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				t.Fatal(err)
			}
			return true
		}
		return false
	})

	localBranch := git.Run(checkout, "git", "symbolic-ref", "--short", "HEAD")
	localHead := git.Run(checkout, "git", "rev-parse", "HEAD")
	remote := git.Run(checkout, "git", "ls-remote", "--exit-code", "origin", ref)
	if localBranch != brief.Branch || localHead != head || remote != head+"\t"+ref {
		return fmt.Errorf("the original checkout no longer matches its published ref: %s at %s, origin %q", localBranch, localHead, remote)
	}
	transport, err := composedRoleTransport(setup.Broker, setup.Session, os.Getenv)
	if err != nil {
		return err
	}
	client.Transport = transport
	facts := report.Submission{Launch: start.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "Published " + localBranch, Commit: localHead, Body: `{}`}}
	key, err := dispatch.ForwardReportKey(start.Issue, start.Attempt, facts)
	if err != nil {
		return err
	}
	select {
	case err := <-streamErrors:
		return fmt.Errorf("the reconnected turn ended before the worker submitted its report: %w", err)
	default:
	}
	path := "/api/v2/issues/" + start.Issue + "/runs/" + start.Attempt + "/reports"
	status, body := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(req *http.Request) {
		req.Header.Set("Idempotency-Key", key)
	})
	var receipt report.Receipt
	if status != http.StatusOK || json.Unmarshal(body, &receipt) != nil {
		return fmt.Errorf("PUT %s for the original worker returned HTTP %d: %s", path, status, body)
	}
	if err := restarted.writer.WriteFrame(shimwire.AgentEnd{}); err != nil {
		return err
	}
	return output.Encode(nativePushRestartFrame{Stage: "reported", Start: &start, Binding: binding, RequestKey: key,
		Branch: localBranch, Head: localHead, Receipt: &receipt})
}

func nativePushRestartServeTurn(stream *shim) error {
	for {
		line, err := stream.lines.ReadBytes('\n')
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch got := frame.(type) {
		case shimwire.NegotiateProtocol:
			err = stream.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			err = stream.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeGetState,
				Success: true, Data: json.RawMessage(`{"isStreaming":true}`)})
		case shimwire.Prompt:
			return fmt.Errorf("the held worker received another prompt during its original task: %s", got.DeliveryID)
		}
		if err != nil {
			return err
		}
	}
}

func nativePushRestartHooks(t *testing.T, bare string) string {
	t.Helper()
	const hook = `#!/bin/sh
set -eu
ancestry=
pid=$$
while [ "$pid" -gt 0 ] && [ -r "/proc/$pid/stat" ]; do
    IFS= read -r stat < "/proc/$pid/stat" || break
    set -- ${stat##*) }
    ancestry="$ancestry $pid:${20}"
    pid=$2
done
while read -r old new ref; do
    printf '%s %s %s %s%s\n' "${0##*/}" "$old" "$new" "$ref" "$ancestry" >> worker-push-restart.receive
done
`
	for _, name := range []string{"pre-receive", "post-receive"} {
		if err := os.WriteFile(filepath.Join(bare, "hooks", name), []byte(hook), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(bare, "worker-push-restart.receive")
}

func verifyNativePushRestartTrace(trace, branch, head, worker, fixture string) error {
	lines := strings.Split(strings.TrimSpace(trace), "\n")
	if len(lines) != 2 {
		return fmt.Errorf("want one receive attempt and one accepted update, got %q", trace)
	}
	for i, stage := range []string{"pre-receive", "post-receive"} {
		fields := strings.Fields(lines[i])
		if len(fields) < 5 || fields[0] != stage || fields[1] != strings.Repeat("0", len(head)) || fields[2] != head || fields[3] != "refs/heads/"+branch {
			return fmt.Errorf("%s did not record creation of %s at %s: %q", stage, branch, head, lines[i])
		}
		nearest := slices.IndexFunc(fields[4:], func(identity string) bool { return identity == worker || identity == fixture })
		if nearest < 0 || fields[4+nearest] != worker || !slices.Contains(fields[5+nearest:], fixture) {
			return fmt.Errorf("%s did not record the exact worker process %s beneath fixture process %s: %q", stage, worker, fixture, lines[i])
		}
	}
	return nil
}
