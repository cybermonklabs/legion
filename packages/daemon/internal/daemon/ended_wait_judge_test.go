package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The tester's own checks of INFRA-8609, the ended wait: an architect declared waits on a person, and a person stops it
// around the moment a wait ends. The promise: while the stop holds, the end of a wait starts nothing and lifts nothing;
// what the stop cancelled comes back with the person's retry, once; an architect that heard of the end never hears of it
// again; one that was not stopped hears of the end as before.
//
// Each read of the issue goes through the daemon's own queue of reads (taskIssueQueue), which reads the board below
// and applies it with reconcilePersonWaits. The same file runs on the parent commit, where it must fail; the only
// difference between the two runs is ewjWireReads, which mirrors each commit's own wiring of the outbox
// (workflow_supervision_attach.go).

const (
	ewjAnswerAsk   = "11111111-1111-4111-8111-111111111111"
	ewjDeadlineAsk = "22222222-2222-4222-8222-222222222222"
)

// ewjWait is one wait that the architect declared on a person, as the board shows it.
type ewjWait struct {
	id, ask    string
	declared   int64
	byDeadline bool
	ended      bool
	acked      bool
	endedAt    int64 // the board's version at which it ended
}

func ewjAnswerWait() ewjWait { return ewjWait{id: "wait-1", ask: ewjAnswerAsk, declared: 40} }
func ewjDeadlineWait() ewjWait {
	return ewjWait{id: "wait-2", ask: ewjDeadlineAsk, declared: 60, byDeadline: true}
}

// ewjBoard is Dispatch for these tests: the root's workflow with its waits, which the events change.
type ewjBoard struct {
	dispatch.Client
	mu      sync.Mutex
	version int64
	served  int64 // the version of the last snapshot given out
	calls   int
	waits   []*ewjWait
}

func (b *ewjBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if issue != pathRoot {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND"}
	}
	b.served, b.calls = b.version, b.calls+1
	now := time.Now()
	people := &dispatch.WorkflowPeople{}
	for _, w := range b.waits {
		link := "dispatch://" + pathRoot + "/ask/" + w.ask
		ask := dispatch.WorkflowAsk{ID: w.ask, Link: link, State: "open", WaitingOn: "human", Revision: 2}
		wait := dispatch.WorkflowWait{ID: w.id, AskID: w.ask, AskRevision: 2, Link: link, Current: true,
			Declared: &dispatch.WorkflowPeopleSource{EventID: w.declared, Sequence: 3, Actor: dispatch.Actor{Kind: "session", ID: "ses-architect"}}}
		switch {
		case w.byDeadline && w.ended:
			due := now.Add(-time.Minute)
			wait.Deadline = &due
		case w.byDeadline:
			due := now.Add(1000 * time.Hour)
			wait.Deadline = &due
		case w.ended:
			ask.State, ask.WaitingOn = "answered", ""
			wait.Answered = &dispatch.WorkflowPeopleSource{EventID: w.declared + 4, Sequence: 5, Actor: dispatch.Actor{Kind: "user", ID: "alice"}}
		}
		if w.acked {
			acked := w.declared + 8
			wait.AcknowledgedEventID = &acked
		}
		people.Asks = append(people.Asks, ask)
		people.Waits = append(people.Waits, wait)
	}
	return dispatch.WorkflowSnapshot{Issue: pathRoot, Project: heldTaskProject, Open: true, Status: "in_progress", People: people}, nil
}

func (b *ewjBoard) readCalls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// ewjReads is what the daemon's queue of reads asks of Dispatch.
type ewjReads struct {
	dispatch.TaskIssueClient
	board *ewjBoard
}

func (c ewjReads) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return c.board.WorkflowSnapshot(ctx, issue)
}

// ewjLog keeps what the queue of reads logs at warning and above.
type ewjLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *ewjLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimSpace(string(p)))
	return len(p), nil
}

func (l *ewjLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := l.lines
	l.lines = nil
	return lines
}

// ewjRig is an architect that holds the task of step 2, which it has not taken, while the start of step 3 waits (a typed
// architect), or an architect that takes its tasks by command. It declared the waits of the board.
type ewjRig struct {
	*waitingStepRig
	board     *ewjBoard
	w         *workflowRuntime
	logged    *ewjLog
	byCommand bool
	readAt    atomic.Int64 // the board's version that the last read of the daemon applied

	takes   []string // the tasks the agent took, in order
	raised  []string // the asks whose steps were raised
	events  []string
	faults  []string
	reached map[string]bool
}

