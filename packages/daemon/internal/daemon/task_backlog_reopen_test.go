package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type backlogReopenRig struct {
	t      *testing.T
	ctx    context.Context
	board  *scratchDispatch
	client *dispatch.HTTPClient
	w      *workflowRuntime
	queue  *taskIssueQueue
	rt     *fake.Runtime
	issue  string
}

const backlogReopenTask = "check"

func TestReplacementTaskStartsAfterARecordedWorkerExit(t *testing.T) {
	t.Parallel()
	const before, after = "acme/widgets", "acme/gadgets"
	for _, change := range []string{"repository correction", "task reopened"} {
		for _, end := range []string{"failed", "stopped"} {
			t.Run(change+"/"+end, func(t *testing.T) {
				t.Parallel()
				r := newBacklogReopenRigOn(t, false, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
				dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue, map[string]string{"repo": before}, nil, asPerson)
				st, sup := r.w.bootStore, r.w.outbox.supervisor
				sup.deps.TaskClaim = st.HasTaskClaim
				r.reconcile("to take the old task")
				r.reconcile("to start its worker")
				_, slot := r.read()
				old, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
				if err != nil || !found || old.ProcessLocator == nil {
					t.Fatalf("the original worker's launch = %+v, found %t, error %v", old, found, err)
				}
				m, unpin, found, err := sup.MachineOf(r.ctx, old.Claim)
				if err != nil || !found {
					t.Fatalf("read the original worker: found %t, error %v", found, err)
				}
				defer unpin()
				if err := m.Handle(r.ctx, supervise.RequestDeliver{Claim: old.Claim, ID: old.BindingID, Task: "Check the work",
					PlanTask: slot.Key, TaskLaunch: &old.TaskLaunch, TaskLaunchProof: old.TaskLaunchProof}); err != nil {
					t.Fatal(err)
				}
				var finish supervise.Event = supervise.RequestStop{Claim: old.Claim, By: supervise.AskedByDaemon}
				if end == "failed" {
					finish = supervise.SessionConflict{Claim: old.Claim, Reason: "the session name belongs to another worker"}
				}
				if err := m.Handle(r.ctx, finish); err != nil {
					t.Fatal(err)
				}
				m.Wait()
				observed, err := r.rt.Probe(r.ctx, *old.ProcessLocator)
				if err != nil || observed.Kind != runtime.Gone {
					t.Fatalf("the original process = %+v, error %v, want proof it is gone", observed, err)
				}
				if err := st.RecordObservedTaskExit(r.ctx, old, observed); err != nil {
					t.Fatal(err)
				}
				old, err = st.ReadTaskLaunch(r.ctx, old.TaskLaunch, old.TeamRun)
				if err != nil || old.EndedAt == nil {
					t.Fatalf("the original launch's recorded exit = %+v, error %v", old, err)
				}
				held, found, err := st.ReadClaim(r.ctx, old.Claim)
				if err != nil || !found || held.Pending == nil || held.Pending.TaskLaunch == nil ||
					*held.Pending.TaskLaunch != old.TaskLaunch ||
					end == "failed" && held.State != supervise.StateFailed ||
					end == "stopped" && held.State != supervise.StateQueued {
					t.Fatalf("the %s worker must still hold the old delivery in the store: %+v, found %t, error %v", end, held, found, err)
				}
				wantRepo := after
				if change == "repository correction" {
					dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue, map[string]string{"repo": after}, nil, asPerson)
				} else {
					wantRepo = before
					closed, err := r.client.CloseTaskRelease(r.ctx, r.issue, slot.Key,
						dispatch.TaskReleaseClose{TeamRun: old.TeamRun, Attempt: old.Attempt})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := r.client.OpenTaskRelease(r.ctx, r.issue, slot.Key,
						dispatch.TaskReleaseOpen{TeamRun: old.TeamRun, ReleaseID: closed.ReleaseID,
							Ended: []dispatch.TaskLaunchEnd{{Attempt: old.Attempt, Number: old.Launch, BindingID: old.BindingID}}}); err != nil {
						t.Fatal(err)
					}
					r.reconcile("to take the reopened task")
				}
				snapshot, next := r.read()
				prior, found := taskAttemptOf(snapshot, old.Attempt)
				if !found || prior.Current || prior.Report != nil || next.Attempt == "" || next.Attempt == old.Attempt || !next.LaunchReady {
					t.Fatalf("the old unreported attempt must give way to a launch-ready attempt: prior %+v, slot %+v", prior, next)
				}
				starts, stops, releases := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Stop")), len(r.rt.CallsOf("Release"))
				for range 3 {
					r.reconcile("after Dispatch made the replacement ready")
				}
				got := r.rt.CallsOf("Spawn")[starts:]
				if len(got) != 1 || got[0].Spec.Repository.String() != wantRepo || r.launches(next.Attempt) != 1 {
					worker := m.View().Claim
					t.Fatalf("replacement %s started %d workers and has launch %d; want one worker in %s. Claim state %s, pending %+v",
						next.Attempt, len(got), r.launches(next.Attempt), wantRepo, worker.State, worker.Pending)
				}
				if len(r.rt.CallsOf("Stop")) != stops || len(r.rt.CallsOf("Release")) != releases || len(r.rt.CallsOf("Resume")) != 0 {
					t.Fatal("the replacement touched the process or session of the ended launch")
				}
			})
		}
	}
}

type unavailableStopHistory struct{ *dispatch.HTTPClient }

func (unavailableStopHistory) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errors.New("event pages are unavailable")
}

func (unavailableStopHistory) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, errors.New("event history is unavailable")
}

type replayWriter struct {
	process *os.Process
	done    chan struct{}
	writes  string
}

