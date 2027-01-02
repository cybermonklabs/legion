//go:build e2e

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedWorkerInput struct {
	Stream, Daemon, Dispatch, Broker string
	Boot, Session, SessionFile       string
	Claim                            claim.Token
	Generation                       uint64
	ReadCheckout                     bool
	CaptureBrief                     bool
}

type composedWorkerStart struct {
	PID                 int         `json:"pid"`
	StartTicks          uint64      `json:"start_ticks"`
	Claim               claim.Token `json:"claim"`
	Generation          uint64      `json:"generation"`
	TeamIssue           string      `json:"team_issue"`
	Issue               string      `json:"issue"`
	Task                string      `json:"task"`
	Attempt             string      `json:"attempt"`
	Launch              uint64      `json:"launch"`
	BindingID           string      `json:"binding_id,omitempty"`
	Session             string      `json:"session"`
	Delivery            string      `json:"delivery"`
	Checkout            string      `json:"checkout,omitempty"`
	ChangedArchiveScope bool        `json:"changed_archive_scope,omitempty"`
}

const composedWorkerObservationsFD = 3

type composedWorker struct {
	start   composedWorkerStart
	input   *json.Encoder
	output  *json.Decoder
	logPath string
	reused  bool
	brief   string
}

type composedWorkerOutput struct {
	mu     sync.Mutex
	reader io.Reader
}

func (o *composedWorkerOutput) Read(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.reader.Read(p)
}

type composedWorkerReportInput struct {
	Facts                                   report.Facts
	ReportCheckout                          bool
	RefusalProbes                           []report.Facts
	Edit                                    *composedCheckoutEdit
	Replay                                  bool
	AwaitNextTask                           bool
	ExpectClosedStream                      bool
	WaitForStop                             bool
	OtherSession, OtherSubject, OtherKeyDir string
	Review                                  *composedWorkerReviewInput
}

type composedCheckoutEdit struct {
	Path, Contents string
	Commit         bool
	PushBranch     string
}

type composedWorkerReviewInput struct {
	GitHub, Path string
	Head, Body   string
}

type composedWorkerRefusal struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Session string `json:"session"`
	Detail  string `json:"error"`
}

type composedWorkerMessage struct {
	Start          *composedWorkerStart    `json:"start,omitempty"`
	ReportKey      string                  `json:"report_key,omitempty"`
	Receipt        *report.Receipt         `json:"receipt,omitempty"`
	ProbeResponses []composedWorkerRefusal `json:"probe_responses,omitempty"`
	ReplayReceipt  *report.Receipt         `json:"replay_receipt,omitempty"`
	Refusal        *composedWorkerRefusal  `json:"refusal,omitempty"`
	Review         *githubReviewAnswer     `json:"review,omitempty"`
	Error          string                  `json:"error,omitempty"`
	Checkout       string                  `json:"checkout,omitempty"`
	Brief          string                  `json:"brief,omitempty"`
}

type composedWorkerRuntime struct {
	*fake.Runtime
	mu            sync.Mutex
	processes     map[composedProcessKey]*composedProcess
	launches      []*composedLaunch
	taskCopiesPod *tasksPod
	openTaskCopy  func(runtime.SpawnSpec) string
	podLaunch     sync.Mutex
}

type composedLaunch struct {
	method      string
	spec        runtime.SpawnSpec
	sourceIssue string
	teamIssue   string
	task        string
	attempt     string
	teamRun     string
	locator     runtime.Locator
}

type composedProcessKey struct {
	claim       claim.Token
	runtime     string
	incarnation string
}

type composedProcess struct {
	generation uint64
	child      *composedChild
	stopping   bool
	stopped    bool
}

type composedChild struct {
	command *exec.Cmd
	done    chan struct{}
	waitErr error
	killed  atomic.Bool
}

func newComposedWorkerRuntime(rt *fake.Runtime) *composedWorkerRuntime {
	return &composedWorkerRuntime{Runtime: rt, processes: make(map[composedProcessKey]*composedProcess)}
}

func (r *composedWorkerRuntime) SupportsTaskWorktrees() bool { return r.openTaskCopy != nil }

func composedProcessOf(loc runtime.Locator) composedProcessKey {
	return composedProcessKey{claim: loc.Claim, runtime: string(loc.Runtime), incarnation: loc.Incarnation}
}

func (r *composedWorkerRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.taskCopiesPod != nil {
		r.podLaunch.Lock()
		defer r.podLaunch.Unlock()
		loc, err := r.taskCopiesPod.launch("Spawn", spec)
		if err != nil {
			return runtime.Locator{}, err
		}
		r.ScriptSpawn(fake.SpawnResult{Locator: loc})
	}
	launch := r.recordLaunch(ctx, "Spawn", spec)
	loc, err := r.Runtime.Spawn(ctx, spec)
	return r.rememberProcess(launch, loc, err)
}

func (r *composedWorkerRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.taskCopiesPod != nil {
		r.podLaunch.Lock()
		defer r.podLaunch.Unlock()
		loc, err := r.taskCopiesPod.launch("Resume", spec)
		if err != nil {
			return runtime.Locator{}, err
		}
		r.ScriptResume(fake.SpawnResult{Locator: loc})
	}
	launch := r.recordLaunch(ctx, "Resume", spec)
	loc, err := r.Runtime.Resume(ctx, previous, spec)
	return r.rememberProcess(launch, loc, err)
}