func newEWJRig(t *testing.T, byCommand bool, waits ...ewjWait) *ewjRig {
	t.Helper()
	r := &ewjRig{waitingStepRig: &waitingStepRig{newsRuleRig: newNewsRuleRig(t, byCommand)}, byCommand: byCommand, logged: &ewjLog{},
		reached: map[string]bool{}}
	r.board = &ewjBoard{Client: r.client, version: 1}
	for _, w := range waits {
		r.board.waits = append(r.board.waits, &w)
	}
	r.runner.dispatch = r.board
	r.w = &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: r.board, dispatchProject: "LEGION",
		log: slog.New(slog.NewTextHandler(r.logged, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	reads, err := newTaskIssueQueue(r.w, ewjReads{board: r.board}, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		r.board.mu.Lock()
		seen := r.board.served
		r.board.mu.Unlock()
		if err := r.w.reconcilePersonWaits(ctx, snapshot); err != nil {
			return err
		}
		if seen > r.readAt.Load() {
			r.readAt.Store(seen)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.w.taskIssues = reads
	r.runner.readAffectedIssue = r.w.readAffectedTaskIssue
	ewjWireReads(r.runner, r.w)
	r.sup.deps.Store.(*store.Store).QueueStoppedSteps(r.w.queueStoppedStep)
	r.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
		return r.w.waitTaskCurrent(ctx, c, id)
	}
	r.boots()
	r.hello(r.machine)
	if byCommand {
		return r
	}
	r.step(heldStepAsk)
	r.runs(record.OutboxKindSupervise)
	if held := r.machine.Claim(); held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() || held.GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: the architect holds %+v at given entry %d, want the untaken task of entry 2", held.Pending, held.GivenEntryOf(claim.RoleArchitect))
	}
	r.step(nextStepAsk)
	r.runs(record.OutboxKindSupervise)
	if steps, words := r.starts(); steps != 1 || words != 0 {
		t.Fatalf("UNKNOWN: %d starts of steps and %d of words wait, want the start of step 3 alone", steps, words)
	}
	r.raised = []string{heldStepAsk, nextStepAsk}
	return r
}

func (r *ewjRig) note(format string, args ...any) {
	r.t.Helper()
	r.t.Logf("OBSERVED: "+format, args...)
}

func (r *ewjRig) settle() {
	r.t.Helper()
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

// drain waits until each read of the issue that the daemon asked for has ended. A read that failed is read again, as the
// daemon's loop of owed reads does, and noted.
func (r *ewjRig) drain() {
	r.t.Helper()
	q := r.w.taskIssues
	for range 3 {
		idle := func() bool {
			q.mu.Lock()
			defer q.mu.Unlock()
			return len(q.issues) == 0
		}
		testwait.Eventually(r.t, "the reads of the issue that the daemon asked for to end", idle)
		time.Sleep(20 * time.Millisecond)
		testwait.Eventually(r.t, "the reads of the issue that the daemon asked for to end", idle)
		q.mu.Lock()
		owed := len(q.retryReads) != 0
		q.retryReads = nil
		q.mu.Unlock()
		for _, line := range r.logged.take() {
			r.note("the queue of reads logged: %.400s", line)
			if strings.Contains(line, "could not reconcile") {
				r.faults = append(r.faults, "a read of the issue failed: "+line)
			}
		}
		if !owed {
			return
		}
		r.read()
	}
}

// read is a read of the issue by the daemon's queue of reads. It returns once that read ended.
func (r *ewjRig) read() error {
	r.t.Helper()
	done := make(chan error, 1)
	if !r.w.taskIssues.offer(r.ctx, intake.IssueHint{Issue: pathRoot, Reload: true}, func(err error) { done <- err }) {
		r.t.Fatal("UNKNOWN: the queue of reads refused a read of the issue")
	}
	err := testwait.Receive(r.t, "the read of the issue", done)
	if err != nil {
		r.note("the read of the issue returned %v", err)
	}
	return err
}

// take lets the agent take the task that reached it, if it runs and holds one that it has not taken.
func (r *ewjRig) take() bool {
	r.t.Helper()
	r.settle()
	held := r.machine.Claim()
	runs := held.State == supervise.StateReady || held.State == supervise.StateIdle
	if p := held.Pending; runs && p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() {
		r.takes = append(r.takes, p.Task)
		r.startTurn(r.machine)
		endTurn(r.ctx, r.t, r.machine, r.token)
		return true
	}
	return false
}

func (r *ewjRig) runAll() {
	r.t.Helper()
	r.runs(record.OutboxKindSupervise, record.OutboxKindWaitDue, record.OutboxKindDesignChanges, record.OutboxKindAgentMessage)
	r.drain()
}

// work lets the agent run as a live one does: a session that is launched answers and says that it is ready, it takes each
// task that reaches it, and the rows that wait run, until nothing is left to do.
func (r *ewjRig) work() {
	r.t.Helper()
	for range 8 {
		r.drain()
		r.settle()
		if held := r.machine.Claim(); held.State == supervise.StateLaunching {
			r.connect(pathRoot, claim.RoleArchitect)
			launch := r.machine.Claim().Generation
			applyFact(r.t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, launch),
				intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: launch}, r.engine, r.admission)
			r.settle()
		}
		r.take()
		r.runAll()
	}
}

// request gives the machine a person's request, two hours after the last, and returns its refusal.
func (r *ewjRig) request(ev supervise.Event) error {
	r.t.Helper()
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	err := r.machine.Handle(r.ctx, ev)
	if err != nil {
		r.note("%T is refused: %v", ev, err)
	}
	r.settle()
	return err
}

func (r *ewjRig) stop() error {
	r.t.Helper()
	return r.request(supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true})
}