func startReplayWriter(ctx context.Context, dir string) (*replayWriter, error) {
	writes := filepath.Join(dir, "writes")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `
		/bin/sh -c 'while :; do date -u +%s%N >>"$1"; sleep 1; done' writer "$1" &
		writer=$!
		printf '%s\n' "$writer" > "$2"
		trap 'wait "$writer"; exit 0' TERM
		wait "$writer"
	`, "agent", writes, filepath.Join(dir, "writer.pid"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	agent := &replayWriter{process: cmd.Process, done: make(chan struct{}), writes: writes}
	go func() {
		_ = cmd.Wait()
		close(agent.done)
	}()
	return agent, nil
}

func (w *replayWriter) stop(ctx context.Context) error {
	select {
	case <-w.done:
		return nil
	default:
	}
	if err := syscall.Kill(-w.process.Pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *replayWriter) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func (w *replayWriter) lastWrite() time.Time {
	raw, err := os.ReadFile(w.writes)
	if err != nil {
		return time.Time{}
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return time.Time{}
	}
	ns, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func (w *replayWriter) pid(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(w.writes), "writer.pid"))
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || parseErr != nil || pid <= 1 {
		t.Fatalf("read the worker's background writer: pid %d, read error %v, parse error %v", pid, err, parseErr)
	}
	return pid
}

func TestRosterRecoversMissedStopAndTodoBeforeStartingAReplacement(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRigOn(t, false, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
	r.w.dispatch = unavailableStopHistory{r.client}
	r.patch(map[string]string{"repo": "acme/widgets"})
	st, sup := r.w.bootStore, r.w.outbox.supervisor
	sup.deps.TaskClaim = st.HasTaskClaim
	var logs syncBuffer
	r.w.log = slog.New(slog.NewTextHandler(&logs, nil))
	r.w.engine = workflow.New(r.w.records, workflow.Config{Project: r.w.dispatchProject, Repositories: testRepositories}, r.w.log, workflowtest.Core)
	r.w.admission = admit.New(r.w.records, r.w.engine, 1, r.w.dispatchProject, r.w.log)
	r.w.admission.UseTaskAdmission(r.client.WorkflowSnapshot, r.w.wakeIssueReconcile)
	r.w.admission.UseTaskWorkReadiness(r.w.taskWorkNeedsSlot)
	r.w.handlers = admit.Handlers(r.w.records, r.w.dispatchProject, r.w.engine, r.w.admission)
	r.queue.lifecycleHandlers = r.w.handlers
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	var writerMu sync.Mutex
	var writers []*replayWriter
	var overlapped bool
	startWriter := func(context.Context) error {
		writerMu.Lock()
		defer writerMu.Unlock()
		if len(writers) > 0 && !writers[0].exited() {
			overlapped = true
		}
		agent, err := startReplayWriter(t.Context(), t.TempDir())
		if err == nil {
			writers = append(writers, agent)
		}
		return err
	}
	r.rt.OnSpawn, r.rt.OnResume = startWriter, startWriter
	r.reconcile("to take the original task")
	r.reconcile("to launch the original worker")
	before, slot := r.read()
	old, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
	if err != nil || !found || old.ProcessLocator == nil || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("original launch = %+v, found %t, error %v, starts %d", old, found, err, len(r.rt.CallsOf("Spawn")))
	}
	writerMu.Lock()
	if len(writers) != 1 {
		writerMu.Unlock()
		t.Fatal("the original launch did not start exactly one real process")
	}
	originalWriter := writers[0]
	writerMu.Unlock()
	testwait.Eventually(t, "the original worker's writer to run", func() bool { return !originalWriter.lastWrite().IsZero() })
	originalPID := originalWriter.pid(t)
	r.rt.HoldStop(func(loc runtime.Locator) {
		if loc.Claim == old.ProcessLocator.Claim && loc.Incarnation == old.ProcessLocator.Incarnation {
			if err := originalWriter.stop(r.ctx); err != nil {
				t.Errorf("end original worker process %d and writer %d: %v", originalWriter.process.Pid, originalPID, err)
			}
		}
	})
	machine, unpin, found, err := sup.MachineOf(r.ctx, old.Claim)
	if err != nil || !found {
		t.Fatalf("read the original worker: found %t, error %v", found, err)
	}
	defer unpin()
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(old.Claim, conn)
	process := issueRig{t: t, ctx: r.ctx}
	process.sayReady(old.Claim, machine)
	r.reconcile("to deliver the original task to its worker")
	testwait.Returns(t, "the original worker to receive its task", machine.Wait)
	oldSession := machine.Claim().Session
	if allowed, err := r.client.TaskLaunchEligible(r.ctx, old.TaskLaunch, oldSession, old.TaskLaunchProof); err != nil || !allowed {
		t.Fatalf("Dispatch did not authorize the original launch before the stop: eligible %t, error %v", allowed, err)
	}
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != old.BindingID {
		t.Fatalf("the original worker received %+v, want its bound delivery %s once", prompts, old.BindingID)
	}
	if _, err := st.Pool().Exec(r.ctx, `update issues set last_dispatch_seq = $2, handed_over = true,
		dispatch_status = 'in_progress', repo = $3, github_repo = $3, default_branch = 'main'
		where key = $1`, r.issue, before.Revision, "acme/widgets"); err != nil {
		t.Fatal(err)
	}

	originalIsStale := func(status string) {
		t.Helper()
		if allowed, err := r.client.TaskLaunchEligible(r.ctx, old.TaskLaunch, oldSession, old.TaskLaunchProof); allowed || !dispatch.ReportConflict(err) {
			t.Fatalf("Dispatch authorizes the original launch at %s: eligible %t, error %v", status, allowed, err)
		}
	}
	stop := r.move("backlog")
	originalIsStale("backlog")
	todo := r.move("todo")
	if _, selected := r.read(); selected.Attempt != old.Attempt {
		t.Fatalf("the original attempt changed before the roster read: %s, want %s", selected.Attempt, old.Attempt)
	}
	originalIsStale("todo")
	events := []string{intake.DispatchEventID(stop.Event), intake.DispatchEventID(todo.Event)}
	applied, err := intake.Applied(r.ctx, st.Pool(), "dispatch", events)
	if err != nil || stop.Revision <= before.Revision || todo.Revision <= stop.Revision ||
		applied[events[0]] || applied[events[1]] || r.stoppedBy() != "" {
		t.Fatalf("want the Stop and Todo committed and neither applied locally: before %d, stop %d, todo %d, applied %v, error %v",
			before.Revision, stop.Revision, todo.Revision, applied, err)
	}
	disconnectedAt := time.Now()
	testwait.Eventually(t, "the original writer to keep writing before recovery",
		func() bool { return originalWriter.lastWrite().After(disconnectedAt) })
	t.Logf("the original launch, attempt %s launch %d, agent PID %d, writer PID %d, wrote at %s before recovery",
		old.Attempt, old.Launch, originalWriter.process.Pid, originalPID, originalWriter.lastWrite())
	q := r.queue
	q.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return r.w.applyTaskSnapshot(ctx, snapshot, r.client, nil)
	}
	readRoster := func() {
		t.Helper()
		pass := &rosterPass{}
		q.mu.Lock()
		q.pass = pass
		q.mu.Unlock()
		if err := q.readRoster(r.ctx); err != nil {
			t.Fatalf("read the roster: %v", err)
		}
		testwait.Returns(t, "the roster's issue read to finish", pass.offered.Wait)
		q.mu.Lock()
		q.pass = nil
		q.mu.Unlock()
	}
	for range 3 {
		readRoster()
	}

	applied, err = intake.Applied(r.ctx, st.Pool(), "dispatch", events)
	stopReads, readErr := intake.Applied(r.ctx, st.Pool(), taskStopReadSource, events)
	if err != nil || readErr != nil || applied[events[0]] || !applied[events[1]] || !stopReads[events[0]] || r.stoppedBy() != "" {
		t.Fatalf("roster event receipts %v (%v), stop read receipts %v (%v), held by %q; want recovery without a delivered stop receipt",
			applied, err, stopReads, readErr, r.stoppedBy())
	}
	readmitted := readIssue(t, r.w.pool, r.issue)
	if readmitted.Generation != 2 || readmitted.ReadmittedSeq != todo.Revision {
		t.Fatalf("the roster did not readmit generation 2 on Todo %d: %+v", todo.Revision, readmitted)
	}
	recoveredAt := time.Now()
	ended, err := st.ReadTaskLaunch(r.ctx, old.TaskLaunch, old.TeamRun)
	if err != nil || ended.EndedAt == nil {
		t.Fatalf("the roster left the original launch unended: %+v, error %v", ended, err)
	}
	if !originalWriter.exited() || syscall.Kill(originalPID, 0) == nil {
		t.Fatalf("recovery recorded launch %d ended but original agent %d or writer %d is still alive", old.Launch, originalWriter.process.Pid, originalPID)
	}
	lastOriginalWrite := originalWriter.lastWrite()
	if lastOriginalWrite.After(recoveredAt) {
		t.Fatalf("the old writer wrote at %s after reconciliation completed at %s", lastOriginalWrite, recoveredAt)
	}
	var endRow record.OutboxRow
	if err := st.Pool().QueryRow(r.ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'end_session' and payload->>'role' = 'tester'`, r.issue).
		Scan(&endRow.ID, &endRow.Kind, &endRow.Issue, &endRow.Payload); err != nil {
		t.Fatalf("read the workflow's end-session outbox row: %v", err)
	}
	runner := &outbox{pool: st.Pool(), records: r.w.records, trees: st, supervisor: sup,
		project: r.w.projectID, dispatchProject: r.w.dispatchProject, now: time.Now, log: r.w.log}
	if err := runner.runRow(pg.Worker(r.ctx, pg.ClassOutbox), endRow); err != nil {
		t.Fatalf("run the workflow's end-session outbox row %d: %v", endRow.ID, err)
	}
	var endPending bool
	if err := st.Pool().QueryRow(r.ctx, `select exists (select from outbox where id = $1)`, endRow.ID).Scan(&endPending); err != nil || endPending {
		t.Fatalf("the workflow's end-session outbox row %d is still pending: %t, error %v", endRow.ID, endPending, err)
	}
	starts := func() []fake.Call {
		return append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...)
	}
	observed, err := r.rt.Probe(r.ctx, *old.ProcessLocator)
	if err != nil || observed.Kind != runtime.Gone {
		t.Fatalf("the original process = %+v, error %v, want it gone", observed, err)
	}
	if count := len(starts()); count != 1 {
		t.Fatalf("the roster started %d workers before the resumed issue became active, want the original start only", count)
	}

	r.receive(r.move("in_progress"))
	if err := r.w.readRankOrder(r.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.w.applyOwedAdmissionPass(r.ctx, "roster-replacement-slot", intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("run the readmitted root's admission pass: %v", err)
	}
	local, err := r.w.readLocalTaskIssueFacts(r.ctx, r.issue)
	if err != nil || !local.admitted {
		t.Fatalf("the readmitted root has no slot after becoming active: %+v, error %v", local, err)
	}
	for range 3 {
		readRoster()
	}
	after, next := r.read()
	if next.Attempt == "" || next.Attempt == old.Attempt || !next.LaunchReady {
		t.Fatalf("Dispatch at revision %d selected %+v, want a new launch-ready attempt after %s", after.Revision, next, old.Attempt)
	}
	replacement, found, err := st.LatestTaskLaunch(r.ctx, r.issue, next.Key, next.Attempt)
	launched := starts()
	if err != nil || !found || replacement.BindingID == "" || replacement.BindingID == old.BindingID ||
		replacement.ProcessGeneration <= old.ProcessGeneration || replacement.ProcessLocator == nil || replacement.EndedAt != nil ||
		replacement.ProcessLocator.Incarnation == old.ProcessLocator.Incarnation || len(launched) != 2 ||
		launched[1].Spec.Claim != replacement.Claim || launched[1].Spec.Generation != replacement.ProcessGeneration {
		t.Fatalf("the roster left Dispatch at revision %d with replacement %+v, found %t, error %v and %d total starts",
			after.Revision, replacement, found, err, len(launched))
	}
	writerMu.Lock()
	if overlapped || len(writers) != 2 {
		writerMu.Unlock()
		t.Fatalf("real process starts: %d, overlapped with the old writer: %t; want exactly two ordered starts", len(writers), overlapped)
	}
	replacementWriter := writers[1]
	writerMu.Unlock()
	testwait.Eventually(t, "the replacement worker's writer to run", func() bool {
		return replacementWriter.lastWrite().After(lastOriginalWrite)
	})
	t.Logf("the replacement launch, attempt %s launch %d, agent PID %d, writer PID %d, started after the original launch ended",
		replacement.Attempt, replacement.Launch, replacementWriter.process.Pid, replacementWriter.pid(t))
	if allowed, err := r.client.TaskLaunchEligible(r.ctx, old.TaskLaunch, oldSession, old.TaskLaunchProof); allowed || !dispatch.ReportConflict(err) {
		t.Fatalf("Dispatch did not refuse the original launch as stale: eligible %t, error %v", allowed, err)
	}
	replacementMachine, unpinReplacement, found, err := sup.MachineOf(r.ctx, replacement.Claim)
	if err != nil || !found {
		t.Fatalf("read the replacement worker: found %t, error %v", found, err)
	}
	defer unpinReplacement()
	replacementConn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(replacement.Claim, replacementConn)
	process.sayReady(replacement.Claim, replacementMachine)
	readRoster()
	testwait.Returns(t, "the replacement worker to receive its task", replacementMachine.Wait)
	if prompts := replacementConn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != replacement.BindingID {
		t.Fatalf("the replacement received %+v, want its new binding %s once", prompts, replacement.BindingID)
	}
	if prompts, count := len(conn.Prompts()), len(starts()); prompts != 1 || count != 2 {
		t.Fatalf("the original connection received %d prompts and the runtime started %d processes, want 1 prompt and 2 starts", prompts, count)
	}
	replacementSession := replacementMachine.Claim().Session
	if allowed, err := r.client.TaskLaunchEligible(r.ctx, replacement.TaskLaunch, replacementSession, replacement.TaskLaunchProof); err != nil || !allowed {
		t.Fatalf("Dispatch did not authorize the replacement launch: eligible %t, error %v", allowed, err)
	}
	endRequests := func() (ids []int64) {
		t.Helper()
		if err := st.Pool().QueryRow(r.ctx, `select coalesce(array_agg(id order by id), '{}') from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'`, r.issue).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	beforeNotices := endRequests()
	stops := len(r.rt.CallsOf("Stop"))
	r.receive(stop)
	r.receive(todo)
	if len(starts()) != 2 || len(r.rt.CallsOf("Stop")) != stops || r.stoppedBy() != "" {
		t.Fatal("the late stop or Todo changed the replacement's state")
	}
	observed, err = r.rt.Probe(r.ctx, *replacement.ProcessLocator)
	if err != nil || observed.Kind == runtime.Gone {
		t.Fatalf("the replacement process after late notices = %+v, error %v", observed, err)
	}
	kept, err := st.ReadTaskLaunch(r.ctx, replacement.TaskLaunch, replacement.TeamRun)
	if err != nil || kept.EndedAt != nil {
		t.Fatalf("the replacement launch after late notices = %+v, error %v", kept, err)
	}
	if afterNotices := endRequests(); !slices.Equal(beforeNotices, afterNotices) {
		t.Fatalf("late notices changed the pending end-session requests from %v to %v", beforeNotices, afterNotices)
	}
	if replacementWriter.exited() || !originalWriter.lastWrite().Equal(lastOriginalWrite) {
		t.Fatal("the old writer wrote again or the late receipt ended the replacement writer")
	}
}

func newBacklogReopenRig(t *testing.T) *backlogReopenRig {
	t.Helper()
	return newBacklogReopenRigOf(t, false)
}

func newBacklogReopenRigOf(t *testing.T, child bool) *backlogReopenRig {
	t.Helper()
	return newBacklogReopenRigOn(t, child, scratchDispatchOptions{})
}

func newBacklogReopenRigOn(t *testing.T, child bool, options scratchDispatchOptions) *backlogReopenRig {
	t.Helper()
	const project = "LEGION"
	ctx := t.Context()
	board := startScratchDispatchOn(t, options)
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": project, "name": "Backlog reopen proof"}, nil, asPerson)
	created := map[string]any{"project": project, "title": "Started task", "labels": []string{"legion"}}
	var parent scratchIssue
	if child {
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Parent", "labels": []string{"legion"}}, &parent, asPerson)
		dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+parent.Key,
			map[string]string{"status": "in_progress"}, nil, asPerson)
		created = map[string]any{"project": project, "title": "Started task", "parent": parent.Key}
	}
	var issue scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", created, &issue, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]string{"status": "in_progress"}, nil, asPerson)
	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "")
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Started task', 'testing', 1, 'in_progress', 'A', 1)`, issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatal(err)
	}
	plan, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: backlogReopenTask, Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)},
		},
	})
	if err != nil || len(plan.Tasks) != 1 {
		t.Fatalf("select the checking task: %+v, %v", plan, err)
	}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: client, dispatchProject: project, projectID: "legion",
		log: quietLogger(), now: time.Now, records: record.NewStore()}
	r := &backlogReopenRig{t: t, ctx: ctx, board: board, client: client, w: w, issue: issue.Key}
	if child {
		if _, err := client.PutTaskPlan(ctx, parent.Key, workflow.PlanID(parent.Key, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
				{ID: "delegate", Role: "implementer", ChildIssue: issue.Key, Needs: []string{}},
			},
		}); err != nil {
			t.Fatalf("bind the child to its parent's plan: %v", err)
		}
	}
	r.restart()
	return r
}

