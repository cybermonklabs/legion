package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// scratchStatusWalkFile is the scratch Dispatch issue's event log that intake's decoder test reads
// (intake's scratchStatusWalk says what it is and what produces it). These tests serve it as the
// ancestor's Dispatch event log, so the outbox reads the events Dispatch writes, and they require
// the moves walkMoves names to be in it.
const scratchStatusWalkFile = "../intake/testdata/dispatch-events/scratch-status-walk.json"

// walkEvent is one issue event of the captured walk as these tests place it, read from the raw
// event apart from the code under test: its sequence, its actor's kind and id, the status it
// leaves the issue at, and whether its changed list holds status (an issue.closed always moves it).
type walkEvent struct {
	seq     int64
	actor   dispatch.Actor
	status  string
	changed bool
}

// statusWalk is the captured walk's raw events, oldest first, and its issue events.
type statusWalk struct {
	raw    []json.RawMessage
	events []walkEvent
}

func readStatusWalk(t *testing.T) statusWalk {
	t.Helper()
	data, err := os.ReadFile(scratchStatusWalkFile)
	if err != nil {
		t.Fatalf("read the captured walk %s: %v", scratchStatusWalkFile, err)
	}
	var walk statusWalk
	if err := json.Unmarshal(data, &walk.raw); err != nil {
		t.Fatalf("decode the captured walk %s: %v", scratchStatusWalkFile, err)
	}
	for _, raw := range walk.raw {
		var event struct {
			Seq     int64          `json:"seq"`
			Type    string         `json:"type"`
			Actor   dispatch.Actor `json:"actor"`
			Payload struct {
				Status  string   `json:"status"`
				Changed []string `json:"changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode an event of the captured walk: %v", err)
		}
		if event.Type != "issue.created" && event.Type != "issue.updated" && event.Type != "issue.closed" {
			continue
		}
		walk.events = append(walk.events, walkEvent{seq: event.Seq, actor: event.Actor, status: event.Payload.Status,
			changed: event.Type == "issue.closed" || slices.Contains(event.Payload.Changed, "status")})
	}
	return walk
}

// moveAfter is the first issue event of the walk after seq that moved the status to status, made
// by an actor of kind (`user` or `session`); the walk must hold one.
func (w statusWalk) moveAfter(t *testing.T, after int64, kind, status string) walkEvent {
	t.Helper()
	for _, event := range w.events {
		if event.seq > after && event.changed && event.actor.Kind == kind && event.status == status {
			return event
		}
	}
	t.Fatalf("the captured walk holds no %s's move to %s after seq %d: %+v", kind, status, after, w.events)
	return walkEvent{}
}

// through is the walk's raw events at or before seq.
func (w statusWalk) through(t *testing.T, seq int64) []json.RawMessage {
	t.Helper()
	var events []json.RawMessage
	for _, raw := range w.raw {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode an event of the captured walk: %v", err)
		}
		if event.Seq <= seq {
			events = append(events, raw)
		}
	}
	return events
}

// The moves of the walk these tests read, in the walk's order: the session's retro the set-back is
// over, the person's in_progress after it, the session's retro after that, the person's
// in_progress again, the person's retro, and the person's done.
type walkMoves struct {
	sessionRetro, movedAway, laterSessionRetro, backAtWork, personsRetro, personsDone walkEvent
}

func (w statusWalk) moves(t *testing.T) walkMoves {
	t.Helper()
	var m walkMoves
	m.sessionRetro = w.moveAfter(t, 0, "session", "retro")
	m.movedAway = w.moveAfter(t, m.sessionRetro.seq, "user", "in_progress")
	m.laterSessionRetro = w.moveAfter(t, m.movedAway.seq, "session", "retro")
	m.backAtWork = w.moveAfter(t, m.laterSessionRetro.seq, "user", "in_progress")
	m.personsRetro = w.moveAfter(t, m.backAtWork.seq, "user", "retro")
	m.personsDone = w.moveAfter(t, m.personsRetro.seq, "user", record.DoneStatus)
	return m
}

// setBackWorld is the basis seed rig with the root's spec step waiting on the ancestor's request
// ask-100, which Dispatch shows open, and the walk's session retro of the ancestor set back, as
// that event's own transaction left it (workflow's sessionStatusWrite): the record and the copy of
// Dispatch hold the session's retro at its sequence, and the set-back over retro observed there is
// queued. The outbox logs to logs.
type setBackWorld struct {
	t     *testing.T
	rig   *basisSeedRig
	walk  statusWalk
	moves walkMoves
	logs  *testlog.Buffer
}

func newSetBackWorld(t *testing.T) *setBackWorld {
	t.Helper()
	rig := newBasisSeedRig(t)
	rig.pendingOnBasis(basisSeedRoot, basisSeedRootDoc)
	rig.client.approvals[basisSeedDoc] = dispatch.Approval{IssueKey: basisSeedAncestor, State: "awaiting", LatestVersion: 4, AskID: "ask-100", WaitingOn: "human"}
	walk := readStatusWalk(t)
	w := &setBackWorld{t: t, rig: rig, walk: walk, moves: walk.moves(t), logs: &testlog.Buffer{}}
	rig.runner.log = slog.New(slog.NewJSONHandler(w.logs, nil))
	ancestor := *readIssue(t, rig.pool, basisSeedAncestor)
	ancestor.DispatchStatus, ancestor.LastDispatchSeq = "retro", w.moves.sessionRetro.seq
	putOutboxIssue(t, rig.pool, rig.records, ancestor)
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: basisSeedAncestor, Project: "LEGION", Seq: w.moves.sessionRetro.seq,
			Status: record.Carry("retro"), Applied: true}); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(basisSeedAncestor, record.ReassertStatusWrite("in_progress", "retro", w.moves.sessionRetro.seq), time.Now())
		if err != nil {
			return err
		}
		return rig.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("record the session's retro of %s and its set-back: %v", basisSeedAncestor, err)
	}
	return w
}

// showThrough serves Dispatch's event log of the ancestor through cut, and the ancestor as cut
// leaves it.
func (w *setBackWorld) showThrough(cut walkEvent) {
	w.t.Helper()
	w.rig.client.eventLog = w.walk.through(w.t, cut.seq)
	w.rig.client.issues[basisSeedAncestor] = dispatch.Issue{Key: basisSeedAncestor, Status: cut.status, LastSeq: cut.seq,
		Labels: []string{dispatch.LegionLabel}, HandedOver: true}
}

// setBackRow is the id of the ancestor's set-back still in the outbox, 0 for none.
func (w *setBackWorld) setBackRow() int64 {
	w.t.Helper()
	var id int64
	err := w.rig.pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3`,
		string(record.OutboxKindDispatchStatus), basisSeedAncestor, string(record.ReassertStatusRow)).Scan(&id)
	if err != nil {
		w.t.Fatalf("read the set-back of %s: %v", basisSeedAncestor, err)
	}
	return id
}

// drain runs the issue's due rows of kind as its lane runs them.
func (w *setBackWorld) drain(issue string, kind record.OutboxKind) {
	w.t.Helper()
	if drained, _ := w.rig.runner.drain(context.Background(), issue, []record.OutboxKind{kind}); !drained {
		w.t.Fatalf("the %s lane of %s did not drain: %s", kind, issue, w.logs.String())
	}
}

// wroteNothing fails t unless the outbox made no status write of the ancestor and left none of
// its set-backs queued.
func (w *setBackWorld) wroteNothing() {
	w.t.Helper()
	if statuses := w.rig.client.statuses; len(statuses) != 0 {
		w.t.Fatalf("the set-back wrote %v on %s, want nothing: a status change came after the write it undoes", statuses, basisSeedAncestor)
	}
	if id := w.setBackRow(); id != 0 {
		w.t.Fatalf("the set-back of %s is still queued as row %d, want it finished", basisSeedAncestor, id)
	}
}

// waits fails t unless the root's spec step still waits on ask-100.
func (w *setBackWorld) waits(what string) {
	w.t.Helper()
	if gate := w.rig.gate(); !gate.PendingOnBasis() {
		w.t.Fatalf("the spec step of %s after %s = %#v, want it still waiting on ask-100", basisSeedRoot, what, gate)
	}
}

// queuedSeeds is how many pending-basis seeds of the root the outbox holds.
func (w *setBackWorld) queuedSeeds() int {
	w.t.Helper()
	return len(pendingBasisSeedsOf(w.t, w.rig.pool, basisSeedRoot))
}

// seededLines is the outbox's lines of a set-back that finished without writing and queued seeds.
func (w *setBackWorld) seededLines() []map[string]any {
	w.t.Helper()
	return loggedMessages(w.t, w.logs.String(), "outbox set-back finished without writing under a person's move to an accepted status, and queued the seeds of the steps waiting on its issue")
}

// tick applies the controller tick through an engine of the rig's configuration and answers the
// status repair's run line and the ancestor's status writes left queued.
func (w *setBackWorld) tick(id string) (string, []record.StatusWrite) {
	w.t.Helper()
	var logged bytes.Buffer
	engine := workflow.New(w.rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewTextHandler(&logged, nil)))
	if _, err := intake.ApplyFact(context.Background(), w.rig.pool, "controller", id, intake.ControllerTick{}, engine); err != nil {
		w.t.Fatalf("apply the controller tick %s: %v", id, err)
	}
	var line string
	for _, l := range strings.Split(logged.String(), "\n") {
		if strings.Contains(l, `msg="workflow: the status repair ran"`) {
			line = l
		}
	}
	rows, err := w.rig.pool.Query(context.Background(), `select payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindDispatchStatus), basisSeedAncestor)
	if err != nil {
		w.t.Fatalf("read the status writes of %s: %v", basisSeedAncestor, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		w.t.Fatalf("read the status writes of %s: %v", basisSeedAncestor, err)
	}
	var writes []record.StatusWrite
	for _, payload := range payloads {
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			w.t.Fatalf("decode a status write of %s: %v", basisSeedAncestor, err)
		}
		writes = append(writes, write)
	}
	return line, writes
}

// hookedEvents is basisDispatch running before once, as the set-back reads the ancestor's events:
// a change a test makes while the row's run holds its lease, after its issue read.
type hookedEvents struct {
	*basisDispatch
	before func()
}

func (d *hookedEvents) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if before := d.before; before != nil {
		d.before = nil
		before()
	}
	return d.basisDispatch.EventsAfter(ctx, key, after)
}

// movedOnWrite is basisDispatch answering the status write ISSUE_CHANGED, as Dispatch refuses a
// write fenced on a read some event came after, having run moved first: the change that lands
// between the row's read and its write.
type movedOnWrite struct {
	*basisDispatch
	moved func()
}

func (d *movedOnWrite) SetStatusAt(_ context.Context, _ dispatch.Issue, status string) (dispatch.Issue, error) {
	d.statuses = append(d.statuses, status)
	if moved := d.moved; moved != nil {
		d.moved = nil
		moved()
	}
	return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
}

// A set-back that finishes without writing, under a person's move to an accepted status whose
// event the stream never delivered, queues the pending-basis seed of each step waiting on its
// issue in the transaction that deletes the set-back (the outbox's finishUnwritten), and that seed
// ends the wait. The ancestor's events after the session's retro the set-back is over end on the
// person's retro: the set-back's check finds the person's change (setBackOwed), and the newest
// change is the person's retro. The status repair's tick, with the seed not yet run, writes nothing
// over the retro and names the ancestor as seeding (correctStatuses' rule 8); the seed then ends
// the wait, and the next tick repairs the ancestor's status.
//
// The person's done that lands between the row's read and its write, which Dispatch refuses
// ISSUE_CHANGED, finishes the row on the read that follows, at a third status, and queues the seed
// the same way, whose read of the request's close names the person who closed it. A row dropped
// while the run holds it finishes nothing and queues nothing.
func TestASetBackFinishedWithoutWritingQueuesTheWaitingSeeds(t *testing.T) {
	t.Parallel()
	t.Run("the person's retro", func(t *testing.T) {
		t.Parallel()
		w := newSetBackWorld(t)
		w.showThrough(w.moves.personsRetro)

		w.drain(basisSeedAncestor, record.OutboxKindDispatchStatus)
		w.wroteNothing()
		if seeds := pendingBasisSeedsOf(t, w.rig.pool, basisSeedRoot); len(seeds) != 1 || seeds[0] != basisSeedPending(1) {
			t.Fatalf("pending-basis seeds of %s after the set-back = %#v, want the one of its waiting step: %#v", basisSeedRoot, seeds, basisSeedPending(1))
		}
		if lines := w.seededLines(); len(lines) != 1 || lines[0]["seq"] != float64(w.moves.personsRetro.seq) || lines[0]["seeds"] != float64(1) {
			t.Fatalf("the set-back logged %v, want one line naming the person's retro at %d and one seed", lines, w.moves.personsRetro.seq)
		}
		w.waits("the set-back's finish")

		line, writes := w.tick("tick-seed-queued")
		if len(writes) != 0 {
			t.Fatalf("status writes of %s after the tick = %+v, want none while the seed of the waiting step is queued", basisSeedAncestor, writes)
		}
		if !strings.Contains(line, "seeding=["+basisSeedAncestor+"]") {
			t.Fatalf("the repair's run line = %q, want %s in its seeding list", line, basisSeedAncestor)
		}

		w.drain(basisSeedRoot, record.OutboxKindPendingBasisSeed)
		if gate := w.rig.gate(); gate.PendingOnBasis() || gate.Basis != nil {
			t.Fatalf("the spec step after the seed = %#v, want its wait ended", gate)
		}
		if ended := noticesOfKind(t, w.rig.pool, basisSeedRoot, "basis-ended"); len(ended) != 1 || !strings.Contains(ended[0].Reason, "LEGION-100 retro, so LEGION-100 is accepted.") {
			t.Fatalf("basis-ended notices = %#v, want one naming the ancestor's retro", ended)
		}

		line, writes = w.tick("tick-wait-ended")
		if want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "retro", "")}; !slices.Equal(writes, want) {
			t.Fatalf("status writes of %s after the tick that follows the end = %+v, want %+v", basisSeedAncestor, writes, want)
		}
		if !strings.Contains(line, "seeding=[]") {
			t.Fatalf("the repair's run line = %q, want an empty seeding list", line)
		}
	})

	t.Run("person-done-between-read-and-write", func(t *testing.T) {
		t.Parallel()
		w := newSetBackWorld(t)
		w.showThrough(w.moves.sessionRetro)
		done := w.moves.personsDone
		w.rig.runner.dispatch = &movedOnWrite{basisDispatch: w.rig.client, moved: func() {
			w.showThrough(done)
			w.rig.client.approvals[basisSeedDoc] = dispatch.Approval{IssueKey: basisSeedAncestor, State: "draft", LatestVersion: 4}
			w.rig.client.asks["ask-100"] = dispatch.Ask{State: "resolved", ClosedBy: done.actor}
		}}

		w.drain(basisSeedAncestor, record.OutboxKindDispatchStatus)
		if id := w.setBackRow(); id != 0 {
			t.Fatalf("the set-back of %s is still queued as row %d, want it finished", basisSeedAncestor, id)
		}
		if shown := w.rig.client.issues[basisSeedAncestor].Status; shown != record.DoneStatus {
			t.Fatalf("Dispatch shows %s %s, want the person's done the write was refused over", basisSeedAncestor, shown)
		}
		if lines := w.seededLines(); len(lines) != 1 || lines[0]["seq"] != float64(done.seq) || lines[0]["status"] != record.DoneStatus {
			t.Fatalf("the set-back logged %v, want one line naming the person's done at %d", lines, done.seq)
		}
		if got := w.queuedSeeds(); got != 1 {
			t.Fatalf("pending-basis seeds of %s after the set-back = %d, want 1", basisSeedRoot, got)
		}

		w.drain(basisSeedRoot, record.OutboxKindPendingBasisSeed)
		ended := noticesOfKind(t, w.rig.pool, basisSeedRoot, "basis-ended")
		if len(ended) != 1 || ended[0].Actor != done.actor.Name() || !strings.Contains(ended[0].Reason, "closed approval request ask-100") {
			t.Fatalf("basis-ended notices = %#v, want one naming %s, who closed ask-100", ended, done.actor.Name())
		}
	})

	t.Run("a row dropped while the run held it", func(t *testing.T) {
		t.Parallel()
		w := newSetBackWorld(t)
		w.showThrough(w.moves.personsRetro)
		id := w.setBackRow()
		w.rig.runner.dispatch = &hookedEvents{basisDispatch: w.rig.client, before: func() {
			if err := store.Transact(context.Background(), w.rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return w.rig.records.DropOutboxRows(ctx, tx, []int64{id})
			}); err != nil {
				t.Fatalf("drop the set-back %d: %v", id, err)
			}
		}}

		w.drain(basisSeedAncestor, record.OutboxKindDispatchStatus)
		w.wroteNothing()
		if got := w.queuedSeeds(); got != 0 {
			t.Fatalf("pending-basis seeds of %s = %d, want none: the run's lease no longer held the row", basisSeedRoot, got)
		}
		if lines := w.seededLines(); len(lines) != 0 {
			t.Fatalf("the set-back logged %v, want no line of seeds", lines)
		}
	})
}

// A set-back that finishes without writing where the newest status change after the session's
// retro it is over is no person's accepting move queues no seed, and the wait stands: the person
// moved the ancestor back to in_progress, which accepts nothing; and, the same with a session's
// retro after it, which the daemon sets back in turn when its event arrives, so the session's retro
// accepts nothing either. A seed queued there would read the copy of Dispatch, which still shows
// the session's retro (record.SeedAcceptance).
func TestASetBackFinishedUnderAPersonsMoveAwayQueuesNoSeed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cut  func(walkMoves) walkEvent
	}{
		{name: "the person's in_progress", cut: func(m walkMoves) walkEvent { return m.movedAway }},
		{name: "later-session-retro", cut: func(m walkMoves) walkEvent { return m.laterSessionRetro }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newSetBackWorld(t)
			w.showThrough(tc.cut(w.moves))

			w.drain(basisSeedAncestor, record.OutboxKindDispatchStatus)

			w.wroteNothing()
			if got := w.queuedSeeds(); got != 0 {
				t.Fatalf("pending-basis seeds of %s after the set-back = %d, want none", basisSeedRoot, got)
			}
			if lines := w.seededLines(); len(lines) != 0 {
				t.Fatalf("the set-back logged %v, want no line of seeds", lines)
			}
			w.waits("the set-back's finish")
			if ended := noticesOfKind(t, w.rig.pool, basisSeedRoot, "basis-ended"); len(ended) != 0 {
				t.Fatalf("basis-ended notices = %#v, want none", ended)
			}
		})
	}
}

// A set-back that writes nothing, and cannot read what the events after the write it undoes say,
// finishes as every other row finishes, through settle's finish, and queues no seed, rather than
// failing on every attempt while it holds the issue's later status rows (the outbox's
// finishUnwrittenReading and finishUnwritten); the wait stands. In each case the ancestor's log
// holds a person's move to an accepted status, which a read that succeeds would seed on, as in
// TestASetBackFinishedWithoutWritingQueuesTheWaitingSeeds: a set-back with no sequence, which an
// earlier release queued, finds the ancestor at the person's done and reads no events; the read
// that follows Dispatch's refusal of the write over the person's done (ISSUE_CHANGED) fails; and
// after the person's retro the events hold an edit of the person's whose changed list does not
// decode (intake.NewestStatusChangeTo's error).
func TestASetBackWithoutReadableEventsFinishesAndQueuesNoSeed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// arrange shapes the world before the set-back runs, and afters is each sequence its reads
		// of the ancestor's events ask after.
		arrange func(w *setBackWorld)
		afters  func(m walkMoves) []int64
	}{
		{name: "a set-back with no sequence", arrange: func(w *setBackWorld) {
			w.showThrough(w.moves.personsDone)
			id := w.setBackRow()
			if err := store.Transact(context.Background(), w.rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := w.rig.records.DropOutboxRows(ctx, tx, []int64{id}); err != nil {
					return err
				}
				row, err := record.NewOutboxRow(basisSeedAncestor, record.ReassertStatusWrite("in_progress", "retro", 0), time.Now())
				if err != nil {
					return err
				}
				return w.rig.records.Enqueue(ctx, tx, row)
			}); err != nil {
				w.t.Fatalf("queue the set-back of %s with no sequence in place of row %d: %v", basisSeedAncestor, id, err)
			}
		}, afters: func(walkMoves) []int64 { return nil }},
		{name: "a read of the events that fails", arrange: func(w *setBackWorld) {
			w.showThrough(w.moves.sessionRetro)
			done := w.moves.personsDone
			w.rig.runner.dispatch = &movedOnWrite{basisDispatch: w.rig.client, moved: func() { w.showThrough(done) }}
			w.rig.client.eventsErr = errors.New("Dispatch's event log is not served")
		}, afters: func(m walkMoves) []int64 { return []int64{m.sessionRetro.seq} }},
		{name: "an event that does not decode", arrange: func(w *setBackWorld) {
			w.showThrough(w.moves.personsRetro)
			edit := w.moves.personsRetro.seq + 1
			w.rig.client.eventLog = append(w.rig.client.eventLog, issueEvent(basisSeedAncestor, edit, "issue.updated", w.moves.personsRetro.actor,
				map[string]any{"key": basisSeedAncestor, "status": "retro", "changed": "title", "last_seq": edit}))
			ancestor := w.rig.client.issues[basisSeedAncestor]
			ancestor.LastSeq = edit
			w.rig.client.issues[basisSeedAncestor] = ancestor
		}, afters: func(m walkMoves) []int64 { return []int64{m.sessionRetro.seq} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newSetBackWorld(t)
			tc.arrange(w)

			w.drain(basisSeedAncestor, record.OutboxKindDispatchStatus)

			if id := w.setBackRow(); id != 0 {
				t.Fatalf("the set-back of %s is still queued as row %d, want it finished rather than retried: %s", basisSeedAncestor, id, w.logs.String())
			}
			if want := tc.afters(w.moves); !slices.Equal(w.rig.client.afters, want) {
				t.Fatalf("the set-back read the events of %s after %v, want after %v", basisSeedAncestor, w.rig.client.afters, want)
			}
			if got := w.queuedSeeds(); got != 0 {
				t.Fatalf("pending-basis seeds of %s after the set-back = %d, want none", basisSeedRoot, got)
			}
			if lines := w.seededLines(); len(lines) != 0 {
				t.Fatalf("the set-back logged %v, want no line of seeds", lines)
			}
			w.waits("the set-back's finish")
		})
	}
}

func TestUnrecordedChildSetBackReadsPriorStatusFromDispatchHistory(t *testing.T) {
	t.Parallel()
	rig := unrecordedChildSetBackRig(t, false)
	rig.drainSetBack(t)
	if !slices.Equal(rig.client.statuses, []string{"triage"}) {
		t.Fatalf("status writes = %v, want triage from Dispatch's immediately preceding event, not the mirror's backlog", rig.client.statuses)
	}
}

func TestUnrecordedChildSetBackLeavesLaterPersonStatus(t *testing.T) {
	t.Parallel()
	rig := unrecordedChildSetBackRig(t, true)
	rig.drainSetBack(t)
	if len(rig.client.statuses) != 0 || rig.client.issues["LEGION-209"].Status != "todo" {
		t.Fatalf("status writes = %v, Dispatch status = %s; want no write over the person's later todo", rig.client.statuses, rig.client.issues["LEGION-209"].Status)
	}
}

type unrecordedChildRig struct {
	pool   *store.Pool
	client *chainDispatch
	runner *outbox
}

// drainSetBack runs the child's status lane and fails t unless the lane ran the set-back the rig
// queued: a lane that lists none of it writes nothing, which would pass either test unexamined.
func (rig *unrecordedChildRig) drainSetBack(t *testing.T) {
	t.Helper()
	if drained, _ := rig.runner.drain(t.Context(), "LEGION-209", []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		t.Fatal("status lane did not drain")
	}
	var left int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = 'LEGION-209' and kind = 'dispatch_status'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("status rows left = %d, want the set-back run and finished by the drain", left)
	}
}

func unrecordedChildSetBackRig(t *testing.T, laterPerson bool) *unrecordedChildRig {
	t.Helper()
	const child = "LEGION-209"
	line := newAncestryLine(t, basisSeedRoot)
	rig := &unrecordedChildRig{pool: line.pool, client: line.client,
		runner: &outbox{pool: line.pool, records: line.records, dispatch: line.client, dispatchProject: "LEGION", log: quietLogger(), now: time.Now}}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return line.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: child, Project: "LEGION", Seq: 1,
			Status: record.Carry("backlog"), Parent: record.Carry(basisSeedRoot)})
	}); err != nil {
		t.Fatal(err)
	}
	rig.client.eventLog = []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-209","status":"backlog"}}`),
		json.RawMessage(`{"seq":2,"type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-209","status":"triage","changed":["status"]}}`),
		json.RawMessage(`{"seq":3,"type":"issue.updated","actor":{"kind":"session","id":"other-architect"},"payload":{"key":"LEGION-209","status":"todo","changed":["status"]}}`),
	}
	shown := shownUnder(child, "todo", basisSeedRoot, true)
	shown.LastSeq = 3
	if laterPerson {
		rig.client.eventLog = append(rig.client.eventLog,
			json.RawMessage(`{"seq":4,"type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-209","status":"icebox","changed":["status"]}}`),
			json.RawMessage(`{"seq":5,"type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-209","status":"todo","changed":["status"]}}`))
		shown.Status, shown.LastSeq = "todo", 5
	}
	rig.client.issues[child] = shown
	fact := intake.DispatchIssue{Key: child, Parent: basisSeedRoot, Seq: 3, Type: "issue.updated", Status: "todo",
		StatusChanged: true, ActorSession: "other-architect", Title: child, Rank: "V", ResolvedRepo: "acme/widgets", HandedOver: true}
	prepared, err := line.w.prepareRepository(t.Context(), fact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), rig.pool, "dispatch", "unrecorded-child-todo", prepared, blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, rig.pool, child); got != nil {
		t.Fatalf("unauthorized child = %+v, want no workflow record", got)
	}
	var queued int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`, child).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("set-backs queued = %d, want one before the status lane runs", queued)
	}
	return rig
}

func TestUnrecordedChildSessionEditDoesNotUndoTodo(t *testing.T) {
	t.Parallel()
	line, fact := sessionChildHistoryRig(t, "todo", "todo", true)
	prepared, err := line.w.prepareRepository(t.Context(), fact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "session-edit", prepared,
		blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got == nil || got.Tree != "LEGION-168" {
		t.Fatalf("the already-todo child = %+v, want it recorded under its parent", got)
	}
	var writes int
	if err := line.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = 'LEGION-169' and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatalf("set-backs = %d, want none for a title edit", writes)
	}
}

func TestUnrecordedChildUnknownWriterTitleEditDoesNotBlockTodo(t *testing.T) {
	t.Parallel()
	line, _ := sessionChildHistoryRig(t, "todo", "todo", true)
	raw := []byte(`{"id":10,"seq":3,"issue_key":"LEGION-169","type":"issue.updated","notify":true,"payload":{"key":"LEGION-169","status":"todo","parent":"LEGION-168","title":"renamed","rank":"B","labels":["legion"],"resolved_repo":"acme/widgets","changed":["title"]}}`)
	fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-169", raw)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := line.w.prepareRepository(t.Context(), fact.(intake.DispatchIssue))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "unknown-writer-edit", prepared,
		blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got == nil || got.Tree != "LEGION-168" {
		t.Fatalf("the already-todo child = %+v, want it recorded under its parent", got)
	}
	var writes int
	if err := line.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = 'LEGION-169' and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("set-backs = %d, %v; want none for a title edit", writes, err)
	}
}

func TestOldDispatchSessionStatusWriteOnUnrecordedChildIsSetBack(t *testing.T) {
	t.Parallel()
	line, fact := sessionChildHistoryRig(t, "triage", "todo", true)
	prepared, err := line.w.prepareRepository(t.Context(), fact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "old-status-write", prepared,
		blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("session's unrecorded child = %+v, want no record", got)
	}
	var status string
	if err := line.pool.QueryRow(t.Context(), `select payload->>'status' from outbox where issue = 'LEGION-169' and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`).Scan(&status); err != nil || status != "triage" {
		t.Fatalf("set-back status = %q, %v; want triage from the prior event", status, err)
	}
}

func TestUnrecordedChildPersonTodoSupersedesPendingSessionWrite(t *testing.T) {
	t.Parallel()
	line, session := sessionChildHistoryRig(t, "triage", "todo", true)
	prepared, err := line.w.prepareRepository(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	handlers := []intake.Handler{blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "session-todo", prepared, handlers...); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("unauthorized session admitted child: %+v", got)
	}
	line.client.eventLog = append(line.client.eventLog,
		json.RawMessage(`{"seq":4,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":"icebox","parent":"LEGION-168","changed":["status"]}}`),
		json.RawMessage(`{"seq":5,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":"todo","parent":"LEGION-168","changed":["status"]}}`),
		json.RawMessage(`{"seq":6,"type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"body":"not a status change"}}`))
	shown := line.client.issues["LEGION-169"]
	shown.LastSeq = 6
	line.client.issues["LEGION-169"] = shown
	person := session
	person.Seq, person.ActorSession, person.PersonActor, person.StatusChanged = 5, "", "alice", true
	prepared, err = line.w.prepareRepository(t.Context(), person)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "person-todo", prepared, handlers...); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got == nil || got.Tree != "LEGION-168" {
		t.Fatalf("person's later todo left child = %+v, want it recorded in the tree", got)
	}
	var pending int
	if err := line.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = 'LEGION-169' and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending set-backs = %d, %v; want none after the person's later todo", pending, err)
	}
}