func (r *ewjRig) retry() error {
	r.t.Helper()
	return r.request(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
}

// heard counts how often the architect was told that wait ended: in a task it took, or in a message to it.
func (r *ewjRig) heard(wait string) int {
	word := "Your wait " + wait + " on"
	n := 0
	for _, task := range r.takes {
		n += strings.Count(task, word)
	}
	for _, sent := range r.sent {
		n += strings.Count(sent.Text, word)
	}
	return n
}

func ewjWord(row pathRow) bool {
	request, ok := row.payload.(record.SuperviseRequest)
	return ok && request.Op == "start" && strings.HasPrefix(request.WaitID, "person/")
}

// starts counts the starts of the architect that wait: those of steps, and those that carry the word of an ended wait.
func (r *ewjRig) starts() (steps, words int) {
	for _, row := range r.held(startOf(pathRoot, claim.RoleArchitect, false)) {
		if ewjWord(row) {
			words++
		} else {
			steps++
		}
	}
	return steps, words
}

// ends ends, at one new version of the board, the first wait that has not ended of each kind that the event names.
func (r *ewjRig) ends(answer, deadline bool) int {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	r.board.version++
	n := 0
	endedAnswer, endedDeadline := false, false
	for _, w := range r.board.waits {
		if w.ended {
			continue
		}
		if w.byDeadline && deadline && !endedDeadline || !w.byDeadline && answer && !endedAnswer {
			w.ended, w.endedAt = true, r.board.version
			endedDeadline, endedAnswer = endedDeadline || w.byDeadline, endedAnswer || !w.byDeadline
			n++
		}
	}
	return n
}

// acks acknowledges each wait that ended, as the architect does once it read the ask.
func (r *ewjRig) acks() int {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	n := 0
	for _, w := range r.board.waits {
		if w.ended && !w.acked {
			w.acked = true
			n++
		}
	}
	if n > 0 {
		r.board.version++
	}
	return n
}

func (r *ewjRig) waits() []ewjWait {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	waits := make([]ewjWait, len(r.board.waits))
	for i, w := range r.board.waits {
		waits[i] = *w
	}
	return waits
}

// raise raises the step that a person's answer to ask brings, as the daemon does (Engine.ResumeAwaitedRoot).
func (r *ewjRig) raise(ask string) error {
	claims, err := r.sup.deps.Store.(*store.Store).PodRecordsOf("LEGION")
	if err != nil {
		return err
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Pods: claims}, quietLogger(), workflowtest.Core)
	at := time.Now().UTC()
	return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, r.root)
		if err != nil {
			return err
		}
		return engine.ResumeAwaitedRoot(ctx, tx, *root, record.Awaiting{Ask: ask, AnsweredBy: record.AnsweredByAsk, AnsweredAt: &at})
	})
}

// newerStart queues a start of the architect written after any stop, as a start that lifts a stop is.
func (r *ewjRig) newerStart() {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		root, err := r.records.Issue(r.ctx, tx, pathRoot)
		if err != nil {
			return err
		}
		row, err := record.NewOutboxRow(pathRoot, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
			Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "Read the plan."}, time.Now())
		if err != nil {
			return err
		}
		return r.records.Enqueue(r.ctx, tx, row)
	})
}

func (r *ewjRig) wordRows() []pathRow {
	r.t.Helper()
	return r.held(ewjWord)
}

// timersFire lets two hours pass and runs every timer of the machines that is armed, as the daemon's clock would.
func (r *ewjRig) timersFire() {
	r.t.Helper()
	clock := r.sup.deps.Clock.(*hourClock)
	clock.pass(2 * time.Hour)
	clock.mu.Lock()
	var due []*hourTimer
	for _, timer := range clock.timers {
		if !timer.stopped {
			timer.stopped = true
			due = append(due, timer)
		}
	}
	clock.mu.Unlock()
	for _, timer := range due {
		timer.f()
	}
	r.settle()
}

// ewjLifts are the events that may lift a person's stop.
var ewjLifts = map[string]bool{"retry": true, "fresh": true, "newer": true, "ends-retry": true}

