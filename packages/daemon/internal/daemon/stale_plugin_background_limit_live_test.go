//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	staleRigBackground = 18 * time.Minute
	staleRigSilence    = 16 * time.Minute
	staleAbsenceWindow = 21 * time.Minute
	staleAbsenceSample = time.Second
)

type staleAbsence struct {
	mu        sync.Mutex
	started   time.Time
	restarted time.Time
	original  staleRow
	omp       staleChildIdentity
	samples   int
	violation string
	stop      chan struct{}
	done      chan struct{}
	once      sync.Once
}

type staleAbsenceRead struct {
	At           time.Time          `json:"at"`
	Generation   uint64             `json:"generation"`
	Session      string             `json:"session"`
	Contract     int                `json:"contract"`
	Pane         staleChildIdentity `json:"pane"`
	PaneAlive    bool               `json:"paneAlive"`
	Omp          staleChildIdentity `json:"omp"`
	OmpAlive     bool               `json:"ompAlive"`
	Child        staleChildEnd      `json:"child"`
	Pending      *api.DeliveryView  `json:"pending"`
	TaskExecuted bool               `json:"taskExecuted"`
	TaskPrompts  int                `json:"taskPrompts"`
	Outputs      map[string]int     `json:"outputs"`
	ActivityAt   *time.Time         `json:"activityAt"`
	Background   bool               `json:"background"`
	Kinds        string             `json:"kinds"`
	ReadError    string             `json:"readError,omitempty"`
}

func (r *staleBackgroundLive) queueAbsenceTask() {
	l := r.byName["L"]
	r.absenceTaskMarker = "STALE-L-WAITING-" + randomSuffix(r.t)
	r.absenceTaskChild = r.newChild("L-task")
	r.workers.callTool(turnHolding(r.absenceTaskMarker), "bash", r.absenceTaskChild.bashCall())
	r.absenceTaskHeld = r.workers.hold(turnHolding(r.absenceTaskMarker))
	r.deliver(l.token, "Run the waiting background check. "+r.absenceTaskMarker)
	pending := r.claim(l.token).Pending
	if pending == nil || pending.ID == "" || pending.ConfirmedAt != nil || !strings.Contains(pending.Task, r.absenceTaskMarker) {
		r.t.Fatalf("L holds %+v, not its unconfirmed waiting task", pending)
	}
	r.absenceTask = pending
	r.appendEvidence("absence-task.jsonl", pending)
}

func (r *staleBackgroundLive) armAbsence() {
	l := r.byName["L"]
	r.awaitLogFrom("L's original generation held for background work", 0, staleSweepWithin, bootOrSweepHoldLine(l.token, string(supervise.HoldBackground)))
	row := r.row(l.token)
	if row.Generation != r.before[l.token].Generation || row.PluginContract != r.oldContract || !reportNames(row, "async-job", time.Time{}) {
		r.fail("L's absence witness is not held old-plugin work: %s", row.describe())
	}
	before := r.before[l.token]
	if row.panePID != before.panePID || row.paneTicks != before.paneTicks || row.Session != before.Session {
		r.fail("L's old-daemon pane/start identity or session changed before window one")
	}
	pid, ticks := ompUnder(r.omp, row.panePID)
	if pid <= 0 || ticks == 0 || !procRunning(pid, ticks) {
		r.fail("L's original Oh My Pi identity is unavailable at %d/%d", pid, ticks)
	}
	a := &staleAbsence{started: time.Now(), original: row, omp: staleChildIdentity{PID: pid, StartTicks: ticks}, stop: make(chan struct{}), done: make(chan struct{})}
	r.absence = a
	r.appendEvidence("absence-windows.jsonl", map[string]any{"window": 1, "started": a.started, "until": a.started.Add(staleAbsenceWindow),
		"fixedStarted": r.fixedStarted, "backgroundHours": staleRigBackground.Hours(), "silenceMinutes": staleRigSilence.Minutes(), "wakesPerMinute": 1, "burst": 1,
		"claim": l.token, "generation": row.Generation, "pane": staleChildIdentity{PID: row.panePID, StartTicks: row.paneTicks}, "omp": a.omp, "child": l.original, "task": r.absenceTask})
	read, why := r.sampleAbsence()
	if why != "" {
		r.fail("absence witness prerequisites: %s; %+v", why, read)
	}
	go func() {
		defer close(a.done)
		ticker := time.NewTicker(staleAbsenceSample)
		defer ticker.Stop()
		for {
			select {
			case <-a.stop:
				return
			case <-ticker.C:
				r.sampleAbsence()
			}
		}
	}()
	r.t.Cleanup(a.end)
	r.pass("window one starts at %s after L's background hold and unconfirmed task %s exist; original child %d/%d and Oh My Pi %d/%d pinned",
		a.started.Format(time.RFC3339Nano), r.absenceTask.ID, l.original.PID, l.original.StartTicks, pid, ticks)
}

