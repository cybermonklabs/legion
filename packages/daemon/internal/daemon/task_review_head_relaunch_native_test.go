package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	workershim "github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestNativeReviewHeadRelaunchKeepsExactReplaySilent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	review := newSelectedReviewRangeForIssue(t, true, "sha1", custodyTestIssue)
	review.builder.project = rig.project
	rig.sup.store, rig.sup.deps.Store, rig.sup.deps.Specs = st, st, review.builder
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	rig.sup.deps.Timeouts.Stop = 10 * time.Second

	const task, agent = "review", "review-worker"
	worker, err := claim.AgentToken(rig.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	tokens := api.NewBootTokens(st)
	close(rig.sup.restored)
	listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "review.sock"),
		rig.sup.helloResolver(tokens, 5*time.Second), stream.Options{RPCTimeout: 5 * time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan claim.Token, 2)
	pumped := make(chan struct{})
	go func() {
		defer close(pumped)
		for ev := range listener.Events() {
			if ended, ok := ev.(stream.Closed); ok {
				select {
				case closed <- ended.Claim:
				case <-ctx.Done():
				}
			}
			if mapped, err := superviseEvent(ev); err == nil {
				rig.sup.post(claimOf(mapped), mapped)
			}
		}
	}()
	t.Cleanup(func() { testwait.Receive(t, "the review stream event pump to stop", pumped) })

	const readiness = 6
	client := &nativeReviewAuthority{taskConfirmationTestClient: taskConfirmationTestClient{
		acceptedRevision: readiness, reviewBase: review.base,
	}}
	var deliveryChecks atomic.Int32
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: rig.sup, BootTokens: tokens, Project: rig.project,
		DispatchProject: "LEGION", Pool: st.Pool(), Record: record.NewStore(), Trees: st, Dispatch: client,
		Pause: retroLaunchPause{store: st}, Log: quietLogger()}).Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/task" {
			deliveryChecks.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	rig.sup.deps.Timeouts.RPC = 5 * time.Second
	git := fixturegit.Isolated(t, t.TempDir())
	git.Ctx = ctx
	git.Run(review.working.Dir, review.builder.reviewGit, "checkout", "--quiet", "--detach", review.ancestor)
	runner := &nativeReviewRuntime{Runtime: rig.rt, t: t, stateDir: review.builder.stateDir, dir: t.TempDir(),
		env: git.Env, listener: listener, daemonURL: server.URL, workers: make(map[string]nativeReviewProcess)}
	rig.rt.RefuseRunningPrevious = true
	rig.sup.deps.Runtime, rig.sup.deps.Conns = runner, listener
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{
		Token: worker, Project: rig.project, Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch,
		Role: claim.RoleReviewer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatal(err)
	}

	definition := dispatch.WorkflowTask{ID: task, Role: string(claim.RoleReviewer), Agent: agent,
		Repository: review.pull.Repository, PullRequest: review.pull.Number}
	oldPull := *review.pull
	oldPull.Head = review.ancestor
	oldPlace := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
		Repository: oldPull.Repository, PullRequest: oldPull.Number, Revision: oldPull.Head}
	oldSpec := taskLaunchSpec{Definition: definition, Placement: oldPlace, ConfirmedReviewBase: &review.base,
		Snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, PullRequests: []dispatch.WorkflowPull{oldPull}}}
	if err := machine.Handle(withTaskLaunch(ctx, oldSpec), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	first := lastLaunch(t, rig.rt, worker)
	oldSeen, oldConn := readyNativeReviewWorker(t, runner, machine, first, review.working.Dir, oldPull.Head, "ancestor\n")
	old := machine.Claim()
	if old.State != supervise.StateReady || old.Locator == nil || old.Pending != nil || old.Session == "" ||
		old.SessionFile == "" || old.WorkingRepository == nil || old.WorkingRepository.String() != oldPull.Repository ||
		old.ReviewLaunchHead != oldPull.Head || old.ReviewLaunchGeneration != first.Generation || oldPull.Head == review.head {
		t.Fatalf("the first worker is not ready with the saved session and first review head: %+v", old)
	}
	previous := recordReadyTaskLaunch(t, st, old, definition, &oldPlace)
	previous.Current = false
	previous.Report.Commit = oldPull.Head

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, readiness)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client.team = take.TeamRun
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
		Current: true, Previous: previous.ID, Definition: definition}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{*review.pull}, Attempts: []dispatch.WorkflowAttempt{attempt, previous}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: attempt.ID, LaunchReady: true, ReadinessRevision: readiness}
	workflow := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
		projectID: rig.project, outbox: &outbox{supervisor: rig.sup}}
	selectReview := func() error {
		err := workflow.launchSelectedTask(ctx, snapshot, slot)
		testwait.Returns(t, "the review launch decisions to settle", machine.Wait)
		return err
	}

	git.Run(review.working.Dir, review.builder.reviewGit, "checkout", "--quiet", "--detach", review.head)
	if err := selectReview(); err != nil {
		t.Fatal(err)
	}
	stops, resumes := rig.rt.CallsOf("Stop"), rig.rt.CallsOf("Resume")
	if len(stops) != 1 || stops[0].Locator.Claim != worker || stops[0].Locator.Incarnation != old.Locator.Incarnation || len(resumes) != 1 {
		t.Fatalf("moved review made %d stops and %d resumes, want one stop of the first reviewer and one resume", len(stops), len(resumes))
	}
	second := resumes[0].Spec
	if second.Claim != worker || second.Generation != old.Generation+1 || second.ReviewHead != review.head || second.ReviewBase != review.base ||
		second.ResumeSessionID != old.Session || second.ResumeSessionFile != old.SessionFile {
		t.Fatalf("replacement %s generation %d reviews %s..%s with session %q file %q, want %s generation %d reviewing %s..%s with session %q file %q",
			second.Claim, second.Generation, second.ReviewBase, second.ReviewHead, second.ResumeSessionID, second.ResumeSessionFile,
			worker, old.Generation+1, review.base, review.head, old.Session, old.SessionFile)
	}
	if got := testwait.Receive(t, "the first reviewer's worker stream to close", closed); got != worker {
		t.Fatalf("the stream closed for %s, want %s", got, worker)
	}
	if _, err := oldConn.GetState(testwait.Context(t)); !errors.Is(err, stream.ErrClosed) {
		t.Fatalf("state of the first worker's exact stream after replacement = %v, want closed", err)
	}
	newSeen, newConn := readyNativeReviewWorker(t, runner, machine, second, review.working.Dir, review.head, "head\n")
	if oldConn.Sequence() == newConn.Sequence() || oldSeen.PID == newSeen.PID ||
		newSeen.Session != oldSeen.Session || newSeen.SessionFile != oldSeen.SessionFile {
		t.Fatalf("replacement did not use a different worker and stream with the saved session: first %+v, second %+v", oldSeen, newSeen)
	}
	current := machine.Claim()
	saved, found, err := st.ReadClaim(ctx, worker)
	if err != nil || !found || saved.Locator == nil || current.Locator == nil || saved.Locator.Incarnation == old.Locator.Incarnation ||
		saved.Locator.Incarnation != current.Locator.Incarnation || saved.Generation != old.Generation+1 ||
		saved.ReviewLaunchGeneration != saved.Generation || saved.ReviewLaunchHead != review.head ||
		saved.Session != old.Session || saved.SessionFile != old.SessionFile {
		t.Fatalf("saved replacement claim does not name the new head, exact generation and saved session: %+v, found %t, error %v", saved, found, err)
	}
	bound, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, task, attempt.ID)
	if err != nil || !found || bound.BindingID == "" || bound.Claim != worker || bound.ProcessGeneration != saved.Generation {
		t.Fatalf("the moved review did not bind the replacement process: %+v, found %t, error %v", bound, found, err)
	}
	t.Logf("reviewer moved from %s to %s in %s, generation %d to %d, first worker stream closed, same saved session %s",
		oldPull.Head, newSeen.Head, newSeen.Directory, first.Generation, second.Generation, saved.Session)
	newPlace := oldPlace
	newPlace.Revision = review.head
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: bound.Launch, Agent: agent, Placement: &newPlace}}
	if err := selectReview(); err != nil {
		t.Fatal(err)
	}
	firstPrompts, secondPrompts := runner.prompts(first.Generation), runner.prompts(second.Generation)
	if len(firstPrompts) != 0 || len(secondPrompts) != 1 || secondPrompts[0].DeliveryID != bound.BindingID ||
		secondPrompts[0].TaskLaunch == nil || *secondPrompts[0].TaskLaunch != bound.TaskLaunch || deliveryChecks.Load() != 1 {
		t.Fatalf("expected one exact prompt to the replacement: old/new prompts %d/%d, delivery checks %d, replacement prompts %+v",
			len(firstPrompts), len(secondPrompts), deliveryChecks.Load(), secondPrompts)
	}
	revision := briefParagraphWith(t, secondPrompts[0].Message, review.pull.Repository, review.head)
	if strings.Contains(revision, oldPull.Head) {
		t.Fatalf("the replacement's assigned revision paragraph contains the old head %s: %s", oldPull.Head, revision)
	}
	pending := machine.Claim().Pending
	if pending == nil || pending.ID != bound.BindingID || pending.DeliveredAt.IsZero() || !pending.ConfirmedAt.IsZero() || pending.Ran {
		t.Fatalf("expected the exact acknowledged prompt with its turn outstanding: %+v", pending)
	}

	snapshot.Attempts[0].Launches[0].Session = saved.Session
	assertSilentReplay := func(when string) {
		t.Helper()
		err := selectReview()
		spawnCount, resumeCount, stopCount := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume")), len(rig.rt.CallsOf("Stop"))
		oldPrompts, newPrompts := len(runner.prompts(first.Generation)), len(runner.prompts(second.Generation))
		live := machine.Claim()
		if checks := deliveryChecks.Load(); spawnCount != 1 || resumeCount != 1 || stopCount != 1 ||
			live.Generation != saved.Generation || live.Session != saved.Session || live.SessionFile != saved.SessionFile ||
			oldPrompts != 0 || newPrompts != 1 || checks != 1 {
			t.Fatalf("exact review replay %s was not silent: spawns/resumes/stops %d/%d/%d, generation %d, old/new prompts %d/%d, worker delivery checks %d, selection error %v",
				when, spawnCount, resumeCount, stopCount, live.Generation, oldPrompts, newPrompts, checks, err)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("exact review replay %s left generation %d and the single replacement prompt unchanged", when, live.Generation)
	}
	assertSilentReplay("with the prompt outstanding")
	if err := os.WriteFile(filepath.Join(runner.generationDir(second.Generation), "finish"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newConn.GetState(testwait.Context(t)); err != nil {
		t.Fatalf("ask the replacement worker to finish its recorded prompt: %v", err)
	}
	testwait.Eventually(t, "the review turn to complete while still owing its report", func() bool {
		held := machine.Claim()
		p := held.Pending
		return held.State == supervise.StateIdle && held.SessionRun.TurnFinished && p != nil &&
			p.ID == bound.BindingID && p.Ran && !p.ConfirmedAt.IsZero()
	})
	assertSilentReplay("after its turn completed while awaiting the report")
	snapshot.Attempts[0].Report = &report.Receipt{ID: "native-replacement-review", Issue: snapshot.Issue,
		Run: attempt.ID, Launch: bound.Launch, Session: saved.Session, Status: report.Accepted}
	if err := workflow.settleTaskDeliveries(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("the exact review delivery stayed pending after the matching receipt: %+v", pending)
	}
	assertSilentReplay("after its report settled")
}

type nativeReviewAuthority struct {
	taskConfirmationTestClient
	mu      sync.Mutex
	launch  claim.TaskLaunch
	binding report.Binding
}

func (c *nativeReviewAuthority) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && binding.Session != "" {
		c.launch, c.binding = claim.TaskLaunch{Issue: issue, Task: "review", Attempt: attempt, Launch: number}, binding
	}
	return confirmed, err
}

func (c *nativeReviewAuthority) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return launch == c.launch && session != "" && session == c.binding.Session &&
		proof.TeamRun == c.binding.TeamRun && proof.BindingID == c.binding.BindingID, nil
}