func (r *composedWorkerRuntime) recordLaunch(ctx context.Context, method string, spec runtime.SpawnSpec) *composedLaunch {
	launch := &composedLaunch{method: method, spec: spec, sourceIssue: spec.Issue}
	if task, ok := taskLaunchFrom(ctx); ok {
		launch.sourceIssue, launch.teamIssue = task.Snapshot.Issue, task.WorkerIssue
		for _, a := range task.Snapshot.Attempts {
			if !a.Current || a.Definition.ID != task.Definition.ID || a.Definition.BlockID != task.Definition.BlockID {
				continue
			}
			if launch.attempt != "" {
				launch.task, launch.attempt, launch.teamRun = "", "", ""
				break
			}
			launch.task, launch.attempt, launch.teamRun = a.TaskKey, a.ID, a.TeamRun
		}
	}
	r.mu.Lock()
	r.launches = append(r.launches, launch)
	r.mu.Unlock()
	return launch
}

func (r *composedWorkerRuntime) rememberProcess(launch *composedLaunch, loc runtime.Locator, err error) (runtime.Locator, error) {
	if err == nil {
		r.mu.Lock()
		launch.locator = loc
		r.processes[composedProcessOf(loc)] = &composedProcess{generation: launch.spec.Generation}
		r.mu.Unlock()
	}
	return loc, err
}

func (r *composedWorkerRuntime) launchesFor(issue string) []composedLaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	var launches []composedLaunch
	for _, launch := range r.launches {
		if launch.sourceIssue == issue {
			launches = append(launches, *launch)
		}
	}
	return launches
}