func (a *staleAbsence) end() {
	a.once.Do(func() { close(a.stop); <-a.done })
}

func (r *staleBackgroundLive) sampleAbsence() (staleAbsenceRead, string) {
	a, l := r.absence, r.byName["L"]
	read := staleAbsenceRead{At: time.Now(), Omp: a.omp, OmpAlive: procRunning(a.omp.PID, a.omp.StartTicks),
		Child: observeChildEnd(l.original, l.child.markerFile, os.ReadFile), Outputs: r.outputs.cursors()}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	row, err := r.queryRow(l.token)
	if err != nil {
		read.ReadError = err.Error()
	} else {
		read.Generation, read.Session, read.Contract = row.Generation, row.Session, row.PluginContract
		read.Pane = staleChildIdentity{PID: row.panePID, StartTicks: row.paneTicks}
		read.ActivityAt, read.Background, read.Kinds = row.ActivityAt, row.ActivityBackground, row.ActivityKinds
		read.PaneAlive = procRunning(a.original.panePID, a.original.paneTicks)
		var pending api.DeliveryView
		err = r.st.Pool().QueryRow(ctx, `select delivery_id, task, queued_at, delivered_at, confirmed_at from pending_task_deliveries where claim_token = $1`, string(l.token)).Scan(
			&pending.ID, &pending.Task, &pending.QueuedAt, &pending.DeliveredAt, &pending.ConfirmedAt)
		if err != nil {
			read.ReadError = fmt.Sprintf("read waiting task: %v", err)
		} else {
			read.Pending = &pending
		}
	}
	_, executed := os.Stat(r.absenceTaskChild.pidFile)
	read.TaskExecuted = executed == nil || !errors.Is(executed, os.ErrNotExist)
	read.TaskPrompts = len(r.workers.promptsCarrying(r.absenceTaskMarker))
	why := ""
	switch {
	case read.ReadError != "":
		why = read.ReadError
	case read.Child.ReadError != "":
		why = read.Child.ReadError
	case read.Generation != a.original.Generation || read.Session != a.original.Session || read.Contract != r.oldContract:
		why = "L's original generation, session or old contract changed"
	case read.Pane.PID != a.original.panePID || read.Pane.StartTicks != a.original.paneTicks || !read.PaneAlive || !read.OmpAlive:
		why = "L's original pane or Oh My Pi identity ended or changed"
	case read.Child.ChildEnded || !read.Child.MarkerAbsent:
		why = "L0 ended or wrote its marker before release"
	case !read.Background || read.ActivityAt == nil || !strings.Contains(read.Kinds, "async-job"):
		why = "L's acknowledged background report disappeared"
	case read.Pending == nil || read.Pending.ID != r.absenceTask.ID || read.Pending.ConfirmedAt != nil || read.Pending.DeliveredAt != nil || !strings.Contains(read.Pending.Task, r.absenceTaskMarker):
		why = "L's waiting task changed, was sent or was confirmed while held"
	case read.TaskExecuted || read.TaskPrompts != 0:
		why = "L's waiting task executed under the old plugin"
	}
	r.appendEvidence("absence-samples.jsonl", read)
	a.mu.Lock()
	a.samples++
	if why != "" && a.violation == "" {
		a.violation = why
	}
	a.mu.Unlock()
	return read, why
}