type nativeReviewRuntime struct {
	*fake.Runtime
	t                        *testing.T
	stateDir, dir, daemonURL string
	env                      []string
	listener                 *stream.Listener
	mu                       sync.Mutex
	workers                  map[string]nativeReviewProcess
}

type nativeReviewProcess struct {
	done       chan struct{}
	generation uint64
	log        *syncBuffer
	err        error
}

func (r *nativeReviewRuntime) generationDir(generation uint64) string {
	return filepath.Join(r.dir, strconv.FormatUint(generation, 10))
}

func (r *nativeReviewRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Spawn(ctx, spec)
	if err != nil {
		return loc, err
	}
	return loc, r.start(spec, loc)
}

func (r *nativeReviewRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Resume(ctx, previous, spec)
	if err != nil {
		return loc, err
	}
	return loc, r.start(spec, loc)
}

const nativeReviewWorkerDirEnv = "LEGION_TEST_NATIVE_REVIEW_WORKER"

func (r *nativeReviewRuntime) start(spec runtime.SpawnSpec, loc runtime.Locator) error {
	working, err := tmux.WorkspaceDir(r.stateDir, spec.Repository, spec.Issue)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir := r.generationDir(spec.Generation)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	network, address, err := workershim.ParseAddress(r.listener.Addr())
	if err != nil {
		return err
	}
	env := append([]string(nil), r.env...)
	for name, value := range spec.Env {
		env = append(env, name+"="+value)
	}
	env = append(env, nativeReviewWorkerDirEnv+"="+dir, "LEGION_WORKSPACE="+working,
		"LEGION_GENERATION="+strconv.FormatUint(spec.Generation, 10), "LEGION_DAEMON_URL="+r.daemonURL,
		"LEGION_TEST_REVIEW_RESUME_ID="+spec.ResumeSessionID, "LEGION_TEST_REVIEW_RESUME_FILE="+spec.ResumeSessionFile,
		"GORACE=atexit_sleep_ms=0")
	ctx, cancel := context.WithCancel(context.Background())
	done, logs := make(chan struct{}), &syncBuffer{}
	r.mu.Lock()
	r.workers[loc.Incarnation] = nativeReviewProcess{done: done, generation: spec.Generation, log: logs}
	r.mu.Unlock()
	r.t.Cleanup(func() {
		cancel()
		testwait.Receive(r.t, "the review worker shim to return", done)
	})
	go func() {
		defer close(done)
		_, err := workershim.Run(ctx, workershim.Config{Network: network, Address: address, BootToken: spec.BootToken,
			Argv: []string{"/bin/sh", "-c", `cd "$1" && exec "$2"`, "review-worker", working, self},
			Env: env, Log: logs, Grace: time.Second})
		r.mu.Lock()
		process := r.workers[loc.Incarnation]
		process.err = err
		r.workers[loc.Incarnation] = process
		r.mu.Unlock()
	}()
	return nil
}