func (r *composedWorkerRuntime) startWorker(ctx context.Context, spec runtime.SpawnSpec, command *exec.Cmd) (*composedChild, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	loc, found, err := r.Runtime.FindTaskProcess(ctx, spec.Claim, spec.Generation)
	if err != nil {
		return nil, err
	}
	p := r.processes[composedProcessOf(loc)]
	if !found || p == nil || p.generation != spec.Generation || p.stopping || p.child != nil {
		return nil, fmt.Errorf("the fixture cannot start a process for %s generation %d", spec.Claim, spec.Generation)
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	child := &composedChild{command: command, done: make(chan struct{})}
	p.child = child
	go func() {
		child.waitErr = command.Wait()
		close(child.done)
	}()
	return child, nil
}

func (r *composedWorkerRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	return r.stopProcess(ctx, loc, 0)
}

func (r *composedWorkerRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if generation == 0 {
		return errors.New("the fixture needs the recorded task process generation")
	}
	return r.stopProcess(ctx, loc, generation)
}

func (r *composedWorkerRuntime) stopProcess(ctx context.Context, loc runtime.Locator, generation uint64) error {
	r.mu.Lock()
	p := r.processes[composedProcessOf(loc)]
	if p == nil || generation != 0 && p.generation != generation {
		r.mu.Unlock()
		return fmt.Errorf("the fixture did not launch %s incarnation %s at the requested generation", loc.Claim, loc.Incarnation)
	}
	if p.stopped {
		r.mu.Unlock()
		return nil
	}
	p.stopping = true
	child := p.child
	r.mu.Unlock()

	if child != nil {
		if err := child.stop(ctx); err != nil {
			return err
		}
	}
	if err := r.Runtime.Stop(ctx, loc); err != nil {
		return err
	}
	r.mu.Lock()
	p.stopped = true
	r.mu.Unlock()
	return nil
}

func (r *composedWorkerRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	observed, err := r.Runtime.Probe(ctx, loc)
	if err != nil {
		return observed, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.processes[composedProcessOf(loc)]; p != nil {
		switch {
		case p.stopped:
			observed.Kind = runtime.Gone
		case p.child != nil && (observed.Kind == runtime.Gone || observed.Kind == runtime.NotRecordedProcess):
			observed.Kind = runtime.Uncertain
		}
	}
	return observed, nil
}

func (c *composedChild) stop(ctx context.Context) error {
	select {
	case <-c.done:
	default:
		err := c.command.Process.Kill()
		if err == nil {
			c.killed.Store(true)
		} else if !errors.Is(err, os.ErrProcessDone) {
			return err
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		if c.command.ProcessState == nil {
			return fmt.Errorf("the fixture did not observe pid %d exit: %v", c.command.Process.Pid, c.waitErr)
		}
		return nil
	}
}

func TestComposedWorkerRuntimeProvesOnlyTheStoppedGeneration(t *testing.T) {
	ctx := testwait.Context(t)
	rt := newComposedWorkerRuntime(fake.NewRuntime())
	spawn := func(generation uint64) (runtime.SpawnSpec, runtime.Locator) {
		t.Helper()
		spec := runtime.SpawnSpec{Claim: "legion-other-other-1-planner", Generation: generation}
		loc, err := rt.Spawn(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return spec, loc
	}
	start := func(spec runtime.SpawnSpec) *composedChild {
		t.Helper()
		cmd := exec.Command("/bin/sleep", "600")
		child, err := rt.startWorker(ctx, spec, cmd)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-child.done
		})
		return child
	}
	check := func(loc runtime.Locator, want runtime.ObservationKind) {
		t.Helper()
		read, err := rt.Probe(ctx, loc)
		if err != nil || read.Kind != want {
			t.Fatalf("probe for %s incarnation %s = %s (%v), want %s", loc.Claim, loc.Incarnation, read.Kind, err, want)
		}
	}
	simulatedSpec, simulated := spawn(1)
	targetSpec, target := spawn(2)
	targetWorker := start(targetSpec)
	otherSpec, other := spawn(3)
	otherWorker := start(otherSpec)
	otherPID := otherWorker.command.Process.Pid
	otherTicks, running, err := startTicks(otherPID)
	if err != nil || !running || otherTicks == 0 {
		t.Fatalf("unrelated worker %d was not running before the stop: %v", otherPID, err)
	}

	check(simulated, runtime.Alive)
	refused := errors.New("fixture stop refusal")
	rt.FailStop(refused)
	if err := rt.StopTaskScope(ctx, simulated, simulatedSpec.Generation); !errors.Is(err, refused) {
		t.Fatalf("simulated scope stop got %v, want %v", err, refused)
	}
	check(simulated, runtime.Alive)
	rt.FailStop(nil)
	if err := rt.StopTaskScope(ctx, simulated, simulatedSpec.Generation); err != nil {
		t.Fatal(err)
	}
	check(simulated, runtime.Gone)
	check(target, runtime.Alive)
	if err := rt.StopTaskScope(ctx, target, otherSpec.Generation); err == nil {
		t.Fatal("the runtime accepted a different recorded generation")
	}
	check(target, runtime.Alive)
	if err := rt.StopTaskScope(ctx, target, targetSpec.Generation); err != nil {
		t.Fatal(err)
	}
	select {
	case <-targetWorker.done:
		if targetWorker.command.ProcessState == nil {
			t.Fatal("the recorded worker was not reaped")
		}
	default:
		t.Fatal("the scope stop returned before the recorded worker exited")
	}
	check(target, runtime.Gone)
	check(other, runtime.Alive)
	gotTicks, running, err := startTicks(otherPID)
	if err != nil || !running || gotTicks != otherTicks {
		t.Fatalf("the unrelated worker %d changed after the stop: ticks %d, running %t, error %v", otherPID, gotTicks, running, err)
	}
}

func (f *composedOutside) worker(r *personHandoverRig, issue string, role claim.Role, excluding ...claim.Token) composedWorker {
	f.t.Helper()
	return f.workerFor(r, issue, role, "", excluding...)
}

func (f *composedOutside) workerFor(r *personHandoverRig, issue string, role claim.Role, task string, excluding ...claim.Token) composedWorker {
	f.t.Helper()
	return f.workerForTask(r, issue, role, task, false, excluding...)
}

func (f *composedOutside) workerForTask(r *personHandoverRig, issue string, role claim.Role, task string, worktree bool, excluding ...claim.Token) composedWorker {
	f.t.Helper()
	return f.workerForTaskAfter(r, issue, role, task, worktree, 0, excluding...)
}

func (f *composedOutside) workerForTaskAfter(r *personHandoverRig, issue string, role claim.Role, task string, worktree bool, generation uint64, excluding ...claim.Token) composedWorker {
	f.t.Helper()
	launch, bound := f.awaitLaunch(r, issue, "the daemon's "+string(role)+" process start for "+issue, func(candidate composedLaunch) bool {
		return candidate.spec.Generation > generation && candidate.spec.Role == role &&
			(task == "" || task == candidate.task) && !slices.Contains(excluding, candidate.spec.Claim)
	})
	session := cmp.Or(launch.spec.ResumeSessionID, launch.spec.ResumeSession)
	if session == "" {
		session = "composed-" + uuid.NewString()
	}
	return f.connectWorker(r, launch.spec, bound, session, worktree)
}

func (f *composedOutside) awaitLaunch(r *personHandoverRig, issue, what string, wanted func(composedLaunch) bool) (composedLaunch, store.SavedTaskLaunch) {
	f.t.Helper()
	ctx := f.t.Context()
	built := f.streams[r]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	var launch composedLaunch
	var bound store.SavedTaskLaunch
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, what, func() bool {
		for _, candidate := range f.workerRuntimes[r].launchesFor(issue) {
			if !wanted(candidate) || candidate.locator.Incarnation == "" || candidate.task == "" || candidate.attempt == "" {
				continue
			}
			saved, found, err := launchStore.LatestTaskLaunch(ctx, issue, candidate.task, candidate.attempt)
			if err != nil {
				f.t.Fatal(err)
			}
			if found && saved.EndedAt == nil && saved.TeamRun == candidate.teamRun &&
				saved.Claim == candidate.spec.Claim && saved.ProcessGeneration == candidate.spec.Generation &&
				saved.ProcessLocator != nil && composedProcessOf(*saved.ProcessLocator) == composedProcessOf(candidate.locator) {
				launch, bound = candidate, saved
				return true
			}
		}
		return false
	})
	physical, ok := launch.spec.Claim.Issue()
	if !ok || physical != launch.spec.Issue || physical != launch.teamIssue || !claim.KeyOfProject(r.cfg.Project, physical) || launch.spec.BootToken == "" {
		f.t.Fatalf("the launch for %s/%s has claim %s in %s, want the executing issue %s in %s",
			issue, launch.task, launch.spec.Claim, launch.spec.Issue, launch.teamIssue, r.cfg.Project)
	}
	return launch, bound
}

func (f *composedOutside) registerRole(r *personHandoverRig, session string, generation uint64) *rigRole {
	f.t.Helper()
	fixture := &dispatchBrokerRig{t: f.t, dir: f.t.TempDir()}
	role := fixture.newRole("worker", session, uuid.NewString())
	account, registrar := ciphertest.DelegationAccount, ciphertest.DelegationDaemonAccount
	if r == f.other {
		account, registrar = ciphertest.DelegationOtherAccount, ciphertest.DelegationOtherDaemonAccount
	}
	status, answer := f.broker.RegisterDelegationSubject(f.t, ciphertest.DelegationSubject{
		Session: session, Account: account, Registrar: registrar, PodUID: role.pod, Key: role.key, Generation: int64(generation),
	})
	if status != http.StatusOK {
		f.t.Fatalf("register worker at its real broker: HTTP %d %s", status, answer)
	}
	role.writeSubject(f.t, f.broker.MintSubjectToken(f.t, account, role.pod))
	return role
}

func (f *composedOutside) connectWorker(r *personHandoverRig, launch runtime.SpawnSpec, bound store.SavedTaskLaunch, session string, worktree bool) composedWorker {
	f.t.Helper()
	label, sessionFile := session, ""
	if session == launch.ResumeSessionID {
		label, sessionFile = fmt.Sprintf("%s-%d", session, launch.Generation), launch.ResumeSessionFile
	}
	role := f.registerRole(r, session, launch.Generation)
	binary, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestComposedWorkflowWorkerProcess$")
	command.Dir = role.home
	if open := f.workerRuntimes[r].openTaskCopy; worktree && open != nil {
		command.Dir = open(launch)
	} else if worktree {
		if launch.Repository.String() != composedSourceRepo {
			f.t.Fatalf("launch %s/%s did not request the source repository: got %s",
				bound.Task, bound.Attempt, launch.Repository)
		}
		revision := launch.ReviewHead
		if revision == "" {
			if launch.DefaultBranch == "" {
				f.t.Fatalf("launch %s/%s named neither an assigned revision nor a default branch", bound.Task, bound.Attempt)
			}
			revision = "refs/heads/" + launch.DefaultBranch
		}
		command.Dir = filepath.Join(role.home, "checkout")
		fixturegit.Isolated(f.t, role.home).Run(role.home, "git", "--git-dir="+f.gitHome.Dir(),
			"worktree", "add", "--detach", command.Dir, revision)
	}
	command.Env = append(os.Environ(), "LEGION_E2E_COMPOSED_WORKER=1", "HOME="+role.home,
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+role.subject, cipherclient.KeyDirVar+"="+role.keyDir)
	logPath := filepath.Join(composedEvidence(f.t), f.name+"-worker-"+label+".log")
	log := evidenceFile(f.t, logPath)
	command.Stdout, command.Stderr = log, log
	observationsPath := filepath.Join(composedEvidence(f.t), f.name+"-worker-"+label+".observations")
	rawObservations := evidenceFile(f.t, observationsPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	observations, workerOutput, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		f.t.Fatal(err)
	}
	command.ExtraFiles = []*os.File{workerOutput}
	child, err := f.workerRuntimes[r].startWorker(f.t.Context(), launch, command)
	_ = workerOutput.Close()
	if err != nil {
		_ = observations.Close()
		_ = stdin.Close()
		f.t.Fatal(err)
	}
	output := &composedWorkerOutput{reader: io.TeeReader(observations, rawObservations)}
	f.t.Cleanup(func() {
		defer observations.Close()
		drained := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, output)
			drained <- err
		}()
		_ = stdin.Close()
		select {
		case <-child.done:
			if child.waitErr != nil && !child.killed.Load() && !f.t.Failed() {
				f.t.Errorf("worker %s (%d) failed: %v", session, command.Process.Pid, child.waitErr)
			}
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-child.done
			f.t.Errorf("worker %s (%d) did not exit after its input closed", session, command.Process.Pid)
		}
		if err := <-drained; err != nil && !f.t.Failed() {
			f.t.Errorf("could not finish recording the worker's observations to %s: %v", observationsPath, err)
		}
	})
	f.streams[r].mu.Lock()
	stream := f.streams[r].address
	launchStore := f.streams[r].store
	f.streams[r].mu.Unlock()
	worker := composedWorker{input: json.NewEncoder(stdin), output: json.NewDecoder(output), logPath: logPath}
	if err := worker.input.Encode(composedWorkerInput{
		Stream: stream, Daemon: r.d.base, Dispatch: f.origin, Broker: f.broker.URL, Boot: launch.BootToken,
		Session: session, SessionFile: cmp.Or(sessionFile, filepath.Join(role.home, session+".jsonl")), Claim: launch.Claim, Generation: launch.Generation,
		ReadCheckout: worktree, CaptureBrief: f.workerRuntimes[r].taskCopiesPod != nil,
	}); err != nil {
		f.t.Fatal(err)
	}
	message := worker.read(f.t)
	if start := message.Start; start == nil || start.PID != command.Process.Pid || start.Session != session ||
		start.Claim != launch.Claim || start.Generation != launch.Generation || start.TeamIssue != launch.Issue ||
		start.Issue != bound.Issue || start.Task != bound.Task || start.Attempt != bound.Attempt || start.Launch != bound.Launch ||
		start.BindingID != bound.BindingID || start.Delivery == "" {
		f.t.Fatalf("process %d for %s received %+v, want %s/%s attempt %s launch %d under session %s",
			command.Process.Pid, launch.Claim, start, bound.Issue, bound.Task, bound.Attempt, bound.Launch, session)
	}
	registered, err := launchStore.ReadTaskLaunch(f.t.Context(), bound.TaskLaunch, bound.TeamRun)
	if err != nil || registered.Session != session || registered.BindingID != bound.BindingID || registered.ProcessGeneration != launch.Generation {
		f.t.Fatalf("the original launch did not record worker session %s: %+v (%v)", session, registered, err)
	}
	worker.start = *message.Start
	worker.brief = message.Brief
	ticks, _, err := startTicks(command.Process.Pid)
	if err != nil || ticks == 0 {
		f.t.Fatalf("UNKNOWN: worker PID %d disappeared before its process observation: %v", command.Process.Pid, err)
	}
	worker.start.StartTicks = ticks
	composedCapture(f.t, f.name+"-start-"+label+".json", worker.start)
	return worker
}