func (r *staleBackgroundLive) assertAbsenceHeld() {
	a := r.absence
	read, why := r.sampleAbsence()
	a.mu.Lock()
	if a.violation != "" {
		why = a.violation
	}
	a.mu.Unlock()
	if why != "" {
		r.fail("held-child-task-continuity: %s; sample=%+v", why, read)
	}
}

func (r *staleBackgroundLive) observeAbsenceUntil(start time.Time) {
	until := start.Add(staleAbsenceWindow)
	for {
		r.assertAbsenceHeld()
		r.assertNoDedicatedOutput()
		if !time.Now().Before(until) {
			break
		}
		timer := time.NewTimer(staleAbsenceSample)
		<-timer.C
	}
	r.absence.mu.Lock()
	samples := r.absence.samples
	r.absence.mu.Unlock()
	r.appendEvidence("absence-windows.jsonl", map[string]any{"started": start, "ended": time.Now(), "duration": time.Since(start).String(), "samples": samples, "outputs": r.outputs.cursors()})
	r.pass("no forbidden-held-refresh-output through full %s window from %s; original generation/process/start identities and child/task custody preserved; %d samples; independent capture cursors %v",
		staleAbsenceWindow, start.Format(time.RFC3339Nano), samples, r.outputs.cursors())
}

func (r *staleBackgroundLive) firstAbsenceWindow() {
	r.assertAbsenceHeld()
	r.assertNoDedicatedOutput()
	r.outputWitness("STALE-OUTPUT-FIRST-" + randomSuffix(r.t))
	r.observeAbsenceUntil(r.absence.started)
}

func (r *staleBackgroundLive) restartHeldDaemon() {
	r.assertAbsenceHeld()
	r.assertNoDedicatedOutput()
	before := r.outputs.cursors()
	old := r.fixed
	stopped := time.Now()
	r.stopDaemon("fixed", r.fixedLegion, old)
	r.assertAbsenceHeld()
	r.startDaemon("fixed", r.fixedLegion)
	r.daemon = r.fixed.log
	r.awaitLogFrom("the restarted daemon's background hold of L", 0, staleSweepWithin, bootOrSweepHoldLine(r.byName["L"].token, string(supervise.HoldBackground)))
	r.assertAbsenceHeld()
	r.await("the stopped and restarted daemon's raw log records", staleReportWithin, func() bool {
		return old.log.firstAfter(0, func(line loggedRecord) bool { return line.Message == "legion daemon stopped" }) != nil &&
			r.daemon.firstAfter(0, func(line loggedRecord) bool { return line.Message == "legion daemon started" }) != nil
	})
	r.absence.restarted = time.Now()
	r.appendEvidence("absence-restart.jsonl", map[string]any{"stopping": stopped, "ready": r.absence.restarted, "oldDaemonPID": old.cmd.Process.Pid,
		"newDaemonPID": r.fixed.cmd.Process.Pid, "beforeCursors": before, "afterCursors": r.outputs.cursors(), "task": r.absenceTask.ID, "session": r.absence.original.Session,
		"generation": r.absence.original.Generation, "child": r.byName["L"].original, "omp": r.absence.omp})
	r.appendEvidence("absence-windows.jsonl", map[string]any{"window": 2, "started": r.absence.restarted, "until": r.absence.restarted.Add(staleAbsenceWindow), "outputs": r.outputs.cursors()})
	r.pass("only isolated daemon restarted %d -> %d on retained store; L's original child/pane/Oh My Pi, generation, session and task %s unchanged; all capture cursors continuous",
		old.cmd.Process.Pid, r.fixed.cmd.Process.Pid, r.absenceTask.ID)
}

func (r *staleBackgroundLive) secondAbsenceWindow() {
	r.assertNoDedicatedOutput()
	r.outputWitness("STALE-OUTPUT-RESTARTED-" + randomSuffix(r.t))
	r.observeAbsenceUntil(r.absence.restarted)
}

