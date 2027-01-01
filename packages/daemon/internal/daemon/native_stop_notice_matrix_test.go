package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// The notice matrix takes one descendant, nmX (gcGrandchild), that runs again on its own proven
// move: gcStopped's stop held it and a person's todo re-admitted it (ReadmittedSeq > 0). A second
// source, nmSource (gcParent, the root two levels above it), has no receipt on nmX. Dispatch writes
// nmSource's stop on nmSource's own log and, in the same commit, an issue.stopped notice on each open
// row below it, nmX's at nmX's own next sequence. The stop commits after nmX's todo, so its notice
// stands above ReadmittedSeq and nmX must be held, or before it, so its notice stands below
// ReadmittedSeq and nmX's newer run must be left alone. Sequences compare only on nmX's own log.
//
// Every delivery goes through the native issue worker as production feeds it (taskIssueQueue.offer
// and its own wakes), with gcRig's tree and the workflow engine under taskSynchronize. Each arm
// counts on nmX the changes of its stop mark (nm_marks, a trigger on issues.stopped_by), its
// supervise end_session rows by role (a stop ends each role once: left_tree_stops_test.go), the
// requests that end the session its todo started, its receipts (issue_stops_seen) and its
// reconciles (one snapshot read each), and asserts each count exactly. The one count that is not
// exact is a roster read's: it reloads gcSibling beside nmX, and gcSibling's own recovery of
// nmSource's notice wakes each issue nmSource marked (applyStopNotice), nmX among them only where
// nmX is marked by then, which depends on the order of the two concurrent reads.
//
// R45's bound: while connected, the stop reaches local writers within 10 s of its commit; after an
// outage, at the first successful check of the issue that shows the stop. The worker's path runs
// on no clock (engine.Offer starts each read at once; a wake is an offer), so the connected bound is
// measured in real time from the offer of nmSource's stop.
const (
	nmX      = gcGrandchild
	nmSource = gcParent
	nmBound  = 10 * time.Second
)

type nmColumn struct {
	name  string
	after bool
}

var (
	nmAfter   = nmColumn{name: "stop committed after the descendant's proven resume", after: true}
	nmBefore  = nmColumn{name: "stop committed before the descendant's proven resume"}
	nmColumns = []nmColumn{nmAfter, nmBefore}
	// A recorded closed intermediate lets the workflow's walk reach nmX through the records; an
	// unrecorded one leaves only the seeds the custody walk read from Dispatch's children.
	nmShapes = []gcShape{gcShapes[0], gcShapes[5]}
)

// TestNoticeMatrixDelayedNotice holds nmX's own notice on the bus while nmSource's own stop reaches
// the worker first and wakes it, then delivers the notice. After nmX's resume, nmX ends held by
// nmSource within the bound, with stop_seq at its own notice's sequence, one mark, one end, one
// receipt. Before it, nmX's newer run stays as its todo left it: no mark, no end, no receipt. The
// stop wakes nmX's reconcile once in both columns; each column is the other's control.
func TestNoticeMatrixDelayedNotice(t *testing.T) {
	t.Parallel()
	for _, shape := range nmShapes {
		for _, column := range nmColumns {
			t.Run(shape.name+"/"+column.name, func(t *testing.T) {
				t.Parallel()
				r := newNMRig(t, shape, column, false)
				const first = "after the source's own stop, with the descendant's notice held on the bus"
				began := time.Now()
				woke := r.deliver(r.stop)
				r.requireChecks(first, woke, 1)
				if column.after {
					r.requireHeldWithin(first, began)
				} else {
					r.requireLeftAlone(first)
				}
				const late = "after the held notice's delivery"
				r.requireChecks(late, r.deliver(r.notice), 1)
				r.requireColumn(late)
			})
		}
	}
}