func (w composedWorker) read(t *testing.T) composedWorkerMessage {
	t.Helper()
	read := make(chan struct {
		message composedWorkerMessage
		err     error
	}, 1)
	go func() {
		var msg composedWorkerMessage
		err := w.output.Decode(&msg)
		read <- struct {
			message composedWorkerMessage
			err     error
		}{msg, err}
	}()
	select {
	case result := <-read:
		if result.err != nil || result.message.Error != "" {
			t.Fatalf("UNKNOWN: worker observation: %s (%v). %s", result.message.Error, result.err, w.printed())
		}
		return result.message
	case <-time.After(time.Minute):
		t.Fatalf("UNKNOWN: timed out reading the worker process's observation. %s", w.printed())
	}
	return composedWorkerMessage{}
}

func (w composedWorker) printed() string {
	log, err := os.ReadFile(w.logPath)
	if err != nil {
		return fmt.Sprintf("What the worker printed is unknown: %v", err)
	}
	return fmt.Sprintf("The worker printed:\n%s", log)
}

func (f *composedOutside) report(w composedWorker, facts report.Facts, other ...*rigRole) report.Receipt {
	f.t.Helper()
	input := composedWorkerReportInput{Facts: facts}
	if len(other) > 0 {
		input.OtherSession, input.OtherSubject, input.OtherKeyDir = other[0].session, other[0].subject, other[0].keyDir
	}
	return f.submitWorkerReport(w, input)
}