// apply runs one event and returns its name as it ran, with the reason it did nothing if it did nothing.
func (r *ewjRig) apply(ev string) string {
	r.t.Helper()
	switch ev {
	case "answer", "deadline", "two":
		if r.ends(ev != "deadline", ev != "answer") == 0 {
			return ev + " (none: no such wait is left)"
		}
	case "read":
		r.read()
	case "takes":
		if !r.take() {
			return ev + " (nothing to take)"
		}
	case "stop":
		r.stop()
	case "stale-stop":
		// A stop whose row of the outbox is older than every row of now: each word queued already is newer than the stop,
		// as a word is whose row was written after the stop took its row.
		real := r.sup.deps.StopRow
		r.sup.deps.StopRow = func(context.Context) (int64, error) { return 1, nil }
		r.boots()
		held := r.machine.Claim()
		if held.Locator != nil && held.ProcessEndedAt().IsZero() {
			r.hello(r.machine)
		}
		r.stop()
		r.sup.deps.StopRow = real
		r.boots()
		if held := r.machine.Claim(); held.Locator != nil && held.ProcessEndedAt().IsZero() && !held.StopHolds() {
			r.hello(r.machine)
		}
	case "retry":
		r.retry()
	case "fresh":
		r.request(supervise.RequestFreshSession{Claim: r.token, By: supervise.AskedByOperator})
	case "outbox":
		r.runAll()
	case "step":
		if r.byCommand || len(r.raised) >= 7 {
			return ev + " (none)"
		}
		ask := fmt.Sprintf("ask-part-%d", len(r.raised)+2)
		if err := r.raise(ask); err != nil {
			r.note("the step of %s is not raised: %v", ask, err)
			return ev + " (refused)"
		}
		r.raised = append(r.raised, ask)
		return "step " + ask
	case "ack":
		if r.machine.Claim().StopHolds() || r.acks() == 0 {
			return ev + " (none: stopped, or no wait ended)"
		}
	case "death":
		held := r.machine.Claim()
		if held.Locator == nil || !held.ProcessEndedAt().IsZero() {
			return ev + " (none: no process)"
		}
		r.request(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}})
	case "restart":
		held := r.machine.Claim()
		r.boots()
		if held.Locator != nil && held.ProcessEndedAt().IsZero() && !held.StopHolds() {
			r.hello(r.machine)
		}
	case "newer":
		r.newerStart()
		r.runs(record.OutboxKindSupervise)
	case "fence-stop":
		words := r.wordRows()
		if len(words) == 0 {
			return ev + " (no word waits)"
		}
		stopped := false
		r.runner.passedStartStop = func(_ context.Context, row record.OutboxRow) {
			if row.ID == words[0].id && !stopped {
				stopped = true
				r.stop()
			}
		}
		r.runs(record.OutboxKindSupervise)
		r.runner.passedStartStop = nil
		if !stopped {
			return ev + " (the word did not pass its check of the stop)"
		}
	case "unstored":
		// The word's start gives the agent its word, and the write that stores the end of that start is lost.
		words := r.wordRows()
		if len(words) == 0 {
			return ev + " (no word waits)"
		}
		failed := false
		r.runner.failFinish = func(row record.OutboxRow) error {
			if row.ID == words[0].id && !failed {
				failed = true
				return errors.New("ewj: the write of the end of the word's start is lost")
			}
			return nil
		}
		r.runs(record.OutboxKindSupervise)
		r.runner.failFinish = nil
		held := r.machine.Claim()
		r.note("unstored: the lost write fired %t for row %d; %d messages sent, the agent holds %+v, delivered rows %v",
			failed, words[0].id, len(r.sent), held.Pending, held.DeliveredRows)
		if !failed {
			return ev + " (the word's start did not end)"
		}
		if len(r.wordRows()) == 0 {
			r.note("UNKNOWN: the word's row is gone after the lost write of its end")
		}
	case "ends-retry":
		words := r.wordRows()
		if len(words) == 0 || !r.machine.Claim().StopHolds() {
			return ev + " (no word waits under a stop)"
		}
		retried := false
		r.runner.failFinish = func(row record.OutboxRow) error {
			if row.ID == words[0].id && !retried {
				retried = true
				r.retry()
			}
			return nil
		}
		r.runs(record.OutboxKindSupervise)
		r.runner.failFinish = nil
		if !retried {
			return ev + " (the word's start did not end)"
		}
	default:
		r.t.Fatalf("no event %q", ev)
	}
	return ev
}

func (r *ewjRig) unheardEnded() bool {
	for _, w := range r.waits() {
		if w.ended && !w.acked && r.heard(w.id) == 0 {
			return true
		}
	}
	return false
}

func (r *ewjRig) play(events []string) {
	r.t.Helper()
	for _, ev := range events {
		before, took := r.machine.Claim(), len(r.takes)
		_, wordsBefore := r.starts()
		name := r.apply(ev)
		r.drain()
		r.settle()
		after := r.machine.Claim()
		_, wordsAfter := r.starts()
		r.events = append(r.events, name)
		if before.StopHolds() && !after.StopHolds() && !ewjLifts[ev] {
			r.faults = append(r.faults, fmt.Sprintf("%s lifted a person's stop", name))
		}
		if after.StopHolds() && after.State != supervise.StateQueued && !supervise.IsGone(after.State) {
			r.faults = append(r.faults, fmt.Sprintf("after %s a person's stop holds and the architect is %s", name, after.State))
		}
		if before.StopHolds() && after.StopHolds() && len(r.takes) > took {
			r.faults = append(r.faults, fmt.Sprintf("while a person's stop held, %s let the agent take %.120q", name, r.takes[len(r.takes)-1]))
		}
		if before.StopHolds() && after.StopHolds() && wordsAfter > wordsBefore {
			r.faults = append(r.faults, fmt.Sprintf("CLAIM: while a person's stop held, %s queued %d words of an ended wait", name, wordsAfter-wordsBefore))
		}
		if before.StopHolds() && after.StopHolds() && wordsAfter < wordsBefore {
			r.reached["a stop ended a word"] = true
		}
		if after.StopHolds() && r.unheardEnded() {
			r.reached["a wait ended under a stop"] = true
		}
		if before.StopHolds() && !after.StopHolds() && r.unheardEnded() {
			r.reached["a lift with a word owed"] = true
		}
		for _, w := range r.waits() {
			if n := r.heard(w.id); n > 1 {
				r.faults = append(r.faults, fmt.Sprintf("after %s the architect heard %d times that %s ended", name, n, w.id))
			}
		}
	}
}

// rest lets everything that waits run: it lifts a stop or a failure with a person's retry, and lets the agent work. It
// asks for no read of the issue: the reads are those the daemon asks for.
func (r *ewjRig) rest() {
	r.t.Helper()
	for range 3 {
		r.timersFire()
		r.work()
		if held := r.machine.Claim(); held.StopHolds() || supervise.IsGone(held.State) {
			r.retry()
			r.work()
		}
	}
}

func (r *ewjRig) timesTaken(ask string) int {
	n := 0
	for _, task := range r.takes {
		if strings.Contains(task, ask) {
			n++
		}
	}
	return n
}