// TestNoticeMatrixMissedNotice never delivers nmX's own notice. Connected, nmSource's stop wakes
// nmX's reconcile, which finds the notice in nmX's log: after nmX's resume nmX is held within the
// bound; before it nmX's newer run is left alone. In the outage subcase Dispatch answers no read
// and the bus loses both nmSource's stop and the notice; when the outage ends, the first successful
// check of nmX (the roster read, or the wake of nmSource's own recovered stop) settles nmX at once,
// and the later check of the other issue changes nothing.
func TestNoticeMatrixMissedNotice(t *testing.T) {
	t.Parallel()
	for _, shape := range nmShapes {
		for _, column := range nmColumns {
			t.Run(shape.name+"/"+column.name+"/connected", func(t *testing.T) {
				t.Parallel()
				r := newNMRig(t, shape, column, false)
				const stage = "after the source's own stop, the descendant's notice lost on the bus"
				began := time.Now()
				r.requireChecks(stage, r.deliver(r.stop), 1)
				if column.after {
					r.requireHeldWithin(stage, began)
				}
				r.requireColumn(stage)
				r.walk()
				r.requireColumn(stage + ", and the daemon's walk")
			})
			for _, sourceFirst := range []bool{false, true} {
				order := "descendant checked first"
				if sourceFirst {
					order = "source checked first"
				}
				t.Run(shape.name+"/"+column.name+"/outage/"+order, func(t *testing.T) {
					t.Parallel()
					r := newNMRig(t, shape, column, false)
					r.wire.setDown(true)
					if err := r.tryRead(r.reload(nmX)); err == nil {
						t.Fatalf("premise: a check of %s while Dispatch answers no read succeeded; the outage is not one", nmX)
					}
					r.requireUnchanged("after a failed check during the outage")
					r.wire.setDown(false)
					const ended = "at the first successful check of the descendant after the outage"
					if sourceFirst {
						const woke = ended + " (the wake of the source's own recovered stop)"
						r.requireChecks(woke, r.deliver(r.reload(nmSource)), 1)
						r.requireColumn(woke)
						r.requireRosterChecks("the roster read after it", r.roster())
						r.requireColumn(ended + ", and the roster read after it")
						return
					}
					r.requireRosterChecks(ended+" (the roster read)", r.roster())
					r.requireColumn(ended + " (the roster read)")
					// After nmX's resume nmX already holds the source's receipt and mark, so the source's
					// own stop wakes nothing of it; before it, the source's walk wakes nmX once.
					want := 1
					if column.after {
						want = 0
					}
					r.requireChecks("the source's own first successful check", r.deliver(r.reload(nmSource)), want)
					r.requireColumn(ended + ", and the source's own first successful check")
				})
			}
		}
	}
}

// TestNoticeMatrixReplayedNotice delivers nmSource's stop and nmX's own notice, lets the issue
// settle, and then offers the same notice again and another notice of the same stop at the same
// source sequence, which Dispatch stored next to it on nmX's log in the stop's own commit. The
// settle can already have applied that second notice from nmX's log (the stop's wake reads nmX's
// missed notices), so each run logs which of the two the daemon applied before the replay. The
// replay adds no mark, no end and no receipt, and wakes nothing: after nmX's resume nmX keeps one
// hold, one receipt and one end; before it nmX's newer run stays as its todo left it.
func TestNoticeMatrixReplayedNotice(t *testing.T) {
	t.Parallel()
	for _, shape := range nmShapes {
		for _, column := range nmColumns {
			t.Run(shape.name+"/"+column.name, func(t *testing.T) {
				t.Parallel()
				r := newNMRig(t, shape, column, true)
				r.read(r.stop)
				r.read(r.notice)
				const settled = "after the source's stop and the descendant's notice settled"
				r.requireColumn(settled)
				before := r.counts()
				seq, seqErr := r.stopSeq()
				for _, hint := range []intake.IssueHint{r.notice, r.twin} {
					t.Logf("%s: event %d of %s at its own sequence %d was applied before the replay: %t", settled, hint.Event, nmX, hint.Revision, r.applied(hint))
				}
				const replayed = "after the same notice again and another notice at the same source sequence"
				r.requireChecks(replayed, r.deliver(r.notice)+r.deliver(r.twin), 2)
				after := r.counts()
				if after.marks != before.marks || after.ends != before.ends || after.successorEnds != before.successorEnds {
					t.Errorf("%s: %s took %d stop marks, %d end_session rows and %d requests that end its run's session from the replay; want none",
						replayed, nmX, after.marks-before.marks, after.ends-before.ends, after.successorEnds-before.successorEnds)
				}
				if !maps.Equal(after.receipts, before.receipts) {
					t.Errorf("%s: the receipts of %s are %v, want %v as the stop left them", replayed, nmX, after.receipts, before.receipts)
				}
				if !maps.Equal(after.outbox, before.outbox) {
					t.Errorf("%s: the outbox of %s holds %v, want %v as the stop left it", replayed, nmX, after.outbox, before.outbox)
				}
				if again, err := r.stopSeq(); (err == nil) != (seqErr == nil) || again != seq {
					t.Errorf("%s: the stop_seq of %s is %d (%v), want %d (%v) as the stop left it", replayed, nmX, again, err, seq, seqErr)
				}
				r.requireColumn(replayed)
			})
		}
	}
}

