//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const liveCustodyJobGrace = time.Second

// TestComposedTaskCustodyReleasedJobLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that while the known job of a task runs on in its launch's process scope after its
// agent exited voluntarily, neither the daemon nor Dispatch holds an end of that launch, Dispatch refuses
// the holder's release, keeps the holder and refuses the other team's take; that the same release replayed
// after the job ends gets its original refusal and keeps custody; that a fresh release while an unrelated
// helper of the team still runs lets the waiting team take and start the task; and that a late confirmation
// of the released launch and a repeat of the original take leave the new holder in place.
//
// The runtime proves the end of the launch's scope only once the job has exited, as the contract of
// StopTaskScope requires, so the job decides when Legion can record that end. While the scope runs on, the
// daemon confirms no next launch, so the start boundary of the former holder is
// TestComposedTaskCustodyStaleBoundaryLive.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyReleasedJobLive(t *testing.T) {
	liveCustodySelected(t)
	job := newLiveCustodyJob(t)
	c := newLiveCustodyRigWith(t, "custody-released-job", job.install)
	source, slots := c.openTasks("Original task whose job outlives its agent while another team waits", "work", "helper")
	work, helper := slots[0], slots[1]
	job.watch(source.Key, work.ID)
	taken := testwait.Receive(t, "the first team's take of the original task", c.daemonTake(c.first, source.Key, work.Key))
	if taken.status != http.StatusOK || taken.taken.Attempt == "" {
		t.Fatalf("released-job: the first team's take of %s = HTTP %d %s (%v), want its grant", work.Key, taken.status, taken.body, taken.err)
	}
	holder := taken.taken.Attempt
	agent := c.requireOneStart("released-job: the original task", c.first, c.second, source.Key, holder, 0)
	if !job.running() || job.scopeOf() != composedProcessOf(agent.Locator) {
		t.Fatalf("released-job: the known job does not run in the process scope of %s", agent)
	}
	aside := testwait.Receive(t, "the first team's take of the unrelated helper", c.daemonTake(c.first, source.Key, helper.Key))
	if aside.status != http.StatusOK || aside.taken.Attempt == "" {
		t.Fatalf("released-job: the first team's take of %s = HTTP %d %s (%v), want its grant", helper.Key, aside.status, aside.body, aside.err)
	}
	helperProcess := c.requireOneStart("released-job: the unrelated helper", c.first, c.second, source.Key, aside.taken.Attempt, 0)

	agent.exit()
	testwait.Receive(t, "the original task's agent to exit", agent.exited)
	c.other.bootRuntime.Emit(runtime.Observation{Locator: agent.Locator, Kind: runtime.Gone})
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the first team's daemon to ask the runtime to end the scope of launch 1", func() bool {
		return job.refused.Load() > 0
	})
	launch := c.requireUnended("released-job: after the agent exited", source.Key, work.Key, holder, job, helperProcess)
	t.Logf("the known job of launch 1 runs as pid %d in the scope of its exited agent %s; the runtime refused %d stops of that scope",
		job.pid(), agent, job.refused.Load())

	release := uuid.NewString()
	taskPath := "/api/v2/issues/" + source.Key + "/tasks/" + url.PathEscape(work.Key)
	closed, closeAnswer, _ := c.send(c.clients[c.other], "release-close", http.MethodPost, taskPath+"/release/close", "",
		dispatch.TaskReleaseClose{TeamRun: c.first.run, Attempt: holder, ReleaseID: release})
	ended := []dispatch.TaskLaunchEnd{{Attempt: holder, Number: uint64(launch.Number), BindingID: launch.BindingID}}
	first := dispatch.TaskReleaseOpen{TeamRun: c.first.run, ReleaseID: release, Ended: ended}
	key := uuid.NewString()
	refused, refusal, _ := c.send(c.clients[c.other], "release-open", http.MethodPost, taskPath+"/release/open", key, first)
	t.Logf("the holder's close answered HTTP %d %s; its release while the job runs answered HTTP %d %s", closed, closeAnswer, refused, refusal)
	if closed != http.StatusOK || refused != http.StatusConflict || liveCustodyProblem(refusal) != liveCustodyPendingEnd {
		t.Errorf("released-job: the holder's close of %s answered HTTP %d %s and its release while the known job runs HTTP %d %s, want the close and then HTTP 409 %s",
			work.Key, closed, closeAnswer, refused, refusal, liveCustodyPendingEnd)
	}
	if held := c.custody(source.Key, work.Key); held.Attempt != holder || !held.Closed || held.ReleaseID != release {
		t.Fatalf("released-job: the release requested while the job runs left %s as %+v, want the original holder %s under release %s",
			work.Key, held, holder, release)
	}
	slot := c.custody(source.Key, work.Key)
	take := c.second.takeOf(source.Key, composedSourceRepo, "implementer", slot.Readiness)
	other, otherAnswer, _ := c.send(c.clients[c.second.rig], "other-take-while-job-runs", http.MethodPost, composedTakePath(source.Key, work.Key), "", take)
	t.Logf("the other team's take at readiness %d while the job runs answered HTTP %d %s", slot.Readiness, other, otherAnswer)
	if kept := c.custody(source.Key, work.Key); other != http.StatusConflict || liveCustodyProblem(otherAnswer).Code != "RUN_REPORT_CONFLICT" ||
		kept.Attempt != holder || !kept.Closed || len(kept.Attempts) != 1 {
		t.Fatalf("released-job: the other team's take of %s while the job runs answered HTTP %d %s and left %+v, want HTTP 409 RUN_REPORT_CONFLICT with the original holder %s",
			work.Key, other, otherAnswer, kept, holder)
	}
	c.requireUnended("released-job: after the refused take", source.Key, work.Key, holder, job, helperProcess)

	job.finish()
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the recorded end of the known job to reach Dispatch", func() bool {
		state, _ := c.custody(source.Key, work.Key).attemptOf(holder)
		return len(state.Launches) != 0 && state.Launches[0].ScopeEnded
	})
	replayed, replay, header := c.send(c.clients[c.other], "release-open-replay", http.MethodPost, taskPath+"/release/open", key, first)
	t.Logf("the replayed release after the job ended answered HTTP %d %s (replayed %q)", replayed, replay, header.Get(dispatch.IdempotencyReplayedHeader))
	if replayed != refused || !bytes.Equal(replay, refusal) || header.Get(dispatch.IdempotencyReplayedHeader) != "?1" {
		t.Errorf("released-job: the replayed release after the job ended answered HTTP %d %s (replayed %q), want the original refusal HTTP %d %s replayed",
			replayed, replay, header.Get(dispatch.IdempotencyReplayedHeader), refused, refusal)
	}
	if kept := c.custody(source.Key, work.Key); kept.Attempt != holder || !kept.Closed || kept.ReleaseID != release {
		t.Fatalf("released-job: the replayed release changed the custody of %s to %+v, want the original holder %s", work.Key, kept, holder)
	}

	if !helperProcess.running() {
		t.Fatalf("released-job: the unrelated helper %s stopped before the fresh release", helperProcess)
	}
	fresh := dispatch.TaskReleaseOpen{TeamRun: c.first.run, ReleaseID: release, Ended: []dispatch.TaskLaunchEnd{}}
	opened, openAnswer, _ := c.send(c.clients[c.other], "release-open-fresh", http.MethodPost, taskPath+"/release/open", uuid.NewString(), fresh)
	open := c.custody(source.Key, work.Key)
	t.Logf("the fresh release with the helper %s running answered HTTP %d %s; custody %+v", helperProcess, opened, openAnswer, open)
	if opened/100 != 2 || open.Attempt != "" || open.Closed {
		t.Errorf("released-job: the fresh release of %s while the unrelated helper runs answered HTTP %d %s and left %+v, want the task open for another team",
			work.Key, opened, openAnswer, open)
	}
	waiting := testwait.Receive(t, "the waiting team's take", c.daemonTake(c.second, source.Key, work.Key))
	t.Logf("the waiting team's take answered HTTP %d %s (%v)", waiting.status, waiting.body, waiting.err)
	handed := c.custody(source.Key, work.Key)
	current := handed.Attempt
	if next, ok := handed.attemptOf(current); current == "" || current == holder || !ok || next.TeamRun != c.second.run || waiting.taken.Attempt != current {
		t.Fatalf("released-job: the waiting team's take of %s after the fresh release answered HTTP %d %s with custody %+v, want a new holder of team run %s",
			work.Key, waiting.status, waiting.body, handed, c.second.run)
	}

	confirmations := c.gate.seen(func(x liveCustodyExchange) bool {
		return liveCustodyConfirmationOf(source.Key)(x) && x.Attempt == holder && x.Launch == launch.Number && x.Done && x.Received && x.Status == http.StatusOK
	})
	if len(confirmations) == 0 {
		t.Fatalf("released-job: the rig saw no confirmation of launch %d of %s", launch.Number, holder)
	}
	confirmed := confirmations[len(confirmations)-1]
	late, lateAnswer, _ := c.send(c.clients[c.other], "late-confirmation", http.MethodPut, confirmed.URI, "", json.RawMessage(confirmed.Body))
	if after := c.custody(source.Key, work.Key); after.Attempt != current || after.Closed {
		t.Fatalf("released-job: the late confirmation of launch %d answered HTTP %d %s and left %s as %+v, want the new holder %s",
			launch.Number, late, lateAnswer, work.Key, after, current)
	}
	t.Logf("the late confirmation of launch %d answered HTTP %d %s", launch.Number, late, lateAnswer)

	c.retryOriginalTake("released-job", source.Key, work.Key, holder, current)
	c.requireOneStart("released-job: the new holder", c.second, c.first, source.Key, current, 0)
	if !helperProcess.running() {
		t.Errorf("released-job: the unrelated helper %s stopped", helperProcess)
	}
}

