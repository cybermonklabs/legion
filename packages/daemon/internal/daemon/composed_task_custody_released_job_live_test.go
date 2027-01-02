//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// TestComposedTaskCustodyReleasedJobLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that while the known job of a task runs on after its agent exited voluntarily and
// the next launch waits confirmed at the start boundary, Dispatch refuses the holder's release, keeps the
// holder and refuses the other team's take; that the same release replayed after the job ends gets its
// original refusal and keeps custody; that a fresh release while an unrelated helper of the team still runs
// lets the waiting team take and start the task; and that a late confirmation of the released launch, the
// former holder's daemon reaching its start boundary and a repeat of the original take all leave the new
// holder in place and start nothing.
//
// The job runs on at Dispatch because the rig holds the daemon's recorded end of the first launch in its
// outbox and keeps the job's process alive until the test ends it; the daemon has already retired that
// launch and confirmed the next one. The fresh release is a person's release that names the waiting
// launch's exact binding with verified_team_stop: Dispatch refuses a team's release while any confirmed
// launch of the task has no recorded end, and the former holder's daemon cannot record one while it waits
// at the start boundary. This keeps the order of the check: the new holder, the late confirmation, then
// the start boundary.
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
	aside := testwait.Receive(t, "the first team's take of the unrelated helper", c.daemonTake(c.first, source.Key, helper.Key))
	if aside.status != http.StatusOK || aside.taken.Attempt == "" {
		t.Fatalf("released-job: the first team's take of %s = HTTP %d %s (%v), want its grant", helper.Key, aside.status, aside.body, aside.err)
	}
	helperProcess := c.requireOneStart("released-job: the unrelated helper", c.first, c.second, source.Key, aside.taken.Attempt, 0)

	job.arm(holder)
	agent.exit()
	testwait.Receive(t, "the original task's agent to exit", agent.exited)
	c.other.bootRuntime.Emit(runtime.Observation{Locator: agent.Locator, Kind: runtime.Gone})
	testwait.Receive(t, "the first team's daemon to hold its next confirmed launch at the start boundary", job.arrived)
	confirmed := c.await("the confirmation of the next launch", func(x liveCustodyExchange) bool {
		return liveCustodyConfirmationOf(source.Key)(x) && x.Attempt == holder && x.Launch == 2 && x.Done && x.Received
	}, 1)[0]
	running := c.custody(source.Key, work.Key)
	launches, _ := running.attemptOf(holder)
	if len(launches.Launches) != 2 || !launches.Launches[0].Retired || launches.Launches[0].ScopeEnded || launches.Launches[1].ScopeEnded ||
		!job.running() || !helperProcess.running() {
		t.Fatalf("released-job: the rig did not keep the known job running after its agent exited with launch 2 confirmed: custody %+v, job running %t, helper running %t",
			running, job.running(), helperProcess.running())
	}
	t.Logf("the known job of launch 1 runs as pid %d after its agent %s exited; launch 2 waits confirmed at the start boundary", job.pid(), agent)

	release := uuid.NewString()
	taskPath := "/api/v2/issues/" + source.Key + "/tasks/" + url.PathEscape(work.Key)
	closed, closeAnswer, _ := c.send(c.clients[c.other], "release-close", http.MethodPost, taskPath+"/release/close", "",
		dispatch.TaskReleaseClose{TeamRun: c.first.run, Attempt: holder, ReleaseID: release})
	ended := []dispatch.TaskLaunchEnd{
		{Attempt: holder, Number: 1, BindingID: launches.Launches[0].BindingID},
		{Attempt: holder, Number: 2, BindingID: launches.Launches[1].BindingID},
	}
	first := dispatch.TaskReleaseOpen{TeamRun: c.first.run, ReleaseID: release, Ended: ended}
	key := uuid.NewString()
	refused, refusal, _ := c.send(c.clients[c.other], "release-open", http.MethodPost, taskPath+"/release/open", key, first)
	t.Logf("the holder's close answered HTTP %d %s; its release while the job runs answered HTTP %d %s", closed, closeAnswer, refused, refusal)
	if refused/100 == 2 {
		t.Errorf("released-job: Dispatch accepted the release of %s while its known job runs: HTTP %d %s", work.Key, refused, refusal)
	}
	if held := c.custody(source.Key, work.Key); held.Attempt != holder || !held.Closed || held.ReleaseID != release {
		t.Fatalf("released-job: the release requested while the job runs left %s as %+v, want the original holder %s under release %s",
			work.Key, held, holder, release)
	}
	other := testwait.Receive(t, "the other team's take while the job runs", c.daemonTake(c.second, source.Key, work.Key))
	t.Logf("the other team's take while the job runs answered HTTP %d %s (%v)", other.status, other.body, other.err)
	if kept := c.custody(source.Key, work.Key); other.taken.Attempt != "" || kept.Attempt != holder || len(kept.Attempts) != 1 {
		t.Fatalf("released-job: the other team's take of %s while the job runs answered HTTP %d %s and left %+v, want a refusal with the original holder %s",
			work.Key, other.status, other.body, kept, holder)
	}

	job.finish()
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the recorded end of the known job to reach Dispatch", func() bool {
		state, _ := c.custody(source.Key, work.Key).attemptOf(holder)
		return len(state.Launches) == 2 && state.Launches[0].ScopeEnded
	})
	replayed, replay, header := c.send(c.clients[c.other], "release-open-replay", http.MethodPost, taskPath+"/release/open", key, first)
	t.Logf("the replayed release after the job ended answered HTTP %d %s (replayed %q)", replayed, replay, header.Get("Idempotency-Replayed"))
	if replayed != refused || !bytes.Equal(replay, refusal) {
		t.Errorf("released-job: the replayed release after the job ended answered HTTP %d %s, want the original refusal HTTP %d %s",
			replayed, replay, refused, refusal)
	}
	if kept := c.custody(source.Key, work.Key); kept.Attempt != holder || !kept.Closed || kept.ReleaseID != release {
		t.Fatalf("released-job: the replayed release changed the custody of %s to %+v, want the original holder %s", work.Key, kept, holder)
	}

	if !helperProcess.running() {
		t.Fatalf("released-job: the unrelated helper %s stopped before the fresh release", helperProcess)
	}
	fresh := map[string]any{"team_run": c.first.run, "release_id": release, "verified_team_stop": true, "ended": []dispatch.TaskLaunchEnd{ended[1]}}
	opened, openAnswer, _ := c.send(nil, "release-open-fresh", http.MethodPost, taskPath+"/release/open", uuid.NewString(), fresh)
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

	late, lateAnswer, _ := c.send(c.clients[c.other], "late-confirmation", http.MethodPut, confirmed.URI, "", json.RawMessage(confirmed.Body))
	if after := c.custody(source.Key, work.Key); after.Attempt != current || after.Closed {
		t.Fatalf("released-job: the late confirmation of launch 2 answered HTTP %d %s and left %s as %+v, want the new holder %s",
			late, lateAnswer, work.Key, after, current)
	}
	t.Logf("the late confirmation of launch 2 answered HTTP %d %s", late, lateAnswer)

	boundary := func(x liveCustodyExchange) bool {
		return liveCustodyConfirmationOf(source.Key)(x) && x.Attempt == holder && x.Launch == 2 && x.Done
	}
	before := len(c.gate.seen(boundary))
	job.releaseStart()
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the former holder's daemon to pass its start boundary", func() bool {
		return len(c.gate.seen(boundary)) > before || len(c.newExecs(c.first.rig, source.Key)) != 0
	})
	c.settle("released-job: after the start boundary", source.Key)
	if started := c.newExecs(c.first.rig, source.Key); len(started) != 0 {
		t.Fatalf("released-job: the former holder's daemon started %d task processes after the release (%s)", len(started), liveCustodyTrace(started))
	}
	t.Logf("the former holder's daemon passed its start boundary with %+v", c.gate.seen(boundary)[before:])

	original := c.gate.seen(func(x liveCustodyExchange) bool {
		return liveCustodyTakeOf(source.Key)(x) && x.TeamRun == c.first.run && x.Done && x.Received && bytes.Contains([]byte(x.Answer), []byte(holder))
	})
	if len(original) == 0 {
		t.Fatalf("released-job: the rig saw no committed original take of %s", work.Key)
	}
	retried, retry, _ := c.send(c.clients[c.other], "original-take-retry", http.MethodPost, original[0].URI, "", json.RawMessage(original[0].Body))
	if final := c.custody(source.Key, work.Key); final.Attempt != current || final.Closed {
		t.Fatalf("released-job: repeating the original take answered HTTP %d %s and left %s as %+v, want the new holder %s",
			retried, retry, work.Key, final, current)
	}
	t.Logf("repeating the original take answered HTTP %d %s", retried, retry)
	c.requireOneStart("released-job: the new holder", c.second, c.first, source.Key, current, 0)
	if !helperProcess.running() {
		t.Errorf("released-job: the unrelated helper %s stopped", helperProcess)
	}
}