type nmRig struct {
	*gcRig
	wire      *nmBoard
	column    nmColumn
	stop      intake.IssueHint // nmSource's own stop, on its own log
	notice    intake.IssueHint // nmX's own notice of that stop, on nmX's log
	twin      intake.IssueHint // a second notice on nmX of the same stop at the same source sequence
	todo      int64            // nmX's own todo, its ReadmittedSeq
	successor int64            // the outbox row that started nmX's run after its todo
	base      nmCounts         // nmX as its own resume left it
}

func newNMRig(t *testing.T, shape gcShape, column nmColumn, twin bool) *nmRig {
	t.Helper()
	g := newGCRig(t, gcLocal, shape, gcStopped, "")
	r := &nmRig{gcRig: g, wire: &nmBoard{gcBoard: g.board, checks: map[string]int{}}, column: column}
	r.halt()
	r.startWire()
	nmWatchMarks(t, r.pool)
	move, notices := r.localStop(gcLocalBacklog)
	r.readAll(slices.Concat([]intake.IssueHint{move}, notices))
	r.requireGrandchildStopped("premise: after " + gcStopped + "'s own stop")
	if !column.after {
		r.commitSourceStop(twin)
	}
	r.successor, _ = r.resumeOnItsOwnTodo()
	r.todo = r.readmitted.ReadmittedSeq
	r.read(r.daemonMovesToInProgress())
	if column.after {
		r.commitSourceStop(twin)
	}
	if got := readIssue(t, r.pool, nmX); got == nil || got.StoppedBy != "" || !record.InWorkflow(*got) || got.ReadmittedSeq != r.todo || r.todo <= 0 {
		t.Fatalf("premise: %s before the stop of %s stands as %+v; want it running on its own todo at %d", nmX, nmSource, got, r.todo)
	}
	for _, hint := range []intake.IssueHint{r.notice, r.twin} {
		if hint.Issue == "" {
			continue
		}
		if hint.Revision > r.todo != column.after {
			t.Fatalf("premise: %s's notice of %s stands at its own sequence %d and its todo at %d; want the notice after the todo: %t",
				nmX, nmSource, hint.Revision, r.todo, column.after)
		}
	}
	if seen, found := r.stopsSeen(nmX)[nmSource]; found {
		// Before the resume, nmX's own notice of the stop precedes its todo on its own log, and the
		// worker reads that log in order when it applies the todo, so the receipt can only be the
		// notice's: the todo then outdates the hold it made. nmSource's own stop, delivered later,
		// must still leave the newer run alone.
		if column.after || !r.applied(r.notice) {
			t.Fatalf("premise: %s holds a receipt of %s at %d before %s's stop reached the daemon (its own notice applied: %t)",
				nmX, nmSource, seen.BySeq, nmSource, r.applied(r.notice))
		}
		t.Logf("premise: %s took its own notice of %s at its own %d from its own log before its todo at %d (receipt at %d)",
			nmX, nmSource, r.notice.Revision, r.todo, seen.BySeq)
	}
	if got := readIssue(t, r.pool, nmSource); got == nil || got.StoppedBy != "" || !record.InWorkflow(*got) {
		t.Fatalf("premise: %s stands as %+v before its own stop reached the daemon; want it running", nmSource, got)
	}
	r.base = r.counts()
	if len(r.base.endsByRole) == 0 {
		t.Fatalf("premise: %s holds no end_session row from %s's stop, so no count of a stop's ends can be read", nmX, gcStopped)
	}
	t.Logf("premise: %s's own stop ended %v of %s before its resume", gcStopped, r.base.endsByRole, nmX)
	return r
}

// startWire runs the issue worker as gcRig.start does, over nmBoard, which counts the reconciles of
// each issue and fails every read while the outage lasts.
func (r *nmRig) startWire() {
	t := r.t
	t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.pool, dispatch: r.wire, dispatchProject: "LEGION", projectID: "legion", records: r.records,
		engine: engine, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, r.wire, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.admitted = admit.Handlers(r.records, "LEGION", engine, admit.New(r.records, engine, 1, "LEGION", quietLogger()))
	queue.life, queue.lifecycleHandlers = life, r.admitted
	w.taskIssues = queue
	r.queue, r.halt = queue, cancel
}