func (r *backlogReopenRig) restart() {
	r.t.Helper()
	process := newIssueRig(r.t)
	process.sup.store, process.sup.deps.Store, process.sup.deps.Specs = r.w.bootStore, r.w.bootStore, custodyPlacementSpecs{}
	w := &workflowRuntime{pool: r.w.pool, bootStore: r.w.bootStore, dispatch: r.client, dispatchProject: r.w.dispatchProject,
		projectID: r.w.projectID, log: quietLogger(), now: time.Now, records: record.NewStore(), outbox: &outbox{supervisor: process.sup}}
	queue, err := newTaskIssueQueue(w, r.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		r.t.Fatal(err)
	}
	w.taskIssues = queue
	r.w, r.queue, r.rt = w, queue, process.rt
}

func (r *backlogReopenRig) launches(attempt string) int {
	r.t.Helper()
	_, slot := r.read()
	launch, found, err := r.w.bootStore.LatestTaskLaunch(r.ctx, r.issue, slot.Key, attempt)
	if err != nil {
		r.t.Fatal(err)
	}
	if !found {
		return 0
	}
	return int(launch.Launch)
}

func (r *backlogReopenRig) read() (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, slot := range snapshot.Tasks {
		if slot.ID == backlogReopenTask {
			return snapshot, slot
		}
	}
	r.t.Fatalf("%s has no slot for %s: %+v", r.issue, backlogReopenTask, snapshot.Tasks)
	return snapshot, dispatch.WorkflowTaskSlot{}
}