// verdict is what is wrong at rest. Before the last read of the issue (final false), an ended wait counts only if a read
// of the daemon applied the board after its end; after it, each ended wait counts.
func (r *ewjRig) verdict(final bool) []string {
	r.t.Helper()
	var bad []string
	seen := r.readAt.Load()
	for _, w := range r.waits() {
		n := r.heard(w.id)
		switch {
		case n > 1:
			bad = append(bad, fmt.Sprintf("the architect heard %d times that %s ended", n, w.id))
		case !w.ended && n > 0:
			bad = append(bad, fmt.Sprintf("%s did not end, and the architect heard %d times that it ended", w.id, n))
		case w.ended && !w.acked && n == 0 && (final || seen >= w.endedAt):
			bad = append(bad, fmt.Sprintf("%s ended at version %d of the board, the daemon's reads applied version %d, and the architect never heard that it ended",
				w.id, w.endedAt, seen))
		}
	}
	if steps, words := r.starts(); steps+words != 0 {
		bad = append(bad, fmt.Sprintf("%d starts of steps and %d starts of words still wait at rest", steps, words))
	}
	held := r.machine.Claim()
	if held.StopHolds() {
		bad = append(bad, "a person's stop still holds at rest, after a retry")
	}
	if !r.byCommand {
		for _, ask := range r.raised {
			if n := r.timesTaken(ask); n > 1 {
				bad = append(bad, fmt.Sprintf("STEP: the agent took the step of %s %d times", ask, n))
			}
		}
		if now := r.raised[len(r.raised)-1]; r.timesTaken(now) != 1 {
			bad = append(bad, fmt.Sprintf("STEP: the agent took the step of now, %s, %d times", now, r.timesTaken(now)))
		}
	}
	return bad
}

// judge lets the case rest, reads the verdict, then reads the issue once more and reads the verdict again.
func (r *ewjRig) judge(what string) {
	r.t.Helper()
	r.rest()
	before := r.verdict(false)
	r.read()
	r.work()
	after := r.verdict(true)
	held := r.machine.Claim()
	r.note("at rest the architect is %s, given entry %d, holds %+v, the stop holds: %t; it took %d tasks; waits %+v; reads applied version %d",
		held.State, held.GivenEntryOf(claim.RoleArchitect), held.Pending, held.StopHolds(), len(r.takes), r.waits(), r.readAt.Load())
	r.note("the order: %s; %d messages were sent to the architect, delivered rows %v", what, len(r.sent), held.DeliveredRows)
	var bad []string
	bad = append(bad, r.faults...)
	for _, b := range before {
		bad = append(bad, "before the last read: "+b)
	}
	for _, b := range after {
		bad = append(bad, "after the last read: "+b)
	}
	if len(bad) > 0 {
		r.t.Errorf("after %s:\n  %s", what, strings.Join(bad, "\n  "))
	}
}

var ewjWeights = []struct {
	ev     string
	weight int
}{
	{"answer", 3}, {"deadline", 2}, {"two", 1}, {"read", 5}, {"takes", 3}, {"stop", 5}, {"retry", 3}, {"fresh", 1},
	{"outbox", 6}, {"step", 1}, {"ack", 1}, {"death", 1}, {"restart", 1}, {"newer", 1}, {"fence-stop", 1}, {"ends-retry", 1},
	{"stale-stop", 1}, {"unstored", 1},
}

func ewjSequence(rng *rand.Rand, n int) []string {
	total := 0
	for _, w := range ewjWeights {
		total += w.weight
	}
	events := make([]string, 0, n)
	for range n {
		pick := rng.IntN(total)
		for _, w := range ewjWeights {
			if pick < w.weight {
				events = append(events, w.ev)
				break
			}
			pick -= w.weight
		}
	}
	return events
}

const ewjSeeds = 96