func TestPersonStatusDoesNotAuthorizeALaterSessionReparent(t *testing.T) {
	t.Parallel()
	line, session := sessionChildHistoryRig(t, "triage", "todo", true)
	prepared, err := line.w.prepareRepository(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	handlers := []intake.Handler{blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "session-todo-before-reparent", prepared, handlers...); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("unauthorized session admitted child: %+v", got)
	}
	line.client.eventLog = append(line.client.eventLog,
		json.RawMessage(`{"seq":4,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":"icebox","parent":"LEGION-168","changed":["status"]}}`),
		json.RawMessage(`{"seq":5,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":"todo","parent":"LEGION-168","changed":["status"]}}`),
		json.RawMessage(`{"seq":6,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"session","id":"other-architect"},"payload":{"key":"LEGION-169","status":"todo","parent":null,"changed":["parent"]}}`))
	shown := line.client.issues["LEGION-169"]
	shown.LastSeq, shown.Parent = 6, nil
	line.client.issues["LEGION-169"] = shown
	person := session
	person.Seq, person.ActorSession, person.PersonActor, person.StatusChanged = 5, "", "alice", true
	prepared, err = line.w.prepareRepository(t.Context(), person)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.PersonActor != "" {
		t.Fatalf("later session reparent was attributed to %q", prepared.PersonActor)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "person-todo-before-reparent", prepared, handlers...); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("the later session reparent started unauthorized work: %+v", got)
	}
}