func (r *backlogReopenRig) reconcile(why string) {
	r.t.Helper()
	snapshot, _ := r.read()
	if err := r.w.applyTaskSnapshot(r.ctx, snapshot, r.client, nil); err != nil {
		r.t.Fatalf("reconcile %s %s: %v", r.issue, why, err)
	}
}

func (r *backlogReopenRig) attempts() (all []string, current, team string) {
	r.t.Helper()
	snapshot, slot := r.read()
	for _, a := range snapshot.Attempts {
		if a.TaskKey != slot.Key {
			continue
		}
		all = append(all, a.ID)
		if a.Current {
			if current != "" {
				r.t.Fatalf("%s has two current attempts for %s", r.issue, slot.Key)
			}
			current, team = a.ID, a.TeamRun
		}
	}
	return all, current, team
}

func (r *backlogReopenRig) move(status string) intake.IssueHint {
	r.t.Helper()
	return r.patch(map[string]string{"status": status})
}

func (r *backlogReopenRig) patch(fields map[string]string) intake.IssueHint {
	r.t.Helper()
	before, err := r.client.IssueRow(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue, fields, nil, asPerson)
	events, err := r.client.EventsAfter(r.ctx, r.issue, before.LastSeq)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, raw := range events {
		var event struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatal(err)
		}
		if event.Type == "issue.updated" {
			return intake.IssueHint{Issue: r.issue, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: true}
		}
	}
	r.t.Fatalf("Dispatch recorded no issue.updated for patch of %s: %v", r.issue, fields)
	return intake.IssueHint{}
}