func (r *nativeReviewRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	r.mu.Lock()
	process, found := r.workers[loc.Incarnation]
	r.mu.Unlock()
	if !found {
		return fmt.Errorf("no review worker for incarnation %s", loc.Incarnation)
	}
	conn, found := r.listener.Conn(loc.Claim)
	live, connected := conn.(*stream.Conn)
	if !found || !connected || live.Generation() != process.generation {
		return fmt.Errorf("no stream for review worker %s at generation %d", loc.Claim, process.generation)
	}
	if err := conn.Shutdown(ctx); err != nil {
		return err
	}
	select {
	case <-process.done:
		r.mu.Lock()
		err := r.workers[loc.Incarnation].err
		r.mu.Unlock()
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return fmt.Errorf("stop review worker %s: %w\n%s", loc.Claim, ctx.Err(), process.log)
	}
	return r.Runtime.Stop(ctx, loc)
}

func (r *nativeReviewRuntime) prompts(generation uint64) []shimwire.Prompt {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.generationDir(generation), "prompts"))
	if err != nil {
		r.t.Fatal(err)
	}
	var prompts []shimwire.Prompt
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		frame, err := shimwire.Decode([]byte(line))
		prompt, ok := frame.(shimwire.Prompt)
		if err != nil || !ok {
			r.t.Fatalf("decode generation %d's worker prompt %q: %v", generation, line, err)
		}
		prompts = append(prompts, prompt)
	}
	return prompts
}