// commitSourceStop stores a person's backlog of nmSource and, in the same commit, the notice
// Dispatch writes on each open row below it, by nmSource at the backlog's own sequence. With twin,
// nmX takes a second notice of the same stop right after its first. Nothing is delivered.
func (r *nmRig) commitSourceStop(twin bool) {
	r.board.setStatus(nmSource, "backlog")
	r.stop = r.board.store(nmSource, "issue.updated", gcPerson, map[string]any{"key": nmSource, "title": nmSource, "status": "backlog",
		"rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}})
	payload := map[string]any{"by": nmSource, "by_seq": r.stop.Revision, "cause": "backlog"}
	for _, key := range r.openBelowSource() {
		hint := r.board.store(key, intake.StopReachedEventType, gcPerson, payload)
		if key != nmX {
			continue
		}
		r.notice = hint
		if twin {
			r.twin = r.board.store(key, intake.StopReachedEventType, gcPerson, payload)
		}
	}
	if r.notice.Issue == "" {
		r.t.Fatalf("premise: the stop of %s wrote no notice on %s", nmSource, nmX)
	}
}

// openBelowSource names each open row below nmSource on the board, at every depth.
func (r *nmRig) openBelowSource() []string {
	var open []string
	walk := []string{nmSource}
	for i := 0; i < len(walk); i++ {
		children, err := r.board.ListChildren(r.t.Context(), walk[i])
		if err != nil {
			r.t.Fatal(err)
		}
		for _, child := range children {
			walk = append(walk, child.Key)
			if child.Status != record.DoneStatus {
				open = append(open, child.Key)
			}
		}
	}
	return open
}

// daemonMovesToInProgress stores the daemon's own move of nmX to in_progress for the run its todo
// admitted, as Dispatch notifies it.
func (r *nmRig) daemonMovesToInProgress() intake.IssueHint {
	r.board.setStatus(nmX, "in_progress")
	return r.board.store(nmX, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(nmX)}, map[string]any{
		"key": nmX, "title": nmX, "status": "in_progress", "rank": "Y", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": gcRepo, "changed": []string{"status"}, "parent": r.shape.grandchildParent()})
}

func (r *nmRig) reload(key string) intake.IssueHint {
	return intake.IssueHint{Issue: key, Reload: true, Revision: r.board.revision(key)}
}

// deliver reads hint as the consumer hands it to the worker, waits for every read it woke, and
// answers the reconciles of nmX in that time.
func (r *nmRig) deliver(hint intake.IssueHint) int {
	r.t.Helper()
	before := r.wire.checksOf(nmX)
	r.read(hint)
	return r.wire.checksOf(nmX) - before
}

// roster is the daemon's roster read, which a gap in Dispatch's feed asks for (DispatchGap): a
// reload of each listed issue that is handed over, open and not parked. It answers the reconciles
// of nmX it caused.
func (r *nmRig) roster() int {
	r.t.Helper()
	before := r.wire.checksOf(nmX)
	if err := r.queue.readRoster(r.t.Context()); err != nil {
		r.t.Fatalf("the daemon's roster read: %v", err)
	}
	r.settle()
	return r.wire.checksOf(nmX) - before
}

// tryRead offers hint and answers the reconcile's error, where read fails the test on one.
func (r *nmRig) tryRead(hint intake.IssueHint) error {
	r.t.Helper()
	done := make(chan error, 1)
	if !r.queue.offer(r.t.Context(), hint, func(err error) { done <- err }) {
		r.t.Fatalf("the issue worker refused the read of %s", hint.Issue)
	}
	select {
	case err := <-done:
		r.settle()
		return err
	case <-time.After(time.Minute):
		r.t.Fatalf("the issue worker did not finish its read of %s within a minute", hint.Issue)
		return nil
	}
}

func (r *nmRig) requireChecks(stage string, got, want int) {
	r.t.Helper()
	if got != want {
		r.t.Errorf("%s: the issue worker reconciled %s %d times, want %d", stage, nmX, got, want)
	}
}

// requireRosterChecks holds a roster read's reconciles of nmX at its own reload, plus one wake from
// gcSibling's recovery of nmSource's notice where nmX stands marked by nmSource (see the header).
func (r *nmRig) requireRosterChecks(stage string, got int) {
	r.t.Helper()
	most := 1
	if held := readIssue(r.t, r.pool, nmX); held != nil && held.StoppedBy == nmSource {
		most = 2
	}
	r.t.Logf("%s: the issue worker reconciled %s %d times (want 1 to %d)", stage, nmX, got, most)
	if got < 1 || got > most {
		r.t.Errorf("%s: the issue worker reconciled %s %d times, want its own reload, and at most %d in all", stage, nmX, got, most)
	}
}

func (r *nmRig) requireColumn(stage string) {
	r.t.Helper()
	if r.column.after {
		r.requireHeld(stage)
	} else {
		r.requireLeftAlone(stage)
	}
}

// requireHeldWithin holds nmX stopped by nmSource, out of the workflow, with the session its todo
// started asked to end, no later than nmBound after began.
func (r *nmRig) requireHeldWithin(stage string, began time.Time) {
	r.t.Helper()
	for {
		got := readIssue(r.t, r.pool, nmX)
		if got != nil && got.StoppedBy == nmSource && !record.InWorkflow(*got) && r.sessionEnds(nmX, r.successor) >= 1 {
			r.t.Logf("%s: %s held by %s %s after the offer of %s's stop (bound %s)", stage, nmX, nmSource,
				time.Since(began).Round(time.Millisecond), nmSource, nmBound)
			return
		}
		if waited := time.Since(began); waited > nmBound {
			r.t.Errorf("%s: %s stands as %+v %s after the offer of %s's stop; want it held by %s with its run's session asked to end within %s",
				stage, nmX, got, waited.Round(time.Millisecond), nmSource, nmSource, nmBound)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// requireHeld holds nmX as nmSource's stop after its own resume leaves it: held by nmSource, out of
// the workflow, with one mark, one end_session row for each role the first stop ended (one stop's
// worth, no role twice), one request that ends the session its todo started, the receipt of
// nmSource at the stop's own sequence beside the receipts it held, and stop_seq at the sequence of
// the last of its own notices of that stop the worker applied, on its own log.
func (r *nmRig) requireHeld(stage string) {
	r.t.Helper()
	got := readIssue(r.t, r.pool, nmX)
	if got == nil || got.StoppedBy != nmSource || record.InWorkflow(*got) {
		r.t.Errorf("%s: %s stands as %+v; want it out of the workflow, held by %s, whose stop committed after its own todo at %d",
			stage, nmX, got, nmSource, r.todo)
	}
	now := r.counts()
	if marks, by := now.marks-r.base.marks, now.marksBy-r.base.marksBy; marks != 1 || by != 1 {
		r.t.Errorf("%s: %s took %d changes of its stop mark, %d of them to %s; want exactly one, to %s", stage, nmX, marks, by, nmSource, nmSource)
	}
	if ends := now.ends - r.base.ends; ends != len(r.base.endsByRole) {
		r.t.Errorf("%s: %s has %d new end_session rows, want %d: one for each role a stop ends", stage, nmX, ends, len(r.base.endsByRole))
	}
	for role, before := range r.base.endsByRole {
		if got := now.endsByRole[role] - before; got != 1 {
			r.t.Errorf("%s: %s has %d new end_session rows of its %q, want exactly one", stage, nmX, got, role)
		}
	}
	for role := range now.endsByRole {
		if _, ended := r.base.endsByRole[role]; !ended {
			r.t.Errorf("%s: %s has an end_session row of its %q, a role its first stop did not end", stage, nmX, role)
		}
	}
	if now.successorEnds != 1 {
		r.t.Errorf("%s: %d requests end the session %s's todo started, want exactly one", stage, now.successorEnds, nmX)
	}
	want := maps.Clone(r.base.receipts)
	want[nmSource] = record.StopSeen{BySeq: r.stop.Revision}
	if !sameReceipts(now.receipts, want) {
		r.t.Errorf("%s: the receipts of %s are %v; want %v: one receipt of %s at its stop's own sequence %d", stage, nmX, now.receipts, want,
			nmSource, r.stop.Revision)
	}
	held := r.notice.Revision
	if r.twin.Issue != "" && r.applied(r.twin) {
		// R1: the second notice of the same stop sets stop_seq as well, although its fence claim is a
		// duplicate, and stop_seq never goes down (record HoldStopSeq).
		held = r.twin.Revision
	}
	r.requireStopSeq(stage, held)
}

// applied answers whether the worker applied the Dispatch event hint names (processed_events).
func (r *nmRig) applied(hint intake.IssueHint) bool {
	r.t.Helper()
	var applied bool
	if err := r.pool.QueryRow(r.t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
		intake.DispatchEventID(hint.Event)).Scan(&applied); err != nil {
		r.t.Fatalf("read whether event %d of %s was applied: %v", hint.Event, hint.Issue, err)
	}
	return applied
}

// requireLeftAlone holds nmX as its own resume left it: running unmarked at the generation and
// re-admission its todo opened, no mark, no end_session row, no request that ends the session its
// todo started, its receipts and outbox unchanged.
func (r *nmRig) requireLeftAlone(stage string) {
	r.t.Helper()
	got := readIssue(r.t, r.pool, nmX)
	if got == nil || got.StoppedBy != "" || !record.InWorkflow(*got) {
		r.t.Errorf("%s: %s stands as %+v; want its newer run kept: the stop of %s committed before its own todo at %d", stage, nmX, got,
			nmSource, r.todo)
	} else if want := r.readmitted; got.Generation != want.Generation || got.ReadmittedSeq != want.ReadmittedSeq {
		r.t.Errorf("%s: %s stands at generation %d re-admitted at %d; want generation %d re-admitted by its own todo at %d", stage, nmX,
			got.Generation, got.ReadmittedSeq, want.Generation, want.ReadmittedSeq)
	}
	r.requireUnchanged(stage)
}

func (r *nmRig) requireUnchanged(stage string) {
	r.t.Helper()
	now := r.counts()
	if marks := now.marks - r.base.marks; marks != 0 {
		r.t.Errorf("%s: %s took %d changes of its stop mark, want none", stage, nmX, marks)
	}
	if ends := now.ends - r.base.ends; ends != 0 || now.successorEnds != 0 {
		r.t.Errorf("%s: %s has %d new end_session rows and %d requests that end the session its todo started; want none", stage, nmX, ends,
			now.successorEnds)
	}
	if !sameReceipts(now.receipts, r.base.receipts) {
		r.t.Errorf("%s: the receipts of %s are %v, want %v: no receipt of %s", stage, nmX, now.receipts, r.base.receipts, nmSource)
	}
	if !maps.Equal(now.outbox, r.base.outbox) {
		r.t.Errorf("%s: the outbox of %s holds %v, want %v as its own resume left it", stage, nmX, now.outbox, r.base.outbox)
	}
	if seq, err := r.stopSeq(); err == nil && seq != 0 {
		r.t.Errorf("%s: %s records stop_seq %d, want 0: no stop holds it", stage, nmX, seq)
	}
}

// requireStopSeq holds the own-log sequence of the event that holds nmX (issues.stop_seq) at want.
func (r *nmRig) requireStopSeq(stage string, want int64) {
	r.t.Helper()
	seq, err := r.stopSeq()
	var missing *pgconn.PgError
	switch {
	case errors.As(err, &missing) && missing.Code == "42703":
		r.t.Errorf("%s: the record has no issues.stop_seq, so %s's hold does not name %d, its own notice's sequence on its own log: %v",
			stage, nmX, want, err)
	case err != nil:
		r.t.Errorf("%s: read the stop_seq of %s: %v", stage, nmX, err)
	case seq != want:
		r.t.Errorf("%s: %s records stop_seq %d, want %d, its own notice's sequence on its own log", stage, nmX, seq, want)
	}
}

func (r *nmRig) stopSeq() (int64, error) {
	var seq int64
	err := r.pool.QueryRow(r.t.Context(), `select stop_seq from issues where key = $1`, nmX).Scan(&seq)
	return seq, err
}

type nmCounts struct {
	marks, marksBy int                        // changes of nmX's stop mark, and those that set it to nmSource
	ends           int                        // nmX's supervise end_session rows
	endsByRole     map[string]int             // those rows by the role each ends
	successorEnds  int                        // requests that end the session nmX's todo started (workflow.StopActs)
	receipts       map[string]record.StopSeen // nmX's issue_stops_seen rows by source
	outbox         map[string]int             // nmX's outbox rows by kind
}

func (r *nmRig) counts() nmCounts {
	r.t.Helper()
	c := nmCounts{receipts: r.stopsSeen(nmX), outbox: r.outbox(nmX)}
	ctx := r.t.Context()
	if err := r.pool.QueryRow(ctx, `select count(*), count(*) filter (where new_by = $2) from nm_marks where issue = $1`, nmX, nmSource).
		Scan(&c.marks, &c.marksBy); err != nil {
		r.t.Fatalf("count the stop marks of %s: %v", nmX, err)
	}
	c.endsByRole = map[string]int{}
	rows, err := r.pool.Query(ctx, `select coalesce(payload->>'role', ''), count(*)::int from outbox
		where issue = $1 and kind = $2 and payload->>'op' = 'end_session' group by 1`, nmX, string(record.OutboxKindSupervise))
	if err != nil {
		r.t.Fatalf("count the end_session rows of %s: %v", nmX, err)
	}
	defer rows.Close()
	for rows.Next() {
		var role string
		var n int
		if err := rows.Scan(&role, &n); err != nil {
			r.t.Fatalf("count the end_session rows of %s: %v", nmX, err)
		}
		c.endsByRole[role] = n
		c.ends += n
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("count the end_session rows of %s: %v", nmX, err)
	}
	if r.successor > 0 {
		c.successorEnds = r.sessionEnds(nmX, r.successor)
	}
	return c
}

func sameReceipts(got, want map[string]record.StopSeen) bool {
	return maps.EqualFunc(got, want, func(a, b record.StopSeen) bool { return a.BySeq == b.BySeq })
}

// nmWatchMarks records each change of an issue's stop mark, which the record keeps no history of.
func nmWatchMarks(t *testing.T, pool *store.Pool) {
	t.Helper()
	for _, statement := range []string{
		`create table nm_marks (id bigserial primary key, issue text not null, old_by text not null, new_by text not null)`,
		`create function nm_mark() returns trigger language plpgsql as $$
		begin
			insert into nm_marks (issue, old_by, new_by) values (new.key, old.stopped_by, new.stopped_by);
			return new;
		end $$`,
		`create trigger nm_mark after update of stopped_by on issues for each row
			when (old.stopped_by is distinct from new.stopped_by) execute function nm_mark()`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("watch the stop marks: %v", err)
		}
	}
}

// nmBoard is gcBoard with each issue's reconciles counted (one workflow snapshot read each) and an
// outage, during which Dispatch answers no read.
type nmBoard struct {
	*gcBoard
	mu     sync.Mutex
	checks map[string]int
	down   bool
}

func (b *nmBoard) setDown(down bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down = down
}

func (b *nmBoard) checksOf(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checks[key]
}

func (b *nmBoard) outage() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		return &dispatch.TransientError{Err: context.DeadlineExceeded}
	}
	return nil
}

func (b *nmBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	b.checks[key]++
	b.mu.Unlock()
	if err := b.outage(); err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	return b.gcBoard.WorkflowSnapshot(ctx, key)
}

func (b *nmBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if err := b.outage(); err != nil {
		return nil, false, err
	}
	return b.gcBoard.IssueEvent(ctx, key, id)
}

func (b *nmBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if err := b.outage(); err != nil {
		return dispatch.EventPage{}, err
	}
	return b.gcBoard.EventsPage(ctx, key, after)
}

func (b *nmBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if err := b.outage(); err != nil {
		return nil, err
	}
	return b.gcBoard.EventsAfter(ctx, key, after)
}

func (b *nmBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if err := b.outage(); err != nil {
		return nil, err
	}
	return b.gcBoard.ListChildren(ctx, parent)
}

func (b *nmBoard) ListIssues(ctx context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	if err := b.outage(); err != nil {
		return nil, err
	}
	return b.gcBoard.ListIssues(ctx, project, statuses)
}

// IssueRow answers the issue's project too, as Dispatch does: a root's stop reads its row back
// (taskRootIssueAt), and gcBoard's rows carry none.
func (b *nmBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if err := b.outage(); err != nil {
		return dispatch.Issue{}, err
	}
	issue, err := b.gcBoard.IssueRow(ctx, key)
	if err == nil && issue.Project == "" {
		issue.Project, _, _ = strings.Cut(key, "-")
	}
	return issue, err
}