func (r *backlogReopenRig) receive(hint intake.IssueHint) {
	r.t.Helper()
	if err := r.queue.reconcile(r.ctx, hint); err != nil {
		r.t.Fatalf("apply the committed move of %s at %d: %v", r.issue, hint.Revision, err)
	}
}

func TestRepositoryCorrectionStartsOneTaskWorkerAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	const before, after = "acme/widgets", "acme/gadgets"
	for _, tc := range []struct {
		name, corrected string
		running         bool
	}{
		{name: "running worker", corrected: after, running: true},
		{name: "confirmed launch without a worker", corrected: after},
		{name: "duplicate unchanged update", corrected: "ACME/Widgets", running: true},
		{name: "duplicate exact update", corrected: before, running: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBacklogReopenRigOn(t, false, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
			r.patch(map[string]string{"repo": before})
			st := r.w.bootStore
			r.w.outbox.supervisor.deps.TaskClaim = st.HasTaskClaim
			r.reconcile("to take the task")
			snapshot, slot := r.read()
			attempt, found := taskAttemptOf(snapshot, slot.Attempt)
			if !found || len(attempt.Launches) != 0 {
				t.Fatalf("before the first launch, selected attempt = %+v, found %t", attempt, found)
			}
			if tc.running {
				r.reconcile("to start the old worker")
			} else {
				worker, err := claim.AgentToken(r.w.projectID, r.issue, claim.Agent(taskSlotName(taskAgentKey(snapshot, attempt))))
				if err != nil {
					t.Fatal(err)
				}
				launch, err := st.ReserveTaskLaunch(r.ctx, claim.TaskLaunch{
					Issue: r.issue, Task: slot.Key, Attempt: slot.Attempt, Launch: 1,
				}, slot.TeamRun, worker)
				if err != nil {
					t.Fatal(err)
				}
				binding, err := taskLaunchBinding(snapshot, attempt, slot, launch, taskAgentKey(snapshot, attempt))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.client.ConfirmTaskLaunch(r.ctx, r.issue, launch.Attempt, launch.Launch, binding); err != nil {
					t.Fatal(err)
				}
			}
			old, held, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
			if err != nil || !held || (old.ProcessLocator != nil) != tc.running {
				t.Fatalf("first launch = %+v, found %t, error %v", old, held, err)
			}
			runtime := r.rt
			spawns, resumes := len(runtime.CallsOf("Spawn")), len(runtime.CallsOf("Resume"))
			hint := r.patch(map[string]string{"repo": tc.corrected})
			r.restart()
			r.w.outbox.supervisor.deps.Runtime = runtime
			r.w.outbox.supervisor.deps.TaskClaim = st.HasTaskClaim
			r.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				return r.w.applyTaskSnapshot(ctx, snapshot, r.client, nil)
			}
			for range 3 {
				r.receive(hint)
			}
			seen, selected, _ := r.attempts()
			got := runtime.CallsOf("Spawn")[spawns:]
			if resumed := len(runtime.CallsOf("Resume")) - resumes; resumed != 0 {
				t.Fatalf("the repository update resumed %d worker processes in addition to %d fresh starts", resumed, len(got))
			}
			if tc.corrected != after {
				if len(seen) != 1 || selected != old.Attempt || len(got) != 0 {
					t.Fatalf("same repository left attempts %v, selected %s, and started %d workers", seen, selected, len(got))
				}
				return
			}
			if len(seen) != 2 || selected == old.Attempt || len(got) != 1 || got[0].Spec.Repository.String() != after {
				t.Fatalf("correction left attempts %v, selected %s, and started %+v; want one new worker in %s", seen, selected, got, after)
			}
			ended, err := st.ReadTaskLaunch(r.ctx, old.TaskLaunch, old.TeamRun)
			if err != nil || ended.EndedAt == nil {
				t.Fatalf("the original local launch did not end: %+v, %v", ended, err)
			}
			stops := runtime.CallsOf("Stop")
			if tc.running && (len(stops) != 1 || stops[0].Locator.Incarnation != old.ProcessLocator.Incarnation) ||
				!tc.running && len(stops) != 0 {
				t.Fatalf("stopped %+v after correcting the original launch %+v", stops, old)
			}
		})
	}
}