func (w composedWorker) editCheckout(t *testing.T, path, contents string, commit bool) string {
	t.Helper()
	return w.changeCheckout(t, composedCheckoutEdit{Path: path, Contents: contents, Commit: commit})
}

func (w composedWorker) changeCheckout(t *testing.T, edit composedCheckoutEdit) string {
	t.Helper()
	if err := w.input.Encode(composedWorkerReportInput{Edit: &edit}); err != nil {
		t.Fatal(err)
	}
	head := w.read(t).Checkout
	if head == "" {
		t.Fatalf("worker %s did not report its checkout after editing %s", w.start.Session, edit.Path)
	}
	return head
}

func (f *composedOutside) submitWorkerReport(w composedWorker, input composedWorkerReportInput) report.Receipt {
	f.t.Helper()
	if err := w.input.Encode(input); err != nil {
		f.t.Fatal(err)
	}
	message := w.read(f.t)
	if input.OtherSession != "" {
		if message.Refusal == nil || message.Refusal.Status != http.StatusForbidden ||
			message.Refusal.Code != "RUN_REPORT_FORBIDDEN" || message.Refusal.Session != input.OtherSession {
			f.t.Fatal("the wrong-claim report did not receive a refusal under its distinct session")
		}
		composedCapture(f.t, f.name+"-stale-completion.json", message.Refusal)
	}
	if len(message.ProbeResponses) != len(input.RefusalProbes) {
		f.t.Fatalf("the bound worker sent %d revision controls and got %d responses", len(input.RefusalProbes), len(message.ProbeResponses))
	}
	for i, response := range message.ProbeResponses {
		if response.Status != http.StatusBadRequest || response.Code != "RUN_REPORT_INPUT" ||
			response.Session != w.start.Session || !strings.Contains(response.Detail, "the check report must name the commit bound to this launch") {
			f.t.Fatalf("Dispatch's response to bound report at %s: %+v", input.RefusalProbes[i].Commit, response)
		}
		composedCapture(f.t, fmt.Sprintf("%s-revision-refusal-%d.json", f.name, i), struct {
			Worker   composedWorkerStart
			Commit   string
			Response composedWorkerRefusal
		}{w.start, input.RefusalProbes[i].Commit, response})
	}
	reply := message.Receipt
	if reply == nil {
		f.t.Fatal("the receiver did not return a report")
	}
	facts := reply.Facts
	if input.ReportCheckout {
		if input.Facts.Commit != "" || facts.Commit == "" {
			f.t.Fatal("the checkout report must have a commit supplied only by the worker")
		}
		facts.Commit = ""
	}
	if !reply.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) ||
		!facts.SameAs(input.Facts) || reply.Status != report.Accepted {
		f.t.Fatalf("worker's report did not keep the observed attempt, launch, session and submitted facts: %+v", reply)
	}
	if input.Replay {
		replayed := message.ReplayReceipt
		if replayed == nil || !replayed.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) ||
			replayed.ID != reply.ID || !replayed.Facts.SameAs(reply.Facts) || replayed.Status != report.Accepted || message.ReportKey == "" {
			f.t.Fatalf("report replay under key %q did not return the original active-worker receipt: %+v", message.ReportKey, replayed)
		}
		composedCapture(f.t, f.name+"-report-replay-"+w.start.Session+".json", replayed)
		f.t.Logf("Dispatch replayed worker %s's original receipt %s under key %s", w.start.Session, reply.ID, message.ReportKey)
	}
	reportName := f.name + "-report-" + w.start.Session
	if w.reused {
		reportName += "-" + w.start.Attempt
	}
	composedCapture(f.t, reportName+".json", reply)
	if input.OtherSession != "" || input.Replay {
		f.assertSingleWorkerReport(reportName, *reply)
	}
	return *reply
}

func (f *composedOutside) assertSingleWorkerReport(evidence string, receipt report.Receipt) {
	f.t.Helper()
	ctx := f.t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pool.Close()
	var count int
	var id, body string
	err = pool.QueryRow(ctx, `select count(*) over (), r.id::text, coalesce(h.body, r.historical_body, '')
		from workflow_run_reports r left join handoffs h on h.id = r.handoff_id
		where r.issue_key = $1 and r.run_id = $2::uuid`, receipt.Issue, receipt.Run).Scan(&count, &id, &body)
	if err != nil || count != 1 || id != receipt.ID || body != receipt.Body {
		f.t.Fatalf("Dispatch must keep only original receipt %s with its exact body for %s/%s: %d rows, ID %q, body %q (%v)",
			receipt.ID, receipt.Issue, receipt.Run, count, id, body, err)
	}
	event := scratchEvent{Type: report.Event}
	var exact bool
	err = pool.QueryRow(ctx, `select count(*) over (), id, seq, actor, payload,
		payload = jsonb_build_object('run', $3::text, 'receipt', $4::text)
		from events where issue_key = $1 and type = $2 and (payload->>'run' = $3 or payload->>'receipt' = $4)`,
		receipt.Issue, report.Event, receipt.Run, receipt.ID).Scan(&count, &event.ID, &event.Seq, &event.Actor, &event.Payload, &exact)
	if err != nil || count != 1 || event.ID == 0 || !exact || event.Actor != (scratchActor{Kind: "session", ID: receipt.Session}) {
		f.t.Fatalf("receipt %s must have one exact acceptance event by %s on %s: %d events, matched %+v (%v)",
			receipt.ID, receipt.Session, receipt.Issue, count, event, err)
	}
	composedCapture(f.t, evidence+"-accepted-event.json", event)
}

