//go:build e2e

package daemon

import (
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
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
	KeepAlive                        bool
}

type composedWorkerStart struct {
	PID                 int         `json:"pid"`
	StartTicks          uint64      `json:"start_ticks"`
	Claim               claim.Token `json:"claim"`
	Generation          uint64      `json:"generation"`
	Role                claim.Role  `json:"role"`
	TeamIssue           string      `json:"team_issue"`
	Issue               string      `json:"issue"`
	Task                string      `json:"task"`
	Attempt             string      `json:"attempt"`
	Launch              uint64      `json:"launch"`
	Session             string      `json:"session"`
	Delivery            string      `json:"delivery"`
	ChangedArchiveScope bool        `json:"changed_archive_scope,omitempty"`
}

type composedWorker struct {
	start           composedWorkerStart
	evidenceKey     string
	precedingReview string
	keepAlive       bool
	input           *json.Encoder
	output          *json.Decoder
	stdoutPath      string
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
	Replay                                  bool
	OtherSession, OtherSubject, OtherKeyDir string
}

type composedWorkerRefusal struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Session string `json:"session"`
}

type composedWorkerMessage struct {
	Start           *composedWorkerStart   `json:"start,omitempty"`
	PrecedingReview string                 `json:"preceding_review,omitempty"`
	Receipt         *report.Receipt        `json:"receipt,omitempty"`
	ReplayReceipt   *report.Receipt        `json:"replay_receipt,omitempty"`
	Refusal         *composedWorkerRefusal `json:"refusal,omitempty"`
	Error           string                 `json:"error,omitempty"`
}