func (r *backlogReopenRig) stoppedBy() string {
	r.t.Helper()
	var by string
	if err := r.w.pool.QueryRow(r.ctx, `select stopped_by from issues where key = $1`, r.issue).Scan(&by); err != nil {
		r.t.Fatal(err)
	}
	return by
}

func (r *backlogReopenRig) openWhileParked(known ...string) {
	r.t.Helper()
	snapshot, slot := r.read()
	all, current, _ := r.attempts()
	if snapshot.Status != "backlog" || r.stoppedBy() != r.issue {
		r.t.Fatalf("premise: %s must still be parked by its own Backlog move: status %s, stopped by %q", r.issue, snapshot.Status, r.stoppedBy())
	}
	if slot.ClosedAt != nil || slot.Attempt != "" || current != "" {
		r.t.Fatalf("after its agents ended, the stopped task is not open again while parked (R57): closed at %v by release %s (stop release %s), team %q, release required %t, held attempt %q, current %q",
			slot.ClosedAt, slot.ReleaseID, stopTaskReleaseID(r.issue, slot), slot.TeamRun, slot.ReleaseRequired, slot.Attempt, current)
	}
	if len(all) != len(known) || slices.ContainsFunc(known, func(id string) bool { return !slices.Contains(all, id) }) {
		r.t.Fatalf("while parked the task has attempts %v, want only %v and no start", all, known)
	}
}

func (r *backlogReopenRig) endsReachedDispatch(original string) {
	r.t.Helper()
	snapshot, slot := r.read()
	local, err := r.w.bootStore.TaskLaunches(r.ctx, r.issue, slot.Key)
	if err != nil {
		r.t.Fatal(err)
	}
	checked := 0
	for _, launch := range local {
		if launch.Attempt != original {
			continue
		}
		if launch.ExecutionEndedAt == nil {
			r.t.Fatalf("premise: launch %d of %s must have a recorded end: %+v", launch.Launch, original, launch)
		}
		for _, a := range snapshot.Attempts {
			for _, l := range a.Launches {
				if a.ID != original || l.Number != launch.Launch {
					continue
				}
				if !l.Retired || l.EndedAt == nil || !l.EndedAt.Equal(*launch.ExecutionEndedAt) {
					r.t.Fatalf("after the open Dispatch reads launch %d of %s as retired %v, ended at %v, want retired with its end %v",
						l.Number, original, l.Retired, l.EndedAt, launch.ExecutionEndedAt)
				}
				checked++
			}
		}
	}
	if checked == 0 {
		r.t.Fatalf("premise: the original attempt %s must have a launch in Dispatch and locally", original)
	}
}

func TestAStoppedTaskOpensWhileParkedAndRunsOnceAfterTheTodo(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRig(t)
	r.reconcile("to start the task")
	_, original, team := r.attempts()
	if original == "" || team == "" {
		t.Fatalf("the task must start with known custody: attempt %q, team %q", original, team)
	}
	r.receive(r.move("backlog"))
	if by := r.stoppedBy(); by != r.issue {
		t.Fatalf("the person's Backlog move left %s stopped by %q", r.issue, by)
	}
	r.reconcile("while parked")
	r.openWhileParked(original)
	r.reconcile("again while parked")
	r.openWhileParked(original)

	todo := r.move("todo")
	r.receive(todo)
	if by := r.stoppedBy(); by != "" {
		t.Fatalf("the person's todo left %s stopped by %q", r.issue, by)
	}
	r.move("in_progress")
	r.reconcile("after the todo")
	all, resumed, resumedTeam := r.attempts()
	if resumed == "" || resumed == original || resumedTeam != team || len(all) != 2 {
		t.Fatalf("after the todo the task has attempts %v with current %q of team %q, want one new attempt of team %s besides %s",
			all, resumed, resumedTeam, team, original)
	}
	r.reconcile("to launch the new attempt")
	if n, spawns := r.launches(resumed), len(r.rt.CallsOf("Spawn")); n != 1 || spawns != 1 {
		t.Fatalf("the new attempt %s has launch %d and the runtime %d spawns, want one launch", resumed, n, spawns)
	}
	r.receive(todo)
	r.reconcile("after a second delivery of the todo")
	if again, current, _ := r.attempts(); current != resumed || len(again) != 2 {
		t.Fatalf("a second delivery of the same todo left attempts %v with current %q, want only %s besides %s", again, current, resumed, original)
	}
	if n, spawns := r.launches(resumed), len(r.rt.CallsOf("Spawn")); n != 1 || spawns != 1 {
		t.Fatalf("a second delivery of the same todo left launch %d and %d spawns, want the one launch", n, spawns)
	}

	// A second Backlog move and todo stop the started attempt and start exactly one more.
	r.receive(r.move("backlog"))
	// The agent's session recorded its end; the outbox has not delivered it to Dispatch yet.
	if _, err := r.w.pool.Exec(r.ctx, `update task_agent_launches set execution_ended_at = date_trunc('milliseconds', now())
		where attempt = $1::uuid and execution_ended_at is null`, resumed); err != nil {
		t.Fatal(err)
	}
	r.reconcile("while parked a second time")
	r.openWhileParked(original, resumed)
	r.endsReachedDispatch(resumed)
	second := r.move("todo")
	r.receive(second)
	r.move("in_progress")
	r.reconcile("after the second todo")
	all, third, thirdTeam := r.attempts()
	if third == "" || third == resumed || third == original || thirdTeam != team || len(all) != 3 {
		t.Fatalf("after the second todo the task has attempts %v with current %q of team %q, want one new attempt of team %s besides %s and %s",
			all, third, thirdTeam, team, original, resumed)
	}
	r.reconcile("to launch the third attempt")
	r.receive(second)
	r.reconcile("after a second delivery of the second todo")
	if again, current, _ := r.attempts(); current != third || len(again) != 3 {
		t.Fatalf("a second delivery of the second todo left attempts %v with current %q, want only %s", again, current, third)
	}
	if n, spawns := r.launches(third), len(r.rt.CallsOf("Spawn")); n != 1 || spawns != 2 {
		t.Fatalf("the third attempt %s has launch %d and the runtime %d spawns, want one launch each for it and %s", third, n, spawns, resumed)
	}
	t.Logf("attempt %s of team %s ended at the Backlog move; the task opened while parked; each todo started one attempt (%s, then %s)",
		original, team, resumed, third)
}