func (f *composedOutside) nextWorkerDelivery(worker composedWorker) composedWorker {
	f.t.Helper()
	start := worker.read(f.t).Start
	old := worker.start
	if start == nil || start.PID != old.PID || start.Session != old.Session || start.Claim != old.Claim ||
		start.Generation != old.Generation || start.Issue != old.Issue || start.Task != old.Task ||
		start.Attempt == old.Attempt || start.Delivery == old.Delivery {
		f.t.Fatalf("the existing worker did not get a new delivery for its returned task: previous %+v, next %+v", old, start)
	}
	start.StartTicks = old.StartTicks
	worker.start, worker.reused = *start, true
	composedCapture(f.t, f.name+"-reused-start-"+start.Attempt+".json", start)
	return worker
}

func (f *composedOutside) restartedWorker(r *personHandoverRig, prior composedWorker, head string) composedWorker {
	f.t.Helper()
	old := prior.start
	launch, bound := f.awaitLaunch(r, old.Issue, "another process of "+string(old.Claim), func(candidate composedLaunch) bool {
		return candidate.spec.Claim == old.Claim && candidate.spec.Generation > old.Generation
	})
	if launch.spec.ResumeSessionID != old.Session || launch.spec.ReviewHead != head {
		f.t.Fatalf("process %d of %s goes on with session %q at review head %q, want %s and %s",
			launch.spec.Generation, old.Claim, launch.spec.ResumeSessionID, launch.spec.ReviewHead, old.Session, head)
	}
	worker := f.connectWorker(r, launch.spec, bound, old.Session, false)
	if start := worker.start; start.PID == old.PID || start.Task != old.Task || start.Attempt == old.Attempt || start.Delivery == old.Delivery {
		f.t.Fatalf("the restarted worker did not get a new delivery for its returned task: previous %+v, next %+v", old, start)
	}
	worker.reused = true
	return worker
}

func TestComposedWorkflowWorkerProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_E2E_COMPOSED_WORKER") == "" {
		t.Skip("the composed driver starts this worker only after a daemon launch")
	}
	output := json.NewEncoder(os.NewFile(composedWorkerObservationsFD, "worker observations"))
	if err := composedWorkerProcess(t, output); err != nil {
		_ = output.Encode(composedWorkerMessage{Error: err.Error()})
		t.Fail()
	}
}