var liveCustodyPendingEnd = liveCustodyRefusal{Code: "RUN_REPORT_CONFLICT", Detail: "the task's saved authority or readiness is no longer current: a confirmed outside launch needs an exact recorded end"}

type liveCustodyRefusal struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func (r liveCustodyRefusal) String() string { return r.Code + ": " + r.Detail }

func liveCustodyProblem(answer []byte) liveCustodyRefusal {
	var refusal liveCustodyRefusal
	_ = json.Unmarshal(answer, &refusal)
	return refusal
}

func (c *liveCustodyRig) requireUnended(stage, issue, task, attempt string, job *liveCustodyJob, helper liveCustodyExec) liveCustodyLaunch {
	c.t.Helper()
	state := c.custody(issue, task)
	held, _ := state.attemptOf(attempt)
	built := c.streams[c.first.rig]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	saved, err := launchStore.ReadTaskLaunch(c.t.Context(), claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}, c.first.run)
	if err != nil {
		c.t.Fatalf("%s: read the daemon's launch 1 of %s: %v", stage, attempt, err)
	}
	if len(held.Launches) != 1 || held.Launches[0].Ended || held.Launches[0].ScopeEnded || saved.ScopeEnd != nil || saved.EndedAt != nil ||
		!job.running() || !helper.running() {
		c.t.Fatalf("%s: with the known job running %t and the helper running %t, Dispatch holds %+v and the daemon holds launch 1 with scope end %v and end %v, want launch 1 alone and no end of it",
			stage, job.running(), helper.running(), held, saved.ScopeEnd, saved.EndedAt)
	}
	return held.Launches[0]
}