type composedWorkerRuntime struct {
	*fake.Runtime
	mu        sync.Mutex
	processes map[composedProcessKey]*composedProcess
	launches  []*composedLaunch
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

func composedProcessOf(loc runtime.Locator) composedProcessKey {
	return composedProcessKey{claim: loc.Claim, runtime: string(loc.Runtime), incarnation: loc.Incarnation}
}

func (r *composedWorkerRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	launch := r.recordLaunch(ctx, "Spawn", spec)
	loc, err := r.Runtime.Spawn(ctx, spec)
	return r.rememberProcess(launch, loc, err)
}

func (r *composedWorkerRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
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
	ctx := f.t.Context()
	built := f.streams[r]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	var launch composedLaunch
	var bound store.SavedTaskLaunch
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the daemon's "+string(role)+" process start for "+issue, func() bool {
		for _, candidate := range f.workerRuntimes[r].launchesFor(issue) {
			if candidate.spec.Role != role || slices.Contains(excluding, candidate.spec.Claim) ||
				candidate.locator.Incarnation == "" || candidate.task == "" || candidate.attempt == "" {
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
	return f.connectWorker(r, launch.spec, bound, false)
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

func (f *composedOutside) connectWorker(r *personHandoverRig, launch runtime.SpawnSpec, bound store.SavedTaskLaunch, keepAlive bool) composedWorker {
	f.t.Helper()
	session := "composed-" + uuid.NewString()
	role := f.registerRole(r, session, launch.Generation)
	binary, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestComposedWorkflowWorkerProcess$")
	command.Dir = role.home
	command.Env = append(os.Environ(), "LEGION_E2E_COMPOSED_WORKER=1", "HOME="+role.home,
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+role.subject, cipherclient.KeyDirVar+"="+role.keyDir)
	command.Stderr = evidenceFile(f.t, filepath.Join(composedEvidence(f.t), f.name+"-worker-"+session+".log"))
	stdoutPath := filepath.Join(composedEvidence(f.t), f.name+"-worker-"+session+".stdout")
	rawStdout := evidenceFile(f.t, stdoutPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	stdout, workerOutput, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		f.t.Fatal(err)
	}
	command.Stdout = workerOutput
	child, err := f.workerRuntimes[r].startWorker(f.t.Context(), launch, command)
	_ = workerOutput.Close()
	if err != nil {
		_ = stdout.Close()
		_ = stdin.Close()
		f.t.Fatal(err)
	}
	output := &composedWorkerOutput{reader: io.TeeReader(stdout, rawStdout)}
	f.t.Cleanup(func() {
		defer stdout.Close()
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
			f.t.Errorf("could not finish recording worker stdout to %s: %v", stdoutPath, err)
		}
	})
	f.streams[r].mu.Lock()
	stream := f.streams[r].address
	launchStore := f.streams[r].store
	f.streams[r].mu.Unlock()
	worker := composedWorker{input: json.NewEncoder(stdin), output: json.NewDecoder(output), stdoutPath: stdoutPath, keepAlive: keepAlive}
	if err := worker.input.Encode(composedWorkerInput{
		Stream: stream, Daemon: r.d.base, Dispatch: f.origin, Broker: f.broker.URL, Boot: launch.BootToken,
		Session: session, SessionFile: filepath.Join(role.home, session+".jsonl"),
		Claim: launch.Claim, Generation: launch.Generation, KeepAlive: keepAlive,
	}); err != nil {
		f.t.Fatal(err)
	}
	worker.start = composedWorkerStart{PID: command.Process.Pid, Claim: launch.Claim, Generation: launch.Generation,
		Role: launch.Role, TeamIssue: launch.Issue, Session: session}
	worker = f.readWorkerStart(worker)
	start := worker.start
	if start.Issue != bound.Issue || start.Task != bound.Task || start.Attempt != bound.Attempt || start.Launch != bound.Launch {
		f.t.Fatalf("process %d for %s received %+v, want %s/%s attempt %s launch %d under session %s",
			command.Process.Pid, launch.Claim, start, bound.Issue, bound.Task, bound.Attempt, bound.Launch, session)
	}
	registered, err := launchStore.ReadTaskLaunch(f.t.Context(), bound.TaskLaunch, bound.TeamRun)
	if err != nil || registered.Session != session || registered.BindingID != bound.BindingID || registered.ProcessGeneration != launch.Generation {
		f.t.Fatalf("the original launch did not record worker session %s: %+v (%v)", session, registered, err)
	}
	return worker
}

func (f *composedOutside) continueWorker(worker composedWorker) composedWorker {
	f.t.Helper()
	if err := worker.input.Encode(struct{ Continue bool }{Continue: true}); err != nil {
		f.t.Fatal(err)
	}
	return f.readWorkerStart(worker)
}

func (f *composedOutside) readWorkerStart(worker composedWorker) composedWorker {
	f.t.Helper()
	previous := worker.start
	message := worker.read(f.t)
	start := message.Start
	if start == nil || start.PID != previous.PID || start.Session != previous.Session || start.TeamIssue != previous.TeamIssue ||
		start.Claim != previous.Claim || start.Generation == 0 || start.Generation != previous.Generation ||
		start.Task == "" || start.Attempt == "" || start.Launch == 0 || start.Delivery == "" {
		f.t.Fatalf("UNKNOWN: process %+v did not receive canonical work under its session: %+v", previous, start)
	}
	ticks, _, err := startTicks(start.PID)
	if err != nil || ticks == 0 || (previous.StartTicks != 0 && ticks != previous.StartTicks) {
		f.t.Fatalf("UNKNOWN: worker PID %d start ticks = %d, previous %d: %v", start.PID, ticks, previous.StartTicks, err)
	}
	start.StartTicks = ticks
	start.Role = previous.Role
	worker.start = *start
	worker.precedingReview = message.PrecedingReview
	worker.evidenceKey = start.Session
	if previous.Attempt != "" {
		worker.evidenceKey += "-" + start.Attempt
	}
	composedCapture(f.t, f.name+"-start-"+worker.evidenceKey+".json", worker.start)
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
			t.Fatalf("UNKNOWN: worker observation: %s (%v). Raw stdout is in %s", result.message.Error, result.err, w.stdoutPath)
		}
		return result.message
	case <-time.After(time.Minute):
		t.Fatalf("UNKNOWN: timed out reading the worker process's observation. Raw stdout is in %s", w.stdoutPath)
	}
	return composedWorkerMessage{}
}

func (f *composedOutside) report(w composedWorker, facts report.Facts, other ...*rigRole) report.Receipt {
	f.t.Helper()
	input := composedWorkerReportInput{Facts: facts}
	if len(other) > 0 {
		input.OtherSession, input.OtherSubject, input.OtherKeyDir = other[0].session, other[0].subject, other[0].keyDir
	}
	return f.submitWorkerReport(w, input)
}

func (f *composedOutside) submitWorkerReport(w composedWorker, input composedWorkerReportInput) report.Receipt {
	f.t.Helper()
	if err := w.input.Encode(input); err != nil {
		f.t.Fatal(err)
	}
	message := w.read(f.t)
	if input.OtherSession != "" {
		if message.Refusal == nil || message.Refusal.Status != http.StatusForbidden || message.Refusal.Session != input.OtherSession {
			f.t.Fatal("the wrong-claim report did not receive a refusal under its distinct session")
		}
		composedCapture(f.t, f.name+"-stale-completion.json", message.Refusal)
	}
	reply := message.Receipt
	if reply == nil || !reply.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) || reply.Commit != input.Facts.Commit || reply.Status == report.Historical {
		f.t.Fatalf("worker's report did not keep the observed attempt, launch, session and head: %+v", reply)
	}
	if w.keepAlive && (reply.Status != report.Accepted || !reply.Facts.SameAs(input.Facts)) {
		f.t.Fatalf("Dispatch did not accept the exact facts from delivery %s: %+v", w.start.Delivery, reply)
	}
	if input.Replay {
		replayed := message.ReplayReceipt
		if replayed == nil || !replayed.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) ||
			replayed.ID != reply.ID || !replayed.Facts.SameAs(reply.Facts) || replayed.Status == report.Historical ||
			replayed.HandoffID != reply.HandoffID || replayed.HandoffVersion != reply.HandoffVersion {
			f.t.Fatalf("report replay did not return the original active-worker receipt: %+v", replayed)
		}
		composedCapture(f.t, f.name+"-report-replay-"+w.evidenceKey+".json", replayed)
	}
	composedCapture(f.t, f.name+"-report-"+w.evidenceKey+".json", reply)
	return *reply
}

func TestComposedWorkflowWorkerProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_E2E_COMPOSED_WORKER") == "" {
		t.Skip("the composed driver starts this worker only after a daemon launch")
	}
	if err := composedWorkerProcess(t); err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(composedWorkerMessage{Error: err.Error()})
		t.Fail()
	}
}

func composedWorkerProcess(t *testing.T) error {
	input, output := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var setup composedWorkerInput
	if err := input.Decode(&setup); err != nil {
		return err
	}
	stream := dialShim(t, setup.Stream, setup.Boot)
	daemonClient := &http.Client{Timeout: 20 * time.Second}
	daemon := func(path string, body any, out any, want int) error {
		status, answer := dispatchAnswerWithClient(t, daemonClient, setup.Daemon, http.MethodPost, path, body, func(*http.Request) {})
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
	attempts, deliveries := map[string]bool{}, map[string]bool{}
	for {
		if err := composedWorkerTurn(t, stream, setup, teamIssue, daemon, input, output, attempts, deliveries); err != nil || !setup.KeepAlive {
			return err
		}
		var next struct{ Continue bool }
		if err := input.Decode(&next); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if !next.Continue {
			return errors.New("the worker expected a request to receive its next task delivery")
		}
	}
}

func composedWorkerTurn(t *testing.T, stream *shim, setup composedWorkerInput, teamIssue string,
	daemon func(string, any, any, int) error, input *json.Decoder, output *json.Encoder, attempts, deliveries map[string]bool) error {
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
	if launch == nil || launch.Issue == "" || launch.Task == "" || launch.Attempt == "" || launch.Launch == 0 || prompt.DeliveryID == "" {
		return errors.New("the daemon prompt did not carry a task launch")
	}
	if attempts[launch.Attempt] || deliveries[prompt.DeliveryID] {
		return fmt.Errorf("duplicate prompt for attempt %s or delivery %s", launch.Attempt, prompt.DeliveryID)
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
	start := composedWorkerStart{
		PID: os.Getpid(), Claim: setup.Claim, Generation: setup.Generation, Session: setup.Session, Delivery: prompt.DeliveryID,
		TeamIssue: teamIssue,
		Issue:     launch.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch,
		ChangedArchiveScope: strings.Contains(prompt.Message, frozenV3RecoveryInstructions),
	}
	binding, err := composedReportBinding(prompt.Message, start)
	if err != nil {
		return err
	}
	if binding != prompt.DeliveryID {
		return fmt.Errorf("task binding %s does not match authorized delivery %s", binding, prompt.DeliveryID)
	}
	stream.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	stream.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	attempts[start.Attempt], deliveries[start.Delivery] = true, true
	var precedingReview string
	if _, review, ok := strings.Cut(prompt.Message, "\n\nPreceding review report "); setup.KeepAlive && ok {
		precedingReview, _, _ = strings.Cut(review, "\n\nTask report identity: ")
	}
	if err := output.Encode(composedWorkerMessage{Start: &start, PrecedingReview: precedingReview}); err != nil {
		return err
	}
	var submission composedWorkerReportInput
	if err := input.Decode(&submission); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		return err
	}
	client := &http.Client{Timeout: 20 * time.Second}
	path := "/api/v2/issues/" + start.Issue + "/runs/" + start.Attempt + "/report"
	facts := report.Submission{Launch: start.Launch, BindingID: binding, Facts: submission.Facts}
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
		status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(*http.Request) {})
		refusal = &composedWorkerRefusal{Status: status, Session: submission.OtherSession}
		if status != http.StatusForbidden || json.Unmarshal(answer, refusal) != nil || refusal.Code != "RUN_REPORT_FORBIDDEN" {
			return fmt.Errorf("stale-completion: wrong worker session got HTTP %d instead of an exact worker refusal", status)
		}
	}
	transport, err := composedRoleTransport(setup.Broker, setup.Session, os.Getenv)
	if err != nil {
		return err
	}
	client.Transport = transport
	status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(*http.Request) {})
	if status != http.StatusOK {
		return fmt.Errorf("worker's direct Dispatch report for %s/%s at %s got HTTP %d: %s", start.Issue, start.Task, strconv.FormatUint(start.Launch, 10), status, answer)
	}
	var receipt report.Receipt
	if err := json.Unmarshal(answer, &receipt); err != nil {
		return err
	}
	var replayed *report.Receipt
	if submission.Replay {
		status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(*http.Request) {})
		if status != http.StatusOK {
			return fmt.Errorf("replay of worker %s's report for %s returned HTTP %d: %s", setup.Session, start.Attempt, status, answer)
		}
		var repeated report.Receipt
		if err := json.Unmarshal(answer, &repeated); err != nil {
			return err
		}
		replayed = &repeated
	}
	if setup.KeepAlive {
		stream.send(shimwire.AgentEnd{})
	} else {
		_ = stream.writer.WriteFrame(shimwire.AgentEnd{})
	}
	return output.Encode(composedWorkerMessage{Receipt: &receipt, Refusal: refusal, ReplayReceipt: replayed})
}

func composedReportBinding(prompt string, start composedWorkerStart) (string, error) {
	_, object, found := strings.Cut(prompt, "Task report identity: ")
	if !found {
		return "", errors.New("worker brief did not supply Task report identity")
	}
	var proof struct {
		Run     string `json:"run"`
		Launch  uint64 `json:"launch"`
		Binding string `json:"binding_id"`
	}
	if err := json.NewDecoder(strings.NewReader(object)).Decode(&proof); err != nil ||
		proof.Run != start.Attempt || proof.Launch != start.Launch || uuid.Validate(proof.Binding) != nil {
		return "", errors.New("worker brief did not supply the binding for its actual launch")
	}
	return proof.Binding, nil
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