func composedWorkerProcess(t *testing.T, output *json.Encoder) error {
	input := json.NewDecoder(os.Stdin)
	var setup composedWorkerInput
	if err := input.Decode(&setup); err != nil {
		return err
	}
	stream := dialShim(t, setup.Stream, setup.Boot)
	client := &http.Client{Timeout: 20 * time.Second}
	daemon := func(path string, body any, out any, want int) error {
		status, answer := dispatchAnswerWithClient(t, client, setup.Daemon, http.MethodPost, path, body, func(*http.Request) {})
		if status != want {
			return fmt.Errorf("worker %s got HTTP %d on %s, want %d", setup.Session, status, path, want)
		}
		if out != nil {
			return json.Unmarshal(answer, out)
		}
		return nil
	}
	var registration claim.RegisterResponse
	if err := daemon("/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: setup.Boot, SessionID: setup.Session, AgentID: setup.Session, OmpSessionFile: setup.SessionFile,
		PluginContract: api.DaemonAPIVersion(),
	}, &registration, http.StatusOK); err != nil {
		return err
	}
	if registration.ClaimToken != setup.Claim || registration.Generation != setup.Generation || registration.Secret == "" {
		return errors.New("worker registration identified a different launch")
	}
	teamIssue, ok := registration.ClaimToken.Issue()
	if !ok {
		return errors.New("the worker's registered claim does not name its executing team issue")
	}
	if err := daemon("/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: setup.Claim, SessionID: setup.Session, Secret: registration.Secret, Generation: setup.Generation,
	}, nil, http.StatusNoContent); err != nil {
		return err
	}
	git := func(args ...string) (string, error) {
		text, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("worker %s: git %v: %w: %s", setup.Session, args, err, text)
		}
		return strings.TrimSpace(string(text)), nil
	}
	checkoutHead := func() (string, error) { return git("rev-parse", "--verify", "HEAD") }
	editCheckout := func(edit *composedCheckoutEdit) error {
		if !setup.ReadCheckout || !filepath.IsLocal(edit.Path) {
			return fmt.Errorf("worker %s received checkout edit outside its assigned worktree: %q", setup.Session, edit.Path)
		}
		if err := os.WriteFile(edit.Path, []byte(edit.Contents), 0o600); err != nil {
			return err
		}
		if edit.Commit {
			if _, err := git("add", "--", edit.Path); err != nil {
				return err
			}
			if _, err := git("-c", "user.name=Worker", "-c", "user.email=worker@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "Keep local work", "--", edit.Path); err != nil {
				return err
			}
		}
		if edit.PushBranch != "" {
			if _, err := git("push", "--quiet", "origin", "HEAD:refs/heads/"+edit.PushBranch); err != nil {
				return err
			}
		}
		head, err := checkoutHead()
		if err != nil {
			return err
		}
		return output.Encode(composedWorkerMessage{Checkout: head})
	}
	var next bool
	runTask := func() error {
		next = false
		client := &http.Client{Timeout: 20 * time.Second}
		driverSpoke := make(chan struct{})
		go func() {
			defer close(driverSpoke)
			if !input.More() {
				_ = stream.conn.Close()
			}
		}()
		var prompt shimwire.Prompt
		for prompt.ID == "" {
			switch frame := stream.nextBefore(time.Time{}).(type) {
			case shimwire.NegotiateProtocol:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				stream.answerState(frame.ID, false)
			case shimwire.Prompt:
				if frame.TaskLaunch == nil && strings.HasPrefix(frame.DeliveryID, "relaunch:") {
					stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
					stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
					stream.send(shimwire.AgentEnd{})
					stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
					continue
				}
				prompt = frame
			}
		}
		launch := prompt.TaskLaunch
		if launch == nil || launch.Issue == "" || launch.Task == "" || launch.Attempt == "" || launch.Launch == 0 || prompt.DeliveryID == "" {
			return errors.New("the daemon prompt did not carry the original task launch")
		}
		var authorized api.ClaimTaskResponse
		if err := daemon("/legion/v1/claims/task", claim.TaskDeliveryRequest{
			BootCaller: claim.BootCaller{BootToken: setup.Boot}, Generation: setup.Generation,
			DeliveryID: prompt.DeliveryID, TaskLaunch: *launch,
		}, &authorized, http.StatusOK); err != nil {
			return err
		}
		if authorized.DeliveryID != prompt.DeliveryID {
			return errors.New("the daemon did not confirm the observed delivery")
		}
		stream.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		stream.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		start := composedWorkerStart{
			PID: os.Getpid(), Session: setup.Session, Delivery: prompt.DeliveryID,
			Claim: registration.ClaimToken, Generation: registration.Generation, TeamIssue: teamIssue,
			Issue: launch.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch,
			ChangedArchiveScope: strings.Contains(prompt.Message, frozenV3RecoveryInstructions),
		}
		binding, err := composedReportBinding(prompt.Message, start)
		if err != nil {
			return err
		}
		start.BindingID = binding
		if setup.ReadCheckout {
			checked, err := checkoutHead()
			if err != nil {
				return err
			}
			start.Checkout = checked
		}
		message := composedWorkerMessage{Start: &start}
		if setup.CaptureBrief {
			message.Brief = prompt.Message
		}
		if err := output.Encode(message); err != nil {
			return err
		}
		<-driverSpoke
		var submission composedWorkerReportInput
		for {
			submission = composedWorkerReportInput{}
			if err := input.Decode(&submission); errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			if submission.Edit != nil {
				if err := editCheckout(submission.Edit); err != nil {
					return err
				}
				continue
			}
			if submission.Review == nil {
				break
			}
			status, answer := dispatchAnswerWithClient(t, client, submission.Review.GitHub, http.MethodPost,
				submission.Review.Path, map[string]string{
					"commit_id": submission.Review.Head, "event": "APPROVE", "body": submission.Review.Body,
				}, func(request *http.Request) {
					request.Header.Set("Authorization", "Bearer "+workflowAppToken)
				})
			if status != http.StatusOK {
				return fmt.Errorf("worker %s could not approve %s: HTTP %d %s", setup.Session, submission.Review.Path, status, answer)
			}
			var review githubReviewAnswer
			if err := json.Unmarshal(answer, &review); err != nil {
				return fmt.Errorf("read the GitHub review posted by %s: %w", setup.Session, err)
			}
			if err := output.Encode(composedWorkerMessage{Review: &review}); err != nil {
				return err
			}
		}
		if submission.ReportCheckout {
			if !setup.ReadCheckout || submission.Facts.Commit != "" {
				return errors.New("the worker must supply the report revision from its own checkout")
			}
			head, err := checkoutHead()
			if err != nil {
				return err
			}
			submission.Facts.Commit = head
		}
		runPath := "/api/v2/issues/" + start.Issue + "/runs/" + start.Attempt
		path := runPath + "/reports"
		encodeReport := func(facts report.Facts) ([]byte, error) {
			return json.Marshal(report.Submission{Launch: start.Launch, BindingID: start.BindingID, Facts: facts})
		}
		payload, err := encodeReport(submission.Facts)
		if err != nil {
			return err
		}
		key := uuid.NewString()
		sendReport := func(payload []byte, key string) (int, http.Header, []byte, error) {
			ctx, cancel := replyContext(t)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, setup.Dispatch+path, bytes.NewReader(payload))
			if err != nil {
				return 0, nil, nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(dispatch.IdempotencyKeyHeader, key)
			res, err := client.Do(req)
			if err != nil {
				return 0, nil, nil, err
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			return res.StatusCode, res.Header, body, err
		}
		var refusal *composedWorkerRefusal
		if submission.OtherSession != "" {
			wrong, err := composedRoleTransport(setup.Broker, submission.OtherSession, getenvOf(map[string]string{
				cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
				cipherclient.MachineTokenFileVar: submission.OtherSubject, cipherclient.KeyDirVar: submission.OtherKeyDir,
			}))
			if err != nil {
				return err
			}
			client.Transport = wrong
			status, _, answer, err := sendReport(payload, key)
			if err != nil {
				return err
			}
			refusal = &composedWorkerRefusal{Status: status, Session: submission.OtherSession}
			if status != http.StatusForbidden || json.Unmarshal(answer, refusal) != nil || refusal.Code != "RUN_REPORT_FORBIDDEN" {
				return fmt.Errorf("stale-completion: wrong worker session got HTTP %d instead of an exact worker refusal: %s", status, answer)
			}
		}
		transport, err := composedRoleTransport(setup.Broker, setup.Session, os.Getenv)
		if err != nil {
			return err
		}
		client.Transport = transport
		if refusal != nil {
			status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodGet, runPath+"/report", nil, func(*http.Request) {})
			var missing composedWorkerRefusal
			if status != http.StatusNotFound || json.Unmarshal(answer, &missing) != nil || missing.Code != "RUN_REPORT_NOT_FOUND" {
				return fmt.Errorf("stale-completion: wrong worker write left a report or an unexpected read result: HTTP %d %s", status, answer)
			}
		}
		var probeResponses []composedWorkerRefusal
		for _, facts := range submission.RefusalProbes {
			probe, err := encodeReport(facts)
			if err != nil {
				return err
			}
			status, _, answer, err := sendReport(probe, uuid.NewString())
			if err != nil {
				return err
			}
			if status >= 200 && status < 300 {
				return fmt.Errorf("Dispatch accepted a bound report for %s/%s at the wrong revision %s: %s", start.Issue, start.Task, facts.Commit, answer)
			}
			outcome := composedWorkerRefusal{Session: setup.Session}
			if err := json.Unmarshal(answer, &outcome); err != nil {
				return fmt.Errorf("decode bound report HTTP %d response: %w", status, err)
			}
			outcome.Status = status
			probeResponses = append(probeResponses, outcome)
		}
		if len(probeResponses) != 0 {
			status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodGet, runPath+"/report", nil, func(*http.Request) {})
			var missing composedWorkerRefusal
			if status != http.StatusNotFound || json.Unmarshal(answer, &missing) != nil || missing.Code != "RUN_REPORT_NOT_FOUND" {
				return fmt.Errorf("revision controls left a report or an unexpected read result: HTTP %d %s", status, answer)
			}
		}
		status, headers, answer, err := sendReport(payload, key)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("worker's direct Dispatch report for %s/%s at %s got HTTP %d: %s", start.Issue, start.Task, strconv.FormatUint(start.Launch, 10), status, answer)
		}
		if headers.Get(dispatch.IdempotencyKeyHeader) != key || headers.Get(dispatch.IdempotencyReplayedHeader) != "" {
			return fmt.Errorf("worker %s did not receive a first report answer under key %s", setup.Session, key)
		}
		var receipt report.Receipt
		if err := json.Unmarshal(answer, &receipt); err != nil {
			return err
		}
		var replayed *report.Receipt
		if submission.Replay {
			status, headers, repeatedAnswer, err := sendReport(payload, key)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return fmt.Errorf("replay of worker %s's report for %s returned HTTP %d: %s", setup.Session, start.Attempt, status, repeatedAnswer)
			}
			if headers.Get(dispatch.IdempotencyKeyHeader) != key || headers.Get(dispatch.IdempotencyReplayedHeader) != "?1" ||
				!bytes.Equal(repeatedAnswer, answer) {
				return fmt.Errorf("worker %s's keyed replay did not return the original report answer under key %s: %s", setup.Session, key, repeatedAnswer)
			}
			var repeated report.Receipt
			if err := json.Unmarshal(repeatedAnswer, &repeated); err != nil {
				return err
			}
			replayed = &repeated
		}
		if submission.WaitForStop {
			if err := output.Encode(composedWorkerMessage{Receipt: &receipt, ReplayReceipt: replayed, ReportKey: key}); err != nil {
				return err
			}
			for {
				var action composedWorkerReportInput
				if err := input.Decode(&action); errors.Is(err, io.EOF) {
					return nil
				} else if err != nil {
					return err
				}
				if action.Edit == nil {
					return errors.New("a reported worker can only edit its checkout while it waits for stop")
				}
				if err := editCheckout(action.Edit); err != nil {
					return err
				}
			}
		}
		endErr := stream.writer.WriteFrame(shimwire.AgentEnd{})
		if submission.ExpectClosedStream {
			if !errors.Is(endErr, syscall.EPIPE) {
				return fmt.Errorf("the stopped daemon's old worker stream must refuse AgentEnd: %v", endErr)
			}
		} else if endErr != nil {
			return endErr
		} else if err := stream.writer.WriteFrame(shimwire.PromptResult{
			ID: prompt.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted,
		}); err != nil {
			return err
		}
		next = submission.AwaitNextTask
		return output.Encode(composedWorkerMessage{Receipt: &receipt, Refusal: refusal, ReplayReceipt: replayed, ReportKey: key, ProbeResponses: probeResponses})
	}
	for {
		if err := runTask(); err != nil || !next {
			return err
		}
	}
}

func composedReportBinding(prompt string, start composedWorkerStart) (string, error) {
	_, object, found := strings.Cut(prompt, "Task report identity: ")
	if !found {
		return "", errors.New("worker brief did not supply Task report identity")
	}
	var proof reportTaskIdentity
	if err := json.NewDecoder(strings.NewReader(object)).Decode(&proof); err != nil ||
		proof.Run != start.Attempt || proof.Launch != start.Launch || uuid.Validate(proof.BindingID) != nil ||
		(proof.Issue != "" && start.Issue != "" && proof.Issue != start.Issue) || proof.ReportWriteRoute != report.DurableWriteRoute {
		return "", errors.New("worker brief did not supply the binding for its actual launch")
	}
	return proof.BindingID, nil
}

func composedRoleTransport(broker, session string, getenv func(string) string) (http.RoundTripper, error) {
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, err
	}
	worker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker), Key: key, Subject: identity, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		return nil, err
	}
	return cipherclient.NewTokenTransport(worker, http.DefaultTransport), nil
}