// TestEWJRandomOrders plays random orders of the events around two waits of a typed architect, one that ends by an
// answer and one by its deadline, then lets everything rest. At rest each ended wait that is not acknowledged was heard
// once, and no wait twice; while a stop held no agent ran and nothing but a retry, a fresh session or a newer start lifted
// it.
func TestEWJRandomOrders(t *testing.T) {
	t.Parallel()
	var cancelled, endedUnder, lifted atomic.Int64
	t.Cleanup(func() {
		t.Logf("OBSERVED: of %d orders, %d had a stop end a word, %d had a wait end under a stop, %d had a lift while a word was owed",
			ewjSeeds, cancelled.Load(), endedUnder.Load(), lifted.Load())
		if cancelled.Load() == 0 || endedUnder.Load() == 0 || lifted.Load() == 0 {
			t.Error("UNKNOWN: the orders did not reach each case of the promise, so they show nothing of it")
		}
	})
	for seed := range ewjSeeds {
		t.Run(fmt.Sprintf("seed %03d", seed), func(t *testing.T) {
			t.Parallel()
			r := newEWJRig(t, false, ewjAnswerWait(), ewjDeadlineWait())
			r.play(ewjSequence(rand.New(rand.NewPCG(uint64(seed), 8609)), 14))
			if r.reached["a stop ended a word"] {
				cancelled.Add(1)
			}
			if r.reached["a wait ended under a stop"] {
				endedUnder.Add(1)
			}
			if r.reached["a lift with a word owed"] {
				lifted.Add(1)
			}
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// TestEWJNamedOrders plays orders that name a case of the brief, or that another tester found.
func TestEWJNamedOrders(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]string{
		"no stop: a wait ends by an answer, and a read":                           {"answer", "read", "outbox"},
		"no stop: a wait ends by its deadline":                                    {"read", "deadline", "outbox", "outbox"},
		"no stop: two waits end at once":                                          {"read", "two", "read", "outbox"},
		"the lost-step tester's order: a stop ends the waiting step, then a read": {"answer", "stop", "outbox", "read", "outbox", "retry"},
		"a stop ends the waiting step, then the wait ends, the outbox, a retry":   {"stop", "outbox", "answer", "read", "outbox", "retry"},
		"a stop ends the waiting step, then the deadline, the outbox, a retry":    {"read", "stop", "outbox", "deadline", "outbox", "outbox", "retry"},
		"the word waits, a stop ends it, a retry":                                 {"answer", "read", "outbox", "stop", "outbox", "retry"},
		"the word waits, a stop, a retry before the word ran":                     {"answer", "read", "outbox", "stop", "retry"},
		"the wait ends under the stop, two reads, a retry":                        {"stop", "answer", "read", "outbox", "read", "outbox", "retry"},
		"two waits end under the stop":                                            {"read", "stop", "two", "read", "outbox", "retry"},
		"the word is heard, then a stop and a retry":                              {"answer", "read", "takes", "outbox", "takes", "outbox", "takes", "stop", "outbox", "retry", "read"},
		"the word is heard and acknowledged, a stop and a retry":                  {"answer", "read", "takes", "outbox", "takes", "ack", "stop", "retry", "read"},
		"the word waits and is acknowledged before the agent takes it":            {"answer", "read", "outbox", "ack", "takes", "outbox"},
		"a fresh session after the wait ended under the stop":                     {"stop", "answer", "read", "outbox", "fresh"},
		"a restart under the stop":                                                {"answer", "read", "outbox", "stop", "outbox", "restart", "read", "outbox", "retry"},
		"a death, a stop, and a retry":                                            {"death", "answer", "read", "stop", "outbox", "retry"},
		"a newer start lifts the stop after the wait ended under it":              {"stop", "outbox", "answer", "read", "outbox", "newer"},
		"a stop once the word passed its check":                                   {"answer", "read", "fence-stop", "outbox", "retry"},
		"a retry as the word's start ends under the stop":                         {"answer", "read", "outbox", "stop", "ends-retry"},
		"two stops and two retries":                                               {"answer", "read", "outbox", "stop", "outbox", "retry", "stop", "outbox", "retry"},
		"a new step under the stop, after the wait ended":                         {"stop", "outbox", "answer", "read", "step", "outbox", "retry"},
		"a word newer than the stop's mark":                                       {"answer", "read", "stale-stop", "outbox", "retry"},
		"the word is given, its end is not stored, a stop, the row under the stop, a retry, a read": {"takes", "outbox", "takes", "outbox",
			"answer", "read", "unstored", "stop", "outbox", "retry", "read"},
		"the word is given and taken, its end is not stored, a stop, the row under it, a retry": {"takes", "outbox", "takes", "outbox",
			"answer", "read", "unstored", "takes", "stop", "outbox", "retry", "read"},
		"the word is given, its end is not stored, a stop, the row under it, a fresh session": {"takes", "outbox", "takes", "outbox",
			"answer", "read", "unstored", "stop", "outbox", "fresh", "read"},
		"the word is given, its end is not stored, a stop, a retry, then the row": {"takes", "outbox", "takes", "outbox",
			"answer", "read", "unstored", "stop", "retry", "outbox", "read"},
		"a word newer than the stop's mark, the agent took its task": {"takes", "outbox", "answer", "read", "stale-stop", "outbox", "retry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newEWJRig(t, false, ewjAnswerWait(), ewjDeadlineWait())
			r.play(events)
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// TestEWJByCommand plays orders for an architect that takes its tasks by command: it hears of the end of a wait in a
// message.
func TestEWJByCommand(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]string{
		"no stop": {"answer", "read", "outbox", "outbox"},
		"the word waits, a stop, the outbox, a retry":                     {"answer", "read", "stop", "outbox", "retry"},
		"the word's message waits, a stop, a retry":                       {"answer", "read", "outbox", "stop", "outbox", "retry"},
		"the wait ends under the stop, a read, a retry":                   {"stop", "answer", "read", "outbox", "retry"},
		"the deadline under the stop, and a retry":                        {"read", "stop", "deadline", "outbox", "outbox", "retry"},
		"a word newer than the stop's mark, and a retry":                  {"answer", "read", "stale-stop", "outbox", "retry"},
		"the word's end is not stored, a stop, the row under it, a retry": {"answer", "read", "unstored", "stop", "outbox", "retry", "read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newEWJRig(t, true, ewjAnswerWait(), ewjDeadlineWait())
			r.play(events)
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// TestEWJTheReadThatTheLiftAsksFor: a wait ends under the stop, and a read under the stop queues nothing. The person's
// retry lifts the stop, and no one reads the issue but the queue of reads, on the lift's own request. That read alone
// brings the word.
func TestEWJTheReadThatTheLiftAsksFor(t *testing.T) {
	t.Parallel()
	for _, lift := range []string{"retry", "fresh", "newer"} {
		t.Run(lift, func(t *testing.T) {
			t.Parallel()
			r := newEWJRig(t, false, ewjAnswerWait())
			r.play([]string{"stop", "outbox", "answer", "read", "outbox"})
			calls := r.board.readCalls()
			r.play([]string{lift})
			r.drain()
			asked := r.board.readCalls() - calls
			r.work()
			r.note("the lift by %s asked for %d reads of the issue; the architect heard %d times that wait-1 ended", lift, asked, r.heard("wait-1"))
			if asked == 0 {
				t.Errorf("the lift of the stop by %s asked for no read of the issue", lift)
			}
			if n := r.heard("wait-1"); n != 1 {
				t.Errorf("after the lift by %s, and no read but the one it asked for, the architect heard %d times that its wait ended, want once", lift, n)
			}
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// together runs calls at once and returns their errors. A call that does not end within two minutes is a deadlock outside
// the database: the test ends with the stacks of all goroutines.
func (r *ewjRig) together(what string, calls ...func(context.Context) error) []error {
	r.t.Helper()
	errs := make([]error, len(calls))
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for i, call := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			errs[i] = call(r.ctx)
		}()
	}
	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()
	close(gate)
	select {
	case <-finished:
	case <-time.After(2 * time.Minute):
		stacks := make([]byte, 4<<20)
		r.t.Fatalf("%s did not end within two minutes. Goroutines:\n%s", what, stacks[:goruntime.Stack(stacks, true)])
	}
	return errs
}

func (r *ewjRig) asyncRead(ctx context.Context) error {
	done := make(chan error, 1)
	if !r.w.taskIssues.offer(ctx, intake.IssueHint{Issue: pathRoot, Reload: true}, func(err error) { done <- err }) {
		return fmt.Errorf("the queue of reads refused a read")
	}
	select {
	case err := <-done:
		return err
	case <-time.After(90 * time.Second):
		return fmt.Errorf("the read did not end within 90 s")
	}
}

func ewjDeadlocks(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), `select coalesce(deadlocks, 0) from pg_stat_database where datname = current_database()`).Scan(&n); err != nil {
		t.Fatalf("read the deadlocks of the database: %v", err)
	}
	return n
}

// ewjNoDeadlock fails on an error of a deadlock, or on a deadlock that the case's own database counted. A backend reports
// its statistics when it goes idle, at most some seconds late.
func ewjNoDeadlock(t *testing.T, pool *store.Pool, errs []error) {
	t.Helper()
	for _, err := range errs {
		if err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock")) {
			t.Errorf("a call met a deadlock: %v", err)
		}
	}
	time.Sleep(12 * time.Second)
	if n := ewjDeadlocks(t, pool); n != 0 {
		t.Errorf("the database of this case counted %d deadlocks (SQLSTATE 40P01)", n)
	}
}

func TestEWJTwoAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("control: the count of deadlocks sees a deadlock", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		ctx := context.Background()
		before := ewjDeadlocks(t, pool)
		for _, sql := range []string{`create table ewj_locks (id int primary key)`, `insert into ewj_locks values (1), (2)`} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		a, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		b, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Exec(ctx, `update ewj_locks set id = id where id = 1`); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Exec(ctx, `update ewj_locks set id = id where id = 2`); err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 2)
		go func() {
			_, err := a.Exec(ctx, `update ewj_locks set id = id where id = 2`)
			errs <- err
		}()
		time.Sleep(300 * time.Millisecond)
		go func() {
			_, err := b.Exec(ctx, `update ewj_locks set id = id where id = 1`)
			errs <- err
		}()
		first, second := <-errs, <-errs
		_ = a.Rollback(ctx)
		_ = b.Rollback(ctx)
		after := before
		for deadline := time.Now().Add(25 * time.Second); after == before && time.Now().Before(deadline); {
			time.Sleep(500 * time.Millisecond)
			after = ewjDeadlocks(t, pool)
		}
		t.Logf("OBSERVED: the crossed updates returned %v and %v; the database counts %d deadlocks, %d before", first, second, after, before)
		if !strings.Contains(fmt.Sprint(first, second), "40P01") || after <= before {
			t.Fatal("UNKNOWN: the planted deadlock was not seen, so the count of deadlocks below cannot be trusted")
		}
	})

	type pair struct {
		setup  []string
		beside func(r *ewjRig) []func(context.Context) error
		check  func(r *ewjRig, errs []error)
	}
	retry := func(r *ewjRig) func(context.Context) error {
		return func(ctx context.Context) error {
			return r.machine.Handle(ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
		}
	}
	stop := func(r *ewjRig) func(context.Context) error {
		return func(ctx context.Context) error {
			return r.machine.Handle(ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true})
		}
	}
	runWord := func(r *ewjRig) func(context.Context) error {
		words := r.wordRows()
		if len(words) != 1 {
			r.t.Fatalf("UNKNOWN: %d words wait, want one", len(words))
		}
		word := words[0]
		return func(ctx context.Context) error {
			return r.runner.runRow(ctx, record.OutboxRow{ID: word.id, Kind: word.kind, Issue: word.issue})
		}
	}
	stopStands := func(r *ewjRig, errs []error) {
		if errs[0] == nil && !r.machine.Claim().StopHolds() {
			r.faults = append(r.faults, fmt.Sprintf("the stop returned nil and no longer holds after the call beside it (%v): the architect is %s",
				errs[1], r.machine.Claim().State))
		}
	}
	for name, c := range map[string]pair{
		"a retry beside the end of a word that met the stop": {setup: []string{"answer", "read", "outbox", "stop"},
			beside: func(r *ewjRig) []func(context.Context) error {
				return []func(context.Context) error{retry(r), runWord(r)}
			}},
		"a stop beside the start of a word": {setup: []string{"answer", "read"},
			beside: func(r *ewjRig) []func(context.Context) error {
				return []func(context.Context) error{stop(r), runWord(r)}
			},
			check: stopStands},
		"a stop beside the start of a word that the agent can be given": {setup: []string{"takes", "outbox", "takes", "outbox", "answer", "read"},
			beside: func(r *ewjRig) []func(context.Context) error {
				return []func(context.Context) error{stop(r), runWord(r)}
			},
			check: stopStands},
		"a read beside a lift": {setup: []string{"stop", "outbox", "answer", "read", "outbox"},
			beside: func(r *ewjRig) []func(context.Context) error {
				return []func(context.Context) error{retry(r), r.asyncRead}
			}},
		"a read beside a stop": {setup: []string{"answer"},
			beside: func(r *ewjRig) []func(context.Context) error {
				return []func(context.Context) error{stop(r), r.asyncRead}
			},
			check: stopStands},
	} {
		for i := range 10 {
			t.Run(fmt.Sprintf("%s %02d", name, i), func(t *testing.T) {
				t.Parallel()
				r := newEWJRig(t, false, ewjAnswerWait())
				r.play(c.setup)
				calls := c.beside(r)
				r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
				r.later(10 * time.Minute)
				holdWorkerLaunches(t, r.ctx, r.pool, nil)
				errs := r.together(name, calls...)
				r.note("the calls returned %v", errs)
				r.drain()
				r.settle()
				if c.check != nil {
					c.check(r, errs)
				}
				r.events = append(r.events, name)
				r.judge(strings.Join(r.events, ", "))
				ewjNoDeadlock(t, r.pool, errs)
			})
		}
	}
}

// TestEWJAWordBetweenTheStopsRowAndItsMark: the daemon reads the issue while a person's stop is under way. The stop has
// taken its row of the outbox and has not stored its mark yet, so the read finds no stop and queues the word, whose row is
// past the stop's. The word's start reads no stop either. Then the stop stores its mark. The stop must hold.
func TestEWJAWordBetweenTheStopsRowAndItsMark(t *testing.T) {
	t.Parallel()
	for _, took := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent took its task: %t", took), func(t *testing.T) {
			t.Parallel()
			r := newEWJRig(t, false, ewjAnswerWait())
			if took {
				r.play([]string{"takes", "outbox"})
			}
			r.play([]string{"answer"})
			holdWorkerLaunches(t, r.ctx, r.pool, nil)
			real := r.sup.deps.StopRow
			var (
				reached  bool
				stopRow  int64
				word     int64
				checked  = make(chan struct{})
				ran      = make(chan error, 1)
				why      string
				passedAt atomic.Bool
			)
			r.runner.passedStartStop = func(_ context.Context, row record.OutboxRow) {
				if row.ID == word && passedAt.CompareAndSwap(false, true) {
					close(checked)
				}
			}
			r.sup.deps.StopRow = func(ctx context.Context) (int64, error) {
				row, err := real(ctx)
				if err != nil || reached {
					return row, err
				}
				reached, stopRow = true, row
				snapshot, err := r.board.WorkflowSnapshot(ctx, pathRoot)
				if err == nil {
					err = r.w.reconcilePersonWaits(ctx, snapshot)
				}
				if err == nil {
					err = r.pool.QueryRow(ctx, `select coalesce(max(id), 0) from outbox where kind = $1 and payload->>'waitId' like 'person/%'`,
						string(record.OutboxKindSupervise)).Scan(&word)
				}
				if err != nil || word == 0 {
					why = fmt.Sprintf("the read queued no word: %v", err)
					return row, nil
				}
				go func() {
					ran <- r.runner.runRow(context.Background(), record.OutboxRow{ID: word, Kind: record.OutboxKindSupervise, Issue: pathRoot})
				}()
				select {
				case <-checked:
				case <-time.After(30 * time.Second):
					why = "the word's start did not pass its check within 30 s of the stop's row"
				}
				return row, nil
			}
			r.boots()
			if held := r.machine.Claim(); held.Locator != nil && held.ProcessEndedAt().IsZero() {
				r.hello(r.machine)
			}
			r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
			r.later(10 * time.Minute)
			err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true})
			r.sup.deps.StopRow = real
			var runErr error
			if word != 0 {
				runErr = testwait.Receive(t, "the word's start", ran)
			}
			r.runner.passedStartStop = nil
			r.settle()
			held := r.machine.Claim()
			r.note("the stop took row %d and returned %v; the word is row %d, its check passed in the stop: %t, its start returned %v; %s",
				stopRow, err, word, passedAt.Load(), runErr, why)
			r.note("after the stop the architect is %s, the stop holds: %t, stopped at row %d, last start row %d",
				held.State, held.StopHolds(), held.StoppedStartRow, held.LastStartRow)
			if !reached || word <= stopRow || !passedAt.Load() {
				t.Fatalf("UNKNOWN: the order was not reached (stop row %d, word %d, check passed %t): %s", stopRow, word, passedAt.Load(), why)
			}
			if err == nil && !held.StopHolds() {
				r.faults = append(r.faults, fmt.Sprintf("the word whose start passed its check while the stop was under way lifted the stop: the architect is %s", held.State))
			}
			r.events = append(r.events, "a stop, with a read and the word's check between its row and its mark")
			r.judge(strings.Join(r.events, ", "))
		})
	}
}