type nativeReviewObservation struct {
	PID                        int
	Directory, Head, Notes     string
	AssignedHead, AssignedBase string
	Generation                 uint64
	Session, SessionFile       string
}

func readyNativeReviewWorker(t *testing.T, r *nativeReviewRuntime, m *supervise.Machine, spec runtime.SpawnSpec, dir, head, notes string) (nativeReviewObservation, *stream.Conn) {
	t.Helper()
	testwait.Eventually(t, "the exact review worker's stream hello to reach supervision", func() bool {
		c := m.Claim()
		return c.Generation == spec.Generation && c.State == supervise.StateShimConnected
	})
	conn, found := r.listener.Conn(spec.Claim)
	live, ok := conn.(*stream.Conn)
	if !found || !ok || live.Generation() != spec.Generation {
		t.Fatalf("no real worker stream for %s's generation %d: %v", spec.Claim, spec.Generation, conn)
	}
	if _, err := live.GetState(testwait.Context(t)); err != nil {
		t.Fatalf("the review worker did not answer over generation %d's stream: %v", spec.Generation, err)
	}
	var seen nativeReviewObservation
	data, err := os.ReadFile(filepath.Join(r.generationDir(spec.Generation), "checkout.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	if seen.PID == 0 || seen.Directory != dir || seen.Head != head || seen.Notes != notes || seen.AssignedHead != head ||
		seen.AssignedBase != spec.ReviewBase || seen.Generation != spec.Generation || seen.Session == "" || seen.SessionFile == "" {
		t.Fatalf("generation %d's worker checkout = %+v, want %s at %s with file %q", spec.Generation, seen, dir, head, notes)
	}
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: spec.Claim, Generation: spec.Generation, Session: seen.Session,
			SessionFile: seen.SessionFile, PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: spec.Claim, Generation: spec.Generation, Session: seen.Session},
	} {
		if err := m.Handle(t.Context(), ev); err != nil {
			t.Fatalf("handle %T for review worker generation %d: %v", ev, spec.Generation, err)
		}
	}
	return seen, live
}