func TestUnrecordedChildSessionStatusWithMissingHistoryRetries(t *testing.T) {
	t.Parallel()
	line, fact := sessionChildHistoryRig(t, "triage", "todo", false)
	if _, err := line.w.prepareRepository(t.Context(), fact); err == nil {
		t.Fatal("preparation accepted an event with no preceding status in Dispatch's log")
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("child = %+v, want no record after the failed history read", got)
	}
}

func TestUnrecordedChildSessionStatusWithStaleHistoryRetries(t *testing.T) {
	t.Parallel()
	line, fact := sessionChildHistoryRig(t, "triage", "todo", true)
	line.client.eventLog = line.client.eventLog[:2]
	if _, err := line.w.prepareRepository(t.Context(), fact); err == nil {
		t.Fatal("preparation accepted a history that does not contain the delivered status event")
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("child = %+v, want no record after the stale history read", got)
	}
}

func TestUnrecordedChildSessionStatusWithMissingIntermediateEventRetries(t *testing.T) {
	t.Parallel()
	line, fact := sessionChildHistoryRig(t, "triage", "todo", true)
	line.client.eventLog = []json.RawMessage{line.client.eventLog[0], line.client.eventLog[2]}
	if _, err := line.w.prepareRepository(t.Context(), fact); err == nil {
		t.Fatal("preparation accepted a history missing the immediately preceding status event")
	}
	if got := readIssue(t, line.pool, "LEGION-169"); got != nil {
		t.Fatalf("child = %+v, want no record after the incomplete history read", got)
	}
}