func (r *staleBackgroundLive) finishAbsence() {
	r.assertAbsenceHeld()
	r.assertNoDedicatedOutput()
	r.absence.end()
	l, was := r.byName["L"], r.row(r.byName["L"].token)
	watch := r.watchLifecycle(l, l.child, r.absenceTaskChild)
	r.flag(l.child)
	marked := r.awaitMarker(l.child)
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(l.token, seen, marked)
	now := r.awaitRegistered(l.token, was.Generation+1)
	if now.Session != was.Session || now.LaunchFailures != was.LaunchFailures {
		r.fail("L's session/accounting changed at refresh: was %+v, now %+v", was, now)
	}
	r.awaitChildRunning(r.absenceTaskChild, paneReady)
	r.absenceTaskHeld.await(&r.liveAgentProof, "the waiting task's new-contract turn after its bash call", paneReady)
	pending := r.claim(l.token).Pending
	if pending == nil || pending.ID != r.absenceTask.ID || pending.ConfirmedAt == nil {
		r.fail("replacement lost or failed to confirm original task %s: %+v", r.absenceTask.ID, pending)
	}
	r.appendEvidence("absence-task-confirmed.jsonl", pending)
	r.absenceTaskHeld.let()
	r.awaitReport(l, "async-job", marked, staleReportWithin)
	turns := r.workers.promptsCarrying(r.absenceTaskMarker)
	if len(turns) != 1 || !turns[0].at.After(marked) || !turns[0].at.After(seen.firstNew) {
		r.fail("waiting task %s opened %d model turns, not one after L0's marker and the refresh: %+v", r.absenceTask.ID, len(turns), turns)
	}
	r.awaitPasses(r.daemon.count(), 2)
	r.awaitIdle(l.token, staleReportWithin)
	if row := r.row(l.token); row.Generation != was.Generation+1 || row.PluginContract != r.fixedContract || row.Session != was.Session {
		r.fail("L refreshed more than once or lost its contract/session: %s", row.describe())
	}
	for _, d := range r.daemons {
		if eager := d.log.matching(func(line loggedRecord) bool { return line.Attrs["trigger"] == "activity" }); len(eager) != 0 {
			r.fail("completion introduced an eager activity refresh trigger: %v", recordAttrs(eager))
		}
	}
	if again := r.workers.promptsCarrying(r.absenceTaskMarker); len(again) != 1 {
		r.fail("waiting task %s ran %d times", r.absenceTask.ID, len(again))
	}
	r.assertNoDedicatedOutput()
	r.flag(r.absenceTaskChild)
	taskMarked := r.awaitMarker(r.absenceTaskChild)
	r.appendEvidence("absence-task-completed.jsonl", map[string]any{"task": r.absenceTask.ID, "session": now.Session, "generation": now.Generation,
		"contract": now.PluginContract, "childMarker": marked, "taskStarted": turns[0].at, "taskMarker": taskMarked})
	r.pass("L0 marker %s precedes one base-trigger eligible refresh to generation %d/contract %d; session %s and task %s preserved, task ran once and completed at %s; no further refresh over two pass lines",
		marked.Format(time.RFC3339Nano), now.Generation, now.PluginContract, now.Session, r.absenceTask.ID, taskMarked.Format(time.RFC3339Nano))
}

func (r *staleBackgroundLive) captureOutboxRows() {
	rows, err := r.st.Pool().Query(context.Background(), `select id, kind, issue, payload from outbox where payload->>'kind' in ('refresh-held', 'refresh-held-alert')`)
	if err != nil {
		r.fail("read dedicated output rows: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind, issue string
		var payload json.RawMessage
		if err := rows.Scan(&id, &kind, &issue, &payload); err != nil {
			r.fail("decode dedicated output row: %v", err)
		}
		channel := "owner-role"
		if kind == "controller_notice" {
			channel = "controller"
			var wire map[string]any
			_ = json.Unmarshal(payload, &wire)
			if wire["kind"] == "refresh-held-alert" {
				channel = "alert-route"
			}
		}
		r.outputs.keep(channel, fmt.Sprintf("outbox/%d/%s/%s", id, kind, issue), string(payload), 0)
	}
	if err := rows.Err(); err != nil {
		r.fail("read dedicated output rows: %v", err)
	}
}