func (c *liveCustodyRig) retryOriginalTake(stage, issue, task, former, current string) {
	c.t.Helper()
	original := c.gate.seen(func(x liveCustodyExchange) bool {
		return liveCustodyTakeOf(issue)(x) && x.TeamRun == c.first.run && x.Done && x.Received && bytes.Contains([]byte(x.Answer), []byte(former))
	})
	if len(original) == 0 {
		c.t.Fatalf("%s: the rig saw no committed original take of %s", stage, task)
	}
	retried, retry, _ := c.send(c.clients[c.first.rig], "original-take-retry", http.MethodPost, original[0].URI, "", json.RawMessage(original[0].Body))
	if final := c.custody(issue, task); final.Attempt != current || final.Closed {
		c.t.Fatalf("%s: repeating the original take answered HTTP %d %s and left %s as %+v, want the new holder %s",
			stage, retried, retry, task, final, current)
	}
	c.t.Logf("repeating the original take answered HTTP %d %s", retried, retry)
}

type liveCustodyJob struct {
	t          *testing.T
	mu         sync.Mutex
	source     string
	task       string
	process    *exec.Cmd
	stdin      io.WriteCloser
	exited     chan struct{}
	scope      composedProcessKey
	generation uint64
	refused    atomic.Int32
}

func newLiveCustodyJob(t *testing.T) *liveCustodyJob {
	j := &liveCustodyJob{t: t}
	t.Cleanup(func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.process != nil {
			_ = j.process.Process.Kill()
		}
	})
	return j
}