type liveCustodyJob struct {
	t       *testing.T
	mu      sync.Mutex
	source  string
	task    string
	attempt string
	armed   atomic.Bool
	holding atomic.Bool
	arrived chan struct{}
	reached sync.Once
	open    chan struct{}
	opened  sync.Once
	process *exec.Cmd
	exited  chan struct{}
	scope   composedProcessKey
}

func newLiveCustodyJob(t *testing.T) *liveCustodyJob {
	j := &liveCustodyJob{t: t, arrived: make(chan struct{}), open: make(chan struct{})}
	t.Cleanup(j.releaseStart)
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
	tune := f.other.tune
	f.other.tune = func(o *overrides) {
		tune(o)
		before, hold := o.beforeProcessStart, o.holdOutbox
		o.beforeProcessStart = func(ctx context.Context, held supervise.Claim) {
			if before != nil {
				before(ctx, held)
			}
			j.beforeStart(ctx)
		}
		o.holdOutbox = func(row record.OutboxRow) bool {
			return hold != nil && hold(row) || j.holds(row)
		}
	}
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

func (j *liveCustodyJob) arm(attempt string) {
	j.mu.Lock()
	j.attempt = attempt
	j.mu.Unlock()
	j.holding.Store(true)
	j.armed.Store(true)
}

func (j *liveCustodyJob) ours(ctx context.Context) bool {
	task, ok := taskLaunchFrom(ctx)
	j.mu.Lock()
	defer j.mu.Unlock()
	return ok && j.source != "" && task.Snapshot.Issue == j.source && task.Definition.ID == j.task
}

func (j *liveCustodyJob) beforeStart(ctx context.Context) {
	if !j.armed.Load() || !j.ours(ctx) {
		return
	}
	j.reached.Do(func() { close(j.arrived) })
	select {
	case <-j.open:
	case <-ctx.Done():
	}
}

func (j *liveCustodyJob) releaseStart() {
	j.opened.Do(func() { close(j.open) })
}

func (j *liveCustodyJob) holds(row record.OutboxRow) bool {
	if !j.holding.Load() || row.Kind != workerevent.TaskLaunchExecutionKind {
		return false
	}
	var payload workerevent.TaskLaunchExecution
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return payload.SourceIssue == j.source && payload.Attempt == j.attempt && payload.Launch == 1 && payload.Execution.ScopeEnd != nil
}

func (j *liveCustodyJob) started(ctx context.Context, loc runtime.Locator) {
	if !j.ours(ctx) {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.process != nil {
		return
	}
	command := exec.Command("sleep", "600")
	if err := command.Start(); err != nil {
		j.t.Errorf("the fixture could not start the job of %s: %v", loc.Claim, err)
		return
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	j.process, j.exited, j.scope = command, exited, composedProcessOf(loc)
}

func (j *liveCustodyJob) stopScope(loc runtime.Locator) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.process != nil && composedProcessOf(loc) == j.scope && !j.holding.Load() {
		_ = j.process.Process.Kill()
	}
}

func (j *liveCustodyJob) finish() {
	j.mu.Lock()
	process, exited := j.process, j.exited
	j.mu.Unlock()
	if process != nil {
		_ = process.Process.Kill()
		testwait.Receive(j.t, "the known job to end", exited)
	}
	j.holding.Store(false)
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
		r.job.started(ctx, loc)
	}
	return loc, err
}

func (r *liveCustodyJobRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	r.job.stopScope(loc)
	return r.liveCustodyExecRuntime.StopTaskScope(ctx, loc, generation)
}