func runNativeReviewWorker(ctx context.Context, dir string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	git := os.Getenv(workspace.ReviewGitExecEnv)
	head, err := exec.CommandContext(ctx, git, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("read the review worker checkout: %w", err)
	}
	notes, err := os.ReadFile("notes.txt")
	if err != nil {
		return err
	}
	generation, err := strconv.ParseUint(os.Getenv("LEGION_GENERATION"), 10, 64)
	if err != nil {
		return err
	}
	session, sessionFile := os.Getenv("LEGION_TEST_REVIEW_RESUME_ID"), os.Getenv("LEGION_TEST_REVIEW_RESUME_FILE")
	if session == "" && sessionFile == "" {
		session, sessionFile = fmt.Sprintf("review-session-%d", os.Getpid()), filepath.Join(dir, "session.jsonl")
		if err := os.WriteFile(sessionFile, []byte(session), 0o600); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(sessionFile)
	if err != nil || string(data) != session {
		return fmt.Errorf("the saved review session %q is not in %q: %v", session, sessionFile, err)
	}
	seen, err := json.Marshal(nativeReviewObservation{PID: os.Getpid(), Directory: cwd, Head: strings.TrimSpace(string(head)), Notes: string(notes),
		AssignedHead: os.Getenv(workspace.ReviewHeadEnv), AssignedBase: os.Getenv(workspace.ReviewBaseEnv), Generation: generation,
		Session: string(data), SessionFile: sessionFile})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "checkout.json"), seen, 0o600); err != nil {
		return err
	}
	prompts, err := os.OpenFile(filepath.Join(dir, "prompts"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer prompts.Close()
	reader, writer := shimwire.NewReader(os.Stdin), shimwire.NewWriter(os.Stdout)
	var pending shimwire.Prompt
	for {
		line, err := reader.ReadLine()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.Prompt:
			if _, err := prompts.Write(append(line, '\n')); err != nil {
				return err
			}
			pending = f
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
		case shimwire.GetState:
			if _, ready := os.Stat(filepath.Join(dir, "finish")); ready == nil && pending.ID != "" {
				for _, ev := range []shimwire.Frame{
					shimwire.AgentStart{DeliveryID: pending.DeliveryID}, shimwire.AgentEnd{},
					shimwire.PromptResult{ID: pending.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted},
				} {
					if err := writer.WriteFrame(ev); err != nil {
						return err
					}
				}
				pending = shimwire.Prompt{}
			}
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: json.RawMessage(`{"isStreaming":false}`)})
		default:
			return fmt.Errorf("unexpected worker frame %T", frame)
		}
		if err != nil {
			return err
		}
	}
}