func (j *liveCustodyJob) install(f *composedOutside) {
	decorate := f.decorateRuntime
	f.decorateRuntime = func(r *personHandoverRig, w *composedWorkerRuntime) runtime.Runtime {
		decorated := decorate(r, w)
		if r != f.other {
			return decorated
		}
		return &liveCustodyJobRuntime{liveCustodyExecRuntime: decorated.(*liveCustodyExecRuntime), job: j}
	}
}

func (j *liveCustodyJob) watch(source, task string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.source, j.task = source, task
}

func (j *liveCustodyJob) started(ctx context.Context, spec runtime.SpawnSpec, loc runtime.Locator) {
	task, ok := taskLaunchFrom(ctx)
	j.mu.Lock()
	defer j.mu.Unlock()
	if !ok || j.source == "" || task.Snapshot.Issue != j.source || task.Definition.ID != j.task || j.process != nil {
		return
	}
	command := exec.Command("sh", "-c", "trap '' TERM; exec cat")
	stdin, err := command.StdinPipe()
	if err == nil {
		err = command.Start()
	}
	if err != nil {
		j.t.Errorf("the fixture could not start the job of %s: %v", loc.Claim, err)
		return
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	j.process, j.stdin, j.exited, j.scope, j.generation = command, stdin, exited, composedProcessOf(loc), spec.Generation
}

func (j *liveCustodyJob) stopScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	j.mu.Lock()
	process, exited, ours := j.process, j.exited, j.process != nil && composedProcessOf(loc) == j.scope && generation == j.generation
	j.mu.Unlock()
	if !ours {
		return nil
	}
	_ = process.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
		return nil
	case <-time.After(liveCustodyJobGrace):
	case <-ctx.Done():
	}
	j.refused.Add(1)
	return fmt.Errorf("the task scope of %s generation %d did not end: its job pid %d still runs", loc.Claim, generation, process.Process.Pid)
}

func (j *liveCustodyJob) finish() {
	j.mu.Lock()
	stdin, exited := j.stdin, j.exited
	j.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
		testwait.Receive(j.t, "the known job to end", exited)
	}
}

func (j *liveCustodyJob) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.process == nil {
		return false
	}
	select {
	case <-j.exited:
		return false
	default:
		return true
	}
}

func (j *liveCustodyJob) scopeOf() composedProcessKey {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.scope
}

func (j *liveCustodyJob) pid() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.process == nil {
		return 0
	}
	return j.process.Process.Pid
}

type liveCustodyJobRuntime struct {
	*liveCustodyExecRuntime
	job *liveCustodyJob
}

func (r *liveCustodyJobRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.liveCustodyExecRuntime.Spawn(ctx, spec)
	if err == nil {
		r.job.started(ctx, spec, loc)
	}
	return loc, err
}

func (r *liveCustodyJobRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if err := r.job.stopScope(ctx, loc, generation); err != nil {
		return err
	}
	return r.liveCustodyExecRuntime.StopTaskScope(ctx, loc, generation)
}