// A grant that a stop closed and nothing opened, after a crash between the close and the open or by
// an earlier build, opens on the next read of the issue once its agents have ended, by a new daemon.
func TestAStoppedTaskClosedWithoutItsOpenOpensOnTheNextRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		resume bool
	}{
		{name: "still parked"},
		{name: "resumed before the open", resume: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBacklogReopenRig(t)
			r.reconcile("to start the task")
			_, original, team := r.attempts()
			r.receive(r.move("backlog"))
			snapshot, slot := r.read()
			if err := r.w.releaseTaskGrant(r.ctx, r.client, snapshot, slot, team, ""); err != nil {
				t.Fatalf("close the grant and end its agents as the daemon did before it crashed: %v", err)
			}
			if _, closed := r.read(); closed.ClosedAt == nil || closed.Attempt != original {
				t.Fatalf("premise: the stop must leave the grant closed on %s: %+v", original, closed)
			}
			r.restart()
			if row.resume {
				r.receive(r.move("todo"))
				r.move("in_progress")
			}
			r.reconcile("after the restart")
			if !row.resume {
				r.openWhileParked(original)
				return
			}
			if _, opened := r.read(); opened.ClosedAt != nil {
				t.Fatalf("the resumed issue's read left the closed grant closed: %+v", opened)
			}
			r.reconcile("after the open")
			all, resumed, resumedTeam := r.attempts()
			if resumed == "" || resumed == original || resumedTeam != team || len(all) != 2 {
				t.Fatalf("after the open the task has attempts %v with current %q of team %q, want one new attempt of team %s besides %s",
					all, resumed, resumedTeam, team, original)
			}
		})
	}
}

// A task its architect or a person closed for itself, under the release name Dispatch chose, stays
// closed: the issue was parked and resumed before, but no stop held it when the task closed.
func TestATaskItsArchitectStoppedStaysStopped(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRig(t)
	r.reconcile("to start the task")
	_, original, team := r.attempts()
	if original == "" || team == "" {
		t.Fatalf("the task must start with known custody: attempt %q, team %q", original, team)
	}
	r.receive(r.move("backlog"))
	r.reconcile("while parked")
	r.openWhileParked(original)
	r.receive(r.move("todo"))
	r.move("in_progress")
	r.reconcile("after the todo")
	_, resumed, _ := r.attempts()
	if resumed == "" || resumed == original {
		t.Fatalf("premise: the todo must start a new attempt besides %s, got %q", original, resumed)
	}
	r.reconcile("to launch the new attempt")
	_, slot := r.read()
	closed, err := r.client.CloseTaskRelease(r.ctx, r.issue, slot.Key, dispatch.TaskReleaseClose{TeamRun: slot.TeamRun, Attempt: slot.Attempt})
	if err != nil || closed.ClosedAt == nil || !dispatchNamedRelease(closed.ReleaseID) {
		t.Fatalf("the architect's own close of the task: %+v, %v", closed, err)
	}
	if _, err := r.w.pool.Exec(r.ctx, `update task_agent_launches set execution_ended_at = date_trunc('milliseconds', now())
		where attempt = $1::uuid and execution_ended_at is null`, resumed); err != nil {
		t.Fatal(err)
	}
	for _, why := range []string{"after the architect's close", "again", "a third time"} {
		r.reconcile(why)
	}
	r.restart()
	r.reconcile("after a restart")
	r.receive(r.move("backlog"))
	r.reconcile("while parked again")
	r.receive(r.move("todo"))
	r.move("in_progress")
	r.reconcile("after the second todo")
	r.reconcile("once more")
	all, current, _ := r.attempts()
	if _, slot := r.read(); len(all) != 2 || current != "" && current != resumed || slot.ClosedAt == nil || slot.ReleaseID != closed.ReleaseID {
		t.Fatalf("after the architect closed the task: attempts %v (current %q), closed at %v by release %s; want only %s and %s and the task still closed by %s",
			all, current, slot.ClosedAt, slot.ReleaseID, original, resumed, closed.ReleaseID)
	}
}