func TestUnrecordedChildSetBackPayloadIsReadableByOldDecoder(t *testing.T) {
	t.Parallel()
	line, fact := sessionChildHistoryRig(t, "triage", "todo", true)
	prepared, err := line.w.prepareRepository(t.Context(), fact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "old-decoder", prepared,
		blockers.NewMirror(line.records, "LEGION"), line.engine, line.admit); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := line.pool.QueryRow(t.Context(), `select payload from outbox where issue = 'LEGION-169' and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var old struct {
		Kind            string `json:"kind"`
		Status          string `json:"status"`
		ObservedStatus  string `json:"observedStatus"`
		Reason          string `json:"reason"`
		CloseGeneration uint64 `json:"closeGeneration"`
		ObservedSeq     int64  `json:"observedSeq"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&old); err != nil {
		t.Fatalf("earlier strict decoder refused %s: %v", raw, err)
	}
	if old.Kind != "reassert" || old.Status != "triage" || old.ObservedStatus != "todo" || old.ObservedSeq != 3 {
		t.Fatalf("earlier decoder read %+v, want triage over todo fenced on sequence 3", old)
	}
}

func sessionChildHistoryRig(t *testing.T, previous, current string, history bool) (*ancestryLine, intake.DispatchIssue) {
	t.Helper()
	const tree, child = "LEGION-168", "LEGION-169"
	line := newAncestryLine(t, tree)
	shown := shownUnder(child, current, tree, true)
	shown.LastSeq = 3
	line.client.issues[child] = shown
	if history {
		line.client.eventLog = []json.RawMessage{
			json.RawMessage(`{"seq":1,"issue_key":"LEGION-169","type":"issue.created","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":"backlog","parent":"LEGION-168"}}`),
			json.RawMessage(fmt.Sprintf(`{"seq":2,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"key":"LEGION-169","status":%q,"parent":"LEGION-168"}}`, previous)),
			json.RawMessage(fmt.Sprintf(`{"seq":3,"issue_key":"LEGION-169","type":"issue.updated","actor":{"kind":"session","id":"other-architect"},"payload":{"key":"LEGION-169","status":%q,"parent":"LEGION-168"}}`, current)),
		}
	}
	return line, intake.DispatchIssue{Key: child, Parent: tree, Seq: 3, Type: "issue.updated", Status: current,
		ActorSession: "other-architect", Title: child, Rank: "B", ResolvedRepo: "acme/widgets", HandedOver: true}
}