// A task that stood stopped at the workflow import stays closed, also when its issue was parked then.
// Without the import's record the same close opens (TestAStoppedTaskClosedWithoutItsOpenOpensOnTheNextRead).
func TestATaskStoppedAtTheImportStaysStopped(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRig(t)
	r.reconcile("to start the task")
	_, original, team := r.attempts()
	r.receive(r.move("backlog"))
	snapshot, slot := r.read()
	if err := r.w.releaseTaskGrant(r.ctx, r.client, snapshot, slot, team, ""); err != nil {
		t.Fatalf("close the grant under a name Dispatch chooses, as the import does: %v", err)
	}
	if _, err := r.w.pool.Exec(r.ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', gen_random_uuid(), 1, '[]', '{}', jsonb_build_object('stopped_tasks', jsonb_build_array($2::text),
			'attempts', jsonb_build_array(jsonb_build_object('id', $3::text, 'task', $2::text, 'team_run', $4::text))), now())`,
		r.issue, slot.ID, original, team); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.reconcile("while parked")
	r.reconcile("again while parked")
	if _, slot := r.read(); slot.ClosedAt == nil || slot.Attempt != original {
		t.Fatalf("the task the import closed opened while parked: %+v", slot)
	}
	r.receive(r.move("todo"))
	r.move("in_progress")
	r.reconcile("after the todo")
	r.reconcile("once more")
	all, current, _ := r.attempts()
	if _, slot := r.read(); len(all) != 1 || current != "" && current != original || slot.ClosedAt == nil {
		t.Fatalf("after the todo the task the import closed has attempts %v (current %q), closed at %v; want only %s and the task still closed",
			all, current, slot.ClosedAt, original)
	}
}

// The task of a closed issue stays closed: the release skips the open when it read the issue
// closed, and counts Dispatch's refusal of the open on an issue that closed since as done.
func TestAClosedIssuesReleaseLeavesItsTaskClosed(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-210", "build"
	var refusal atomic.Value
	refusal.Store("ISSUE_CLOSED")
	var opens atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/issues/" + issue + "/tasks/" + task + "/release/close":
			writeOutsideTaskTestJSON(t, w, map[string]any{"task": task, "release_id": custodyTestRelease, "closed_at": time.Now(), "launches": []any{}})
		case "/api/v2/issues/" + issue + "/tasks/" + task + "/release/open":
			opens.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": refusal.Load().(string), "error": "refused"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{}
	release := func(issueOpen bool) error {
		closed, owned, err := closeOwnedTaskGrant(t.Context(), client, issue, dispatch.WorkflowTaskSlot{
			Key: task, Attempt: custodyTestAttempt, TeamRun: "team",
		}, custodyTestRelease)
		if err != nil || !owned {
			t.Fatalf("close the grant: owned %t, %v", owned, err)
		}
		return work.openEndedTaskGrant(t.Context(), client, issue, "team", closed, issueOpen)
	}
	if err := release(false); err != nil || opens.Load() != 0 {
		t.Fatalf("the release of a task on an issue read closed = %v after %d opens, want done with no open", err, opens.Load())
	}
	if err := release(true); err != nil || opens.Load() != 1 {
		t.Fatalf("the release refused ISSUE_CLOSED = %v after %d opens, want done after one open", err, opens.Load())
	}
	refusal.Store("TASK_STALE")
	if err := release(true); err == nil {
		t.Fatal("another refusal of the open counted as done")
	}
}

// On a child that its parent's plan binds, which needs no legion label, a task closed for itself under
// a name Dispatch chose stays closed. The same close after a Backlog move and a todo opens: a stop lies
// between the attempt's start and the close.
func TestAnUnlabeledChildsClosedTaskOpensOnlyAfterAStopSinceItsStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		opens       bool
		stop        bool
		removeLabel bool
	}{
		{name: "closed for itself"},
		{name: "parked and resumed before the close", opens: true, stop: true},
		{name: "label removed before the close", opens: true, removeLabel: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBacklogReopenRigOf(t, true)
			r.reconcile("to start the task")
			snapshot, _ := r.read()
			_, original, _ := r.attempts()
			if original == "" || snapshot.Labeled || snapshot.Parent == nil {
				t.Fatalf("premise: the unlabeled child's task must start: attempt %q, labeled %t, bound %t", original, snapshot.Labeled, snapshot.Parent != nil)
			}
			r.reconcile("to launch the task")
			if row.stop {
				r.move("backlog")
				r.move("todo")
			}
			if row.removeLabel {
				dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue,
					map[string]any{"labels": []string{dispatch.LegionLabel}}, nil, asPerson)
				if labeled, _ := r.read(); !labeled.Labeled {
					t.Fatal("premise: the child did not get the legion label")
				}
				dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue,
					map[string]any{"labels": []string{}}, nil, asPerson)
				if unlabeled, _ := r.read(); unlabeled.Labeled || unlabeled.Parent == nil {
					t.Fatal("premise: the child must lose the label and keep its parent")
				}
			}
			_, slot := r.read()
			closed, err := r.client.CloseTaskRelease(r.ctx, r.issue, slot.Key, dispatch.TaskReleaseClose{TeamRun: slot.TeamRun, Attempt: slot.Attempt})
			if err != nil || closed.ClosedAt == nil || !dispatchNamedRelease(closed.ReleaseID) {
				t.Fatalf("close the task under a name Dispatch chooses: %+v, %v", closed, err)
			}
			if _, err := r.w.pool.Exec(r.ctx, `update task_agent_launches set execution_ended_at = date_trunc('milliseconds', now())
				where attempt = $1::uuid and execution_ended_at is null`, original); err != nil {
				t.Fatal(err)
			}
			r.reconcile("after the close")
			r.reconcile("again")
			if _, slot := r.read(); (slot.ClosedAt == nil) != row.opens {
				t.Fatalf("the closed task of the unlabeled child: closed at %v by release %s, want open %t", slot.ClosedAt, slot.ReleaseID, row.opens)
			}
		})
	}
}
