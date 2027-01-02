package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type rootEdit struct {
	name, field, before, after string
	bound, binds, unbinds      bool
}

const (
	liveParent = "LEGION-541"
	idleParent = "LEGION-542"
)

var renameOfAFreeRoot = rootEdit{name: "a rename of a root with no parent", field: "title"}

type rootStep struct {
	edits            bool
	status           string
	unlabels, labels bool
	session, role    string
	asked            bool
	closes, fails    bool
	unverified       bool
	stopFrom         string
}

var (
	editRoot      = rootStep{edits: true}
	parkRoot      = rootStep{status: "backlog"}
	todoRoot      = rootStep{status: "todo"}
	provenClose   = rootStep{status: record.DoneStatus, closes: true, session: dispatch.DaemonSession(xpRoot)}
	failedCheck   = rootStep{fails: true}
	otherClose    = rootStep{status: record.DoneStatus, closes: true, unverified: true}
	begunBySome   = rootStep{status: "in_progress", session: "ses_other"}
	askedTodo     = rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot), asked: true}
	unaskedTodo   = rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot)}
	begunByPerson = rootStep{status: "in_progress"}
	sessionTodo   = rootStep{status: "todo", session: "ses_other"}
	sessionPark   = rootStep{status: "backlog", session: "ses_other"}
	controlTodo   = rootStep{status: "todo", session: "ses_controller", role: "controller"}
	stopFromAbove = rootStep{stopFrom: liveParent}
	unlabelled    = rootStep{unlabels: true}
	relabelled    = rootStep{labels: true}
)

func (s rootStep) withEdit() rootStep {
	s.edits = true
	return s
}

type rootHistory struct {
	name  string
	known int
	waits bool
	steps []rootStep
	ends  string
	kept  int

	endsUndelivered       string
	failureReadOnReopen   bool
	unlistedWithoutALink  bool
	standsWithoutALink    bool
	closeUnreadWhereBound bool
	endsBound             string
	placeHeld             bool
	shownShort            []string
	endsShown             string
	keptShown             int
	unkeptWhenListed      int
	endsListed            string
	reopensLaterWhenLost  bool
	reads                 []string
}

var everyHistory = os.Getenv("LEGION_TEST_EVERY_HISTORY") == "1"

func (h rootHistory) readIn(t *testing.T, order string, orders []string) bool {
	t.Helper()
	for _, read := range h.reads {
		if !slices.Contains(orders, read) {
			t.Fatalf("the history %q names the reading order %q, which is none of %q", h.name, read, orders)
		}
	}
	return everyHistory || slices.Contains(h.reads, order)
}

func (h rootHistory) endsIn(order string) string {
	if h.endsUndelivered != "" && (order == "only by listings" || order == "by a listing after each step") {
		return h.endsUndelivered
	}
	return h.ends
}

func (h rootHistory) keptIn(order string) int {
	if h.failureReadOnReopen && order == "by a listing after each step" {
		return h.kept - 1
	}
	return h.kept
}

var unreadOrders = []string{"late", "late, the newest first", "late, after a listing", "late, after a restart", "late, after a listing and an admission pass", "only by listings"}

// fromState returns the end and the kept failures that Dispatch's current state alone gives the root. That state names
// the newest close and the newest todo, so for the orders in shownShort it lacks what the log tells of the moves before them.
func (h rootHistory) fromState(order string) (string, int) {
	if slices.Contains(h.shownShort, order) {
		return h.endsShown, h.keptShown
	}
	if order == "by a listing after each step" {
		return cmp.Or(h.endsListed, h.endsIn(order)), h.keptIn(order) - h.unkeptWhenListed
	}
	return h.endsIn(order), h.keptIn(order)
}

func (h rootHistory) closesUnprovenWhenListed(order string) bool {
	return strings.Contains(order, "listing") && slices.ContainsFunc(h.steps[h.known:], func(step rootStep) bool { return step.closes && !step.unverified })
}

func (h rootHistory) decides(end rootEnd, order string) bool {
	return (h.ends == "" || end.Ends == h.endsIn(order)) && end.Kept == h.keptIn(order) && end.Slotted == (end.Ends == "runs") && end.Failing == ""
}

var rootHistories = []rootHistory{
	{name: "edit", steps: []rootStep{editRoot}, ends: "runs"},
	{name: "edit, park", steps: []rootStep{editRoot, parkRoot}, ends: "stopped"},
	{name: "park, edit", steps: []rootStep{parkRoot, editRoot}, ends: "stopped"},
	{name: "edit and park in one event", steps: []rootStep{parkRoot.withEdit()}, ends: "stopped"},
	{name: "park, todo", steps: []rootStep{parkRoot, todoRoot}, ends: "runs"},
	{name: "park, edit, todo", steps: []rootStep{parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "park, todo, edit", steps: []rootStep{parkRoot, todoRoot, editRoot}, ends: "runs"},
	{name: "park, edit and todo in one event", steps: []rootStep{parkRoot, todoRoot.withEdit()}, ends: "runs"},
	{name: "edit and park in one event, todo", steps: []rootStep{parkRoot.withEdit(), todoRoot}, ends: "runs"},
	{name: "park, todo, park, edit", steps: []rootStep{parkRoot, todoRoot, parkRoot, editRoot}, ends: "stopped"},
	{name: "park, todo, park, edit, todo", steps: []rootStep{parkRoot, todoRoot, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "known park, edit, todo", known: 1, steps: []rootStep{parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "known park, todo, edit", known: 1, steps: []rootStep{parkRoot, todoRoot, editRoot}, ends: "runs"},
	{name: "park, edit, a session's todo", steps: []rootStep{parkRoot, editRoot, {status: "todo", session: "ses_other"}}, ends: "stopped"},
	{name: "label removed, edit", steps: []rootStep{{unlabels: true}, editRoot}, ends: "stopped"},
	{name: "close, edit", steps: []rootStep{provenClose, editRoot}, ends: "stopped", reads: []string{"late, the newest first"}},
	{name: "close, edit, todo", steps: []rootStep{provenClose, editRoot, todoRoot}, ends: "runs"},
	{name: "close, todo, edit", steps: []rootStep{provenClose, todoRoot, editRoot}, ends: "runs"},
	{name: "close, failed check, edit, todo", steps: []rootStep{provenClose, failedCheck, editRoot, todoRoot}, ends: "runs", kept: 1, unkeptWhenListed: 1},
	{name: "known close, edit, todo", known: 1, steps: []rootStep{provenClose, editRoot, todoRoot}, ends: "runs"},
	{name: "known close, todo, edit", known: 1, steps: []rootStep{provenClose, todoRoot, editRoot}, ends: "runs"},
	{name: "close, todo, edit and park in one event", steps: []rootStep{provenClose, todoRoot, parkRoot.withEdit()}, ends: "stopped"},
	{name: "close, park, edit", steps: []rootStep{provenClose, parkRoot, editRoot}, ends: "stopped"},
	{name: "close, park, edit, todo", steps: []rootStep{provenClose, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "close, a person's in_progress, edit and park in one event", steps: []rootStep{provenClose, {status: "in_progress"}, parkRoot.withEdit()}, ends: "stopped"},
	{name: "close, a person's in_progress, park, edit, todo", steps: []rootStep{provenClose, {status: "in_progress"}, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "close, a session's in_progress, edit, park", steps: []rootStep{provenClose, begunBySome, editRoot, parkRoot}, ends: "stopped"},
	{name: "a waiting root, edit", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, editRoot}, ends: "runs"},
	{name: "a waiting root, edit, park", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, editRoot, parkRoot}, ends: "stopped", reads: []string{"in order, each todo lost"}},
	{name: "a waiting root, edit and park in one event", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, parkRoot.withEdit()}, ends: "stopped"},
	{name: "a waiting root, park, edit, todo", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "park, edit, the todo a person asked the daemon for", steps: []rootStep{parkRoot, editRoot, askedTodo}, ends: "runs"},
	{name: "park, the todo a person asked the daemon for, edit", steps: []rootStep{parkRoot, askedTodo, editRoot}, ends: "runs"},
	{name: "known park, the todo a person asked the daemon for, edit", known: 1, steps: []rootStep{parkRoot, askedTodo, editRoot}, ends: "runs"},
	{name: "known park, the todo a person asked the daemon for, edit, park", known: 1, steps: []rootStep{parkRoot, askedTodo, editRoot, parkRoot}, ends: "stopped", reopensLaterWhenLost: true},
	{name: "known park, the todo a person asked the daemon for, edit, park, todo", known: 1, steps: []rootStep{parkRoot, askedTodo, editRoot, parkRoot, todoRoot}, ends: "runs", reopensLaterWhenLost: true},
	{name: "close, todo, close, edit, todo", steps: []rootStep{provenClose, todoRoot, provenClose, editRoot, todoRoot}, ends: "runs"},
	{name: "known close, todo, close, edit, todo", known: 1, steps: []rootStep{provenClose, todoRoot, provenClose, editRoot, todoRoot}, ends: "runs"},
	{name: "known close, todo, close, edit, park", known: 1, steps: []rootStep{provenClose, todoRoot, provenClose, editRoot, parkRoot}, ends: "stopped"},
	{name: "close, todo, close, edit, park", steps: []rootStep{provenClose, todoRoot, provenClose, editRoot, parkRoot}, ends: "stopped"},
	{name: "close, a person's in_progress, edit", steps: []rootStep{provenClose, {status: "in_progress"}, editRoot}},
	{name: "known close, a person's in_progress, edit, park, todo", known: 1, steps: []rootStep{provenClose, {status: "in_progress"}, editRoot, parkRoot, todoRoot}, ends: "runs"},
	{name: "label removed, edit, label and todo", steps: []rootStep{{unlabels: true}, editRoot, {labels: true}, parkRoot, todoRoot}, ends: "runs"},
	{name: "park, todo, label removed, edit, label", steps: []rootStep{parkRoot, todoRoot, {unlabels: true}, editRoot, {labels: true}}, ends: "stopped", placeHeld: true, reads: []string{"late"}},
	{name: "park, todo, label removed, edit, label, park, todo",
		steps: []rootStep{parkRoot, todoRoot, {unlabels: true}, editRoot, {labels: true}, parkRoot, todoRoot}, ends: "runs"},
	{name: "close, a session's in_progress, edit, todo", steps: []rootStep{provenClose, begunBySome, editRoot, todoRoot}, ends: "runs", reads: []string{"by a listing after each step"}},
	{name: "close, a session's in_progress, edit, a session's todo", steps: []rootStep{provenClose, begunBySome, editRoot, {status: "todo", session: "ses_other"}}},
	{name: "close, a person's in_progress, todo, park, edit", steps: []rootStep{provenClose, {status: "in_progress"}, todoRoot, parkRoot, editRoot}, ends: "stopped"},
	{name: "close, failed check, a session's in_progress, edit, todo", steps: []rootStep{provenClose, failedCheck, begunBySome, editRoot, todoRoot}, ends: "runs", kept: 1, unkeptWhenListed: 1},
	{name: "close, failed check, todo, close, failed check, edit, todo",
		steps: []rootStep{provenClose, failedCheck, todoRoot, provenClose, failedCheck, editRoot, todoRoot}, ends: "runs", kept: 2,
		shownShort: unreadOrders[:2], endsShown: "runs", keptShown: 1, unkeptWhenListed: 2},
	{name: "known close, failed check, todo, close, failed check, edit, todo", known: 1,
		steps: []rootStep{provenClose, failedCheck, todoRoot, provenClose, failedCheck, editRoot, todoRoot}, ends: "runs", kept: 2,
		shownShort: unreadOrders[1:2], endsShown: "runs", keptShown: 1, unkeptWhenListed: 1, reads: []string{"in order, each todo lost"}},
	{name: "close, failed check, todo, close, failed check, edit, park",
		steps: []rootStep{provenClose, failedCheck, todoRoot, provenClose, failedCheck, editRoot, parkRoot}, ends: "stopped", kept: 2, failureReadOnReopen: true,
		shownShort: unreadOrders, endsShown: "stopped", unkeptWhenListed: 1, reads: []string{"late, after a listing"}},
	{name: "close, failed check, todo, close, failed check, edit, park, todo",
		steps: []rootStep{provenClose, failedCheck, todoRoot, provenClose, failedCheck, editRoot, parkRoot, todoRoot}, ends: "runs", kept: 2, unkeptWhenListed: 2, reads: []string{"late, after a listing"}},
	{name: "close, todo, a person's close, edit, todo", steps: []rootStep{provenClose, todoRoot, otherClose, editRoot, todoRoot}, ends: "runs"},
	{name: "park, todo, edit, label removed", steps: []rootStep{parkRoot, todoRoot, editRoot, {unlabels: true}}, ends: "stopped", reads: []string{"late, the newest first"}},
	{name: "known park, todo, edit, label removed", known: 1, steps: []rootStep{parkRoot, todoRoot, editRoot, {unlabels: true}}, ends: "stopped", reads: []string{"late, after a listing and an admission pass"}},
	{name: "a waiting root, edit, label removed", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, editRoot, {unlabels: true}}, ends: "stopped", reads: []string{"late, after a restart"}},
	{name: "label removed, edit, todo", steps: []rootStep{{unlabels: true}, editRoot, todoRoot}, ends: "stopped", unlistedWithoutALink: true, reads: []string{"by a listing after each step"}},
	{name: "label removed, edit, park", steps: []rootStep{{unlabels: true}, editRoot, parkRoot}, ends: "stopped"},
	{name: "label removed, edit, a person's close", steps: []rootStep{{unlabels: true}, editRoot, otherClose}, ends: "stopped"},
	{name: "a person's close, edit, todo", steps: []rootStep{otherClose, editRoot, todoRoot}, ends: "runs"},
	{name: "park, todo, a person's in_progress, edit", steps: []rootStep{parkRoot, todoRoot, begunByPerson, editRoot}, ends: "runs", standsWithoutALink: true, reads: []string{"only by listings"}},
	{name: "park, todo, a session's in_progress, edit", steps: []rootStep{parkRoot, todoRoot, begunBySome, editRoot}, ends: "runs", reads: []string{"late, after a listing"}},
	{name: "close, todo, a person's in_progress, edit", steps: []rootStep{provenClose, todoRoot, begunByPerson, editRoot}, ends: "runs", standsWithoutALink: true, reads: []string{"late"}},
	{name: "close, todo, a session's in_progress, edit", steps: []rootStep{provenClose, todoRoot, begunBySome, editRoot}, ends: "runs", reads: []string{"only by listings"}},
	{name: "known park and todo, a person's close, todo, edit", known: 2, steps: []rootStep{parkRoot, todoRoot, otherClose, todoRoot, editRoot}, ends: "runs", reads: []string{"late, after a listing and an admission pass"}},
	{name: "known park and todo, a person's close, a session's todo, edit", known: 2, steps: []rootStep{parkRoot, todoRoot, otherClose, sessionTodo, editRoot}, ends: "runs", reads: []string{"late, the newest first"}},
	{name: "known park and todo, park, todo, edit", known: 2, steps: []rootStep{parkRoot, todoRoot, parkRoot, todoRoot, editRoot}, ends: "runs", reads: []string{"only by listings"}},
	{name: "known park, edit, todo, a person's close, a session's todo", known: 1, steps: []rootStep{parkRoot, editRoot, todoRoot, otherClose, sessionTodo}, ends: "runs",
		shownShort: slices.Concat(unreadOrders, []string{"in order, each todo lost"}), endsShown: "stopped", reads: []string{"late, after a restart"}},
	{name: "close, a session's todo, edit", steps: []rootStep{provenClose, sessionTodo, editRoot}, ends: "stopped", closeUnreadWhereBound: true, endsListed: "runs", reads: []string{"in order", "late, after a restart"}},
	{name: "a person's close, a session's todo, edit", steps: []rootStep{otherClose, sessionTodo, editRoot}, ends: "runs", reads: []string{"in order"}},
	{name: "edit, an asked todo, park", steps: []rootStep{editRoot, askedTodo, parkRoot}, ends: "stopped", reads: []string{"only by listings"}},
	{name: "a stop from above, edit, an asked todo", steps: []rootStep{stopFromAbove, editRoot, askedTodo}, ends: "runs", reads: []string{"late, after a listing"}},
	{name: "a stop from above, edit", steps: []rootStep{stopFromAbove, editRoot}, ends: "stopped", endsUndelivered: "runs", reads: []string{"late, after a listing and an admission pass"}},
	{name: "a stop from above, todo, edit", steps: []rootStep{stopFromAbove, todoRoot, editRoot}, ends: "runs", reads: []string{"late, after a listing"}},
	{name: "a stop from above, todo, park, edit", steps: []rootStep{stopFromAbove, todoRoot, parkRoot, editRoot}, ends: "stopped", reads: []string{"late, after a restart"}},
	{name: "a stop from above, todo, label removed, edit, label", steps: []rootStep{stopFromAbove, todoRoot, unlabelled, editRoot, relabelled}, ends: "stopped", placeHeld: true, reads: []string{"late"}},
	{name: "a stop from above, todo, park, edit, a session's todo", steps: []rootStep{stopFromAbove, todoRoot, parkRoot, editRoot, sessionTodo}, ends: "stopped", reads: []string{"by a listing after each step"}},
	{name: "park, todo, a stop from above, edit", steps: []rootStep{parkRoot, todoRoot, stopFromAbove, editRoot}, ends: "stopped", reads: []string{"late, after a restart"}},
	{name: "park, a stop from above, todo, edit", steps: []rootStep{parkRoot, stopFromAbove, todoRoot, editRoot}, ends: "runs", reads: []string{"in order, each todo lost"}},
	{name: "close, an asked todo, a person's close, a session's todo, edit", steps: []rootStep{provenClose, askedTodo, otherClose, sessionTodo, editRoot}, ends: "runs", reads: []string{"late"}},
	{name: "close, failed check, a person's close, edit, todo", steps: []rootStep{provenClose, failedCheck, askedTodo, otherClose, editRoot, todoRoot}, ends: "runs", kept: 1, unkeptWhenListed: 1, reads: []string{"late, the newest first"}},
	{name: "a known person's close, todo, label removed, edit, label", known: 1, steps: []rootStep{otherClose, todoRoot, unlabelled, editRoot, relabelled}, ends: "stopped", reads: []string{"late, after a listing and an admission pass"}},
	{name: "a known person's close, todo, a stop from above, edit", known: 1, steps: []rootStep{otherClose, todoRoot, stopFromAbove, editRoot}, ends: "stopped", reads: []string{"in order, each todo lost"}},
	{name: "a known person's park, todo, close, edit, a session's in_progress", known: 1, steps: []rootStep{parkRoot, todoRoot, otherClose, editRoot, begunBySome}, ends: "stopped", reads: []string{"in order, each todo lost", "late, the newest first"}},
	{name: "known park and todo, a person's close, edit, a session's in_progress", known: 2, steps: []rootStep{parkRoot, todoRoot, otherClose, editRoot, begunBySome}, ends: "stopped", reads: []string{"late, the newest first"}},
	{name: "known park and todo, close, edit, a session's in_progress", known: 2, steps: []rootStep{parkRoot, todoRoot, provenClose, editRoot, begunBySome}, ends: "stopped", reads: []string{"late, after a listing and an admission pass"}},
	{name: "a known person's close, a stop from above, edit, todo", known: 1, steps: []rootStep{otherClose, stopFromAbove, editRoot, todoRoot}, ends: "runs", reads: []string{"in order, each todo lost"}},
	{name: "known park and todo, park, a person's close, edit, a session's in_progress", known: 2, steps: []rootStep{parkRoot, todoRoot, parkRoot, otherClose, editRoot, begunBySome}, ends: "stopped", reads: []string{"only by listings"}},
	{name: "known park and todo, a person's close, a stop from above, edit, a session's in_progress", known: 2, steps: []rootStep{parkRoot, todoRoot, otherClose, stopFromAbove, editRoot, begunBySome}, ends: "stopped", reads: []string{"in order"}},
	{name: "a person's close, todo, a session's in_progress, edit", steps: []rootStep{otherClose, todoRoot, begunBySome, editRoot}, ends: "runs", reads: []string{"in order"}},
	{name: "park, close, label removed, an asked todo, edit, label", steps: []rootStep{parkRoot, provenClose, unlabelled, askedTodo, editRoot, relabelled}, ends: "stopped", endsBound: "runs", endsListed: "runs", reads: []string{"by a listing after each step"}},
	{name: "a stop from above, an asked todo, a stop from above, a person's close, edit", steps: []rootStep{stopFromAbove, askedTodo, stopFromAbove, otherClose, editRoot}, ends: "stopped", reads: []string{"by a listing after each step"}},
	{name: "a session's park, edit, the session's todo", steps: []rootStep{sessionPark, editRoot, sessionTodo}, ends: "stopped", endsBound: "runs", reads: []string{"in order"}},
	{name: "label removed, a session's todo, edit, a session's in_progress, todo, label",
		steps: []rootStep{unlabelled, sessionTodo, editRoot, begunBySome, todoRoot, relabelled}, ends: "runs", reads: []string{"only by listings"}},
	{name: "a known person's close, todo, a session's in_progress, a stop from above, edit", known: 1, steps: []rootStep{otherClose, todoRoot, begunBySome, stopFromAbove, editRoot}, ends: "stopped", reads: []string{"late, the newest first"}},
}

type historyBoard struct {
	*xpBoard
	closes        int
	reads         atomic.Int64
	workflows     atomic.Int64
	omitLifecycle bool
	pool          *store.Pool
	readmission   string
}

func (b *historyBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	b.reads.Add(1)
	return b.xpBoard.EventsPage(ctx, key, after)
}

func (b *historyBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	b.reads.Add(1)
	return b.xpBoard.EventsAfter(ctx, key, after)
}

func (b *historyBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if key == xpRoot {
		b.workflows.Add(1)
	}
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, key)
	if err != nil {
		return snapshot, err
	}
	page, err := b.xpBoard.EventsPage(ctx, key, 0)
	if err != nil {
		return snapshot, err
	}
	snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: snapshot.Status, IssueRevision: snapshot.Revision}}
	var fold lifecycleFold
	stored := []json.RawMessage{}
	for _, raw := range page.Events {
		var event struct {
			lifecycleInput
			At time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return snapshot, err
		}
		if event.Seq > snapshot.Revision {
			continue
		}
		stored = append(stored, raw)
		if !b.omitLifecycle {
			if err := fold.apply(key, event.lifecycleInput); err != nil {
				return snapshot, err
			}
		}
		var payload struct {
			Changed []string `json:"changed"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return snapshot, err
		}
		if event.Type == "issue.closed" || slices.Contains(payload.Changed, "status") {
			actor := dispatch.Actor{Kind: event.Actor.Kind, ID: event.Actor.ID}
			snapshot.People.Status.Changed = &dispatch.WorkflowPeopleSource{EventID: event.ID, Sequence: event.Seq, At: event.At, Actor: actor}
		}
	}
	if !b.omitLifecycle {
		events, err := json.Marshal(stored)
		if err != nil {
			return snapshot, err
		}
		var readmission report.TaskReadmission
		if err := b.pool.QueryRow(ctx, b.readmission, key, dispatch.DaemonSession(key), max(fold.ownStop, fold.CloseSeq), snapshot.Parent != nil,
			fold.parentSeq, events).Scan(&readmission); err != nil {
			return snapshot, fmt.Errorf("read the readmission of %s: %w", key, err)
		}
		readmission.ParentChangeSeq = fold.parentSeq
		readmission.RootStartFenceSeq = max(readmission.RootStartFenceSeq, fold.parentSeq, fold.labelSeq)
		fold.Readmission = &readmission
		snapshot.Lifecycle = &fold.TaskLifecycle
	}
	return snapshot, nil
}

func TestAHistoryBoardProjectsItsStoredLifecycleEvents(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, linkUnderALiveTree)
	h.served.omitLifecycle = false
	park := h.store(parkRoot.withEdit())
	todo := h.store(todoRoot)
	notice := h.store(stopFromAbove)
	snapshot, err := h.served.WorkflowSnapshot(t.Context(), xpRoot)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := snapshot.Lifecycle
	if lifecycle == nil || lifecycle.Last == nil || lifecycle.Holding == nil || lifecycle.Resumed == nil {
		t.Fatalf("want the later stop from above and the Todo that followed the park, got %+v", lifecycle)
	}
	if lifecycle.Last.ID != notice.Event || lifecycle.Holding.By != liveParent || lifecycle.HoldSeq != notice.Revision ||
		lifecycle.Resumed.ID != todo.Event || lifecycle.Resumed.ClearsSeq != park.Revision || lifecycle.Resumed.Parent != liveParent {
		t.Fatalf("stop %+v, hold %+v at %d, Todo %+v; want notice %d at %d and Todo %d clearing the park at %d",
			lifecycle.Last, lifecycle.Holding, lifecycle.HoldSeq, lifecycle.Resumed, notice.Event, notice.Revision, todo.Event, park.Revision)
	}
}

type lifecycleInput struct {
	ID      int64                     `json:"id"`
	Seq     int64                     `json:"seq"`
	Type    string                    `json:"type"`
	Actor   report.TaskLifecycleActor `json:"actor"`
	Payload json.RawMessage           `json:"payload"`
}

type lifecycleFold struct {
	report.TaskLifecycle
	ownStop, parentSeq, labelSeq int64
}

type taskLifecyclePayload struct {
	Status            string          `json:"status"`
	Parent            string          `json:"parent"`
	Labels            []string        `json:"labels"`
	Changed           []string        `json:"changed"`
	WriterRole        string          `json:"status_role"`
	Rights            bool            `json:"status_rights"`
	LegionLabelChange string          `json:"legion_label_change"`
	TodoAfterStop     json.RawMessage `json:"todo_after_stop"`
	Close             struct {
		Disposition string `json:"disposition"`
	} `json:"close"`
}

func (f *lifecycleFold) apply(issue string, input lifecycleInput) error {
	event := &report.TaskLifecycleEvent{ID: input.ID, Seq: input.Seq, Actor: input.Actor}
	var payload taskLifecyclePayload
	switch input.Type {
	case "issue.stopped":
		var notice struct {
			By    string `json:"by"`
			BySeq int64  `json:"by_seq"`
			Cause string `json:"cause"`
		}
		if err := json.Unmarshal(input.Payload, &notice); err != nil {
			return err
		}
		event.By, event.BySeq, event.Cause = notice.By, notice.BySeq, notice.Cause
	case "issue.updated", "issue.closed":
		if err := json.Unmarshal(input.Payload, &payload); err != nil {
			return err
		}
		event.Status, event.Parent, event.WriterRole = payload.Status, payload.Parent, payload.WriterRole
		event.Labeled = slices.ContainsFunc(payload.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
	default:
		return nil
	}
	f.fold(issue, input.Type, event, payload)
	if input.Type == "issue.updated" && slices.Contains(payload.Changed, "parent") {
		f.parentSeq = event.Seq
	}
	if payload.LegionLabelChange != "" {
		f.labelSeq = event.Seq
	}
	if event.By == issue && (event.Cause == "backlog" || event.Cause == "label_removed") {
		f.ownStop = event.Seq
	}
	return nil
}

func (f *lifecycleFold) fold(issue, kind string, event *report.TaskLifecycleEvent, payload taskLifecyclePayload) {
	moved := slices.Contains(payload.Changed, "status")
	person := event.Actor.Kind == "user" && event.Actor.ID != ""
	controller := event.WriterRole == "controller"
	switch kind {
	case "issue.closed":
		f.CloseSeq = event.Seq
		f.UnattributedTodo = nil
		if payload.Close.Disposition == "cancelled" {
			event.Cause = "cancelled"
		}
	case "issue.updated":
		switch {
		case payload.LegionLabelChange == "removed":
			event.Cause = "label_removed"
		case event.Status == "backlog" && payload.Rights && !moved:
			event.Cause, event.ExplicitStop = "backlog", true
		case moved && slices.Contains([]string{"backlog", "icebox", "triage"}, event.Status):
			event.Cause = "backlog"
		}
	}
	if event.Cause != "" {
		if kind != "issue.stopped" {
			event.By, event.BySeq = issue, event.Seq
		}
		f.Last = event
		f.UnattributedTodo = nil
		if event.WriterRole == "managing_parent" && !event.ExplicitStop && event.Cause == "backlog" {
			return
		}
		if f.Holding == nil {
			f.Holding = event
		}
		if f.Holding.By == event.By || kind == "issue.stopped" {
			f.HoldSeq = event.Seq
		}
		if f.Holding != event && sessionOwnsLifecycleStop(f.Holding, issue) &&
			(kind == "issue.stopped" || event.Actor != f.Holding.Actor || controller) {
			if kind != "issue.stopped" && (person || controller) {
				f.Holding = event
			} else {
				held := *f.Holding
				held.Actor, held.WriterRole = report.TaskLifecycleActor{}, ""
				f.Holding = &held
			}
		}
		return
	}
	if kind == "issue.updated" && (slices.Contains(payload.Changed, "parent") || payload.LegionLabelChange != "") {
		f.UnattributedTodo = nil
	}
	if kind != "issue.updated" || event.Status != "todo" || f.Holding == nil {
		return
	}
	if moved {
		f.UnattributedTodo = nil
	}
	proof, _ := strconv.ParseInt(string(payload.TodoAfterStop), 10, 64)
	child := payload.Parent != ""
	if !child && moved && !controller && event.Actor.Kind == "session" {
		if event.Actor.ID == dispatch.DaemonSession(issue) {
			f.UnattributedTodo = &report.TaskLifecycleEventRef{ID: event.ID, Seq: event.Seq}
			return
		}
	}
	if person && proof > 0 && proof == f.HoldSeq {
		event.StopProof = proof
	} else if !moved || !person && !(child && (controller || sessionOwnsLifecycleStop(f.Holding, issue) && event.Actor == f.Holding.Actor)) {
		return
	}
	event.By, event.BySeq, event.ClearsSeq = f.Holding.By, f.Holding.BySeq, f.HoldSeq
	f.Holding, f.Resumed, f.HoldSeq = nil, event, 0
	f.UnattributedTodo = nil
}

func sessionOwnsLifecycleStop(event *report.TaskLifecycleEvent, issue string) bool {
	return event.By == issue && event.Actor.Kind == "session" && event.Actor.ID != "" && event.WriterRole != "controller"
}

func (b *historyBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	listed, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, listed), err
}

type historyRig struct {
	*xpRig
	served         *historyBoard
	edit           rootEdit
	parent, status string
	labeled        bool
	owed           []intake.IssueHint
	failing        []string
	broken         []string
	rounds         int
}

func newHistoryRig(t *testing.T, edit rootEdit) *historyRig {
	t.Helper()
	return historyRigOf(t, edit, xpShape{})
}

func historyRigOf(t *testing.T, edit rootEdit, shape xpShape) *historyRig {
	t.Helper()
	h := &historyRig{xpRig: newXPRig(t, shape), edit: edit, parent: edit.before, status: "in_progress", labeled: true}
	h.exec(`update issues set parent = nullif($2, ''), handout_seq = last_dispatch_seq where key = $1`, xpRoot, edit.before)
	putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: liveParent, Tree: liveParent, Project: "LEGION", Title: liveParent, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	h.exec(`insert into slots (issue, index, admitted_at) values ($1, 1, now())`, liveParent)
	trees := []string{liveParent}
	if !shape.unrecorded {
		trees = append(trees, xpRoot)
	}
	for _, tree := range trees {
		if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", tree) }); err != nil {
			t.Fatal(err)
		}
	}
	readmission, err := os.ReadFile("../../../envoy/internal/dispatch/workflowstore/task_readmission.sql")
	if err != nil {
		t.Fatal(err)
	}
	h.served = &historyBoard{xpBoard: h.board, pool: h.pool, readmission: `with events as (
		select * from jsonb_to_recordset($6::jsonb) as e(id bigint, seq bigint, type text, issue_key text, actor jsonb, payload jsonb)
	) select (` + string(readmission) + ")"}
	h.w.dispatch, h.queue.client, h.queue.apply = h.served, h.served, h.wakeForAdmission
	h.board.put(liveParent, "in_progress", "", true)
	h.board.put(idleParent, "in_progress", "", false)
	h.board.mu.Lock()
	h.board.issues[xpRoot].parent, h.board.issues[xpRoot].taskParent = edit.before, edit.bound
	h.board.issues[xpRoot].seq = 0
	h.board.mu.Unlock()
	h.board.store(xpRoot, "issue.created", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo,
		"status": "in_progress", "parent": edit.before, "labels": []string{dispatch.LegionLabel}})
	return h
}

func (h *historyRig) wakeForAdmission(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	local, err := h.w.readLocalTaskIssueFacts(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	waits := snapshot.Open && snapshot.Admission.Eligible || snapshot.Status == "todo" && (snapshot.Labeled || snapshot.Parent != nil)
	if local.stoppedBy == "" && !local.admitted && waits {
		h.w.wakeIssueReconcile(snapshot.Issue)
	}
	return nil
}

func (h *historyRig) store(step rootStep) intake.IssueHint {
	h.t.Helper()
	kind, actor := "issue.updated", gcPerson
	if step.session != "" {
		actor = dispatch.Actor{Kind: "session", ID: step.session}
	}
	if step.stopFrom != "" {
		return h.board.store(xpRoot, intake.StopReachedEventType, actor, map[string]any{"by": step.stopFrom, "by_seq": h.board.revision(xpRoot), "cause": "backlog"})
	}
	if step.fails {
		return h.board.store(xpRoot, "result.recorded", actor, map[string]any{"issue": xpRoot, "check_issue": xpRoot,
			"result_id": fmt.Sprintf("3ab0fc1f-926a-4b93-a902-%012d", h.board.revision(xpRoot)), "check_block_id": "default-doc", "verdict": "fail",
			"commit_sha": "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"})
	}
	if step.asked {
		recordOwnWriteIn(h.t, h.pool, record.OwnWriteAsker{Issue: xpRoot, ReadingSeq: h.board.revision(xpRoot), Status: step.status,
			Requester: record.RequesterPerson, Person: gcPerson.ID, Operation: fmt.Sprintf("asked-at-%d", h.board.revision(xpRoot))})
	}
	var changed []string
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo}
	if step.role != "" {
		payload["status_role"] = step.role
	}
	if step.edits {
		h.parent, changed = h.edit.after, append(changed, h.edit.field)
	}
	if step.unlabels {
		h.labeled = false
		payload["legion_label_change"] = "removed"
		changed = append(changed, "labels")
	}
	if step.labels {
		h.labeled = true
		payload["legion_label_change"] = "added"
		changed = append(changed, "labels")
	}
	if step.status != "" {
		changed = append(changed, "status")
		if h.status == record.DoneStatus {
			changed = append(changed, "closed_at")
			payload["closed_at"] = nil
		}
		h.status = step.status
	}
	if step.closes {
		kind = "issue.closed"
		payload["closed_at"] = time.Date(2026, 12, 27, 12, 0, int(h.board.revision(xpRoot))+1, 0, time.UTC)
		payload["close"] = map[string]any{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}
		if step.unverified {
			payload["close"] = map[string]any{"disposition": "ordinary", "request_id": nil}
		}
	}
	labels := []string{}
	if h.labeled {
		labels = append(labels, dispatch.LegionLabel)
	}
	payload["labels"], payload["status"], payload["changed"], payload["parent"] = labels, h.status, changed, nil
	if h.parent != "" {
		payload["parent"] = h.parent
	}
	h.board.mu.Lock()
	issue := h.board.issues[xpRoot]
	issue.parent, issue.status, issue.labeled = h.parent, h.status, h.labeled
	if step.edits {
		issue.taskParent = (issue.taskParent || h.edit.binds) && !h.edit.unbinds
	}
	h.board.mu.Unlock()
	hint := h.board.store(xpRoot, kind, actor, payload)
	hint.ParentChanged = slices.Contains(changed, "parent")
	hint.Lifecycle = kind == "issue.updated" && (step.unlabels || step.status == "backlog" || step.status == "todo")
	return hint
}

func (h *historyRig) settle() {
	h.t.Helper()
	for range 4 {
		(&gcRig{t: h.t, queue: h.queue}).settle()
		switch {
		case h.w.owesIssueReconcile():
			h.w.reconcileOwed(h.t.Context())
		case h.queue.owesRetry():
			h.queue.retry(h.t.Context())
		default:
			return
		}
	}
	(&gcRig{t: h.t, queue: h.queue}).settle()
}

func (h *historyRig) deliver(hints ...intake.IssueHint) {
	h.t.Helper()
	h.owed = append(h.owed, hints...)
	for range 3 {
		var again []intake.IssueHint
		h.failing = nil
		for _, hint := range h.owed {
			done := make(chan error, 1)
			if !h.queue.offer(h.t.Context(), hint, func(err error) { done <- err }) {
				h.t.Fatalf("the issue worker refused event %d of %s", hint.Event, xpRoot)
			}
			if err := <-done; err != nil {
				again, h.failing = append(again, hint), append(h.failing, fmt.Sprintf("event %d: %v", hint.Revision, err))
			}
			h.settle()
		}
		if h.owed = again; len(again) == 0 {
			return
		}
	}
}

func (h *historyRig) list(boot bool) {
	h.t.Helper()
	h.readListing(boot)
	h.settle()
}

func (h *historyRig) readListing(boot bool) {
	h.t.Helper()
	rows, err := h.board.ListIssues(h.t.Context(), "LEGION", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	owe := h.w.wakeIssueReconcile
	if boot {
		owe = nil
	}
	if err := h.w.reconcileReadTaskAdmission(h.t.Context(), rows, nil, boot, owe); err != nil {
		h.broken = append(h.broken, fmt.Sprintf("listing: %v", err))
	}
	if boot {
		h.catchUp()
	}
}

func (h *historyRig) catchUp() {
	h.t.Helper()
	err := h.w.catchUpAwaiting(h.t.Context())
	if dispatch.Unreachable(err) {
		err = h.w.catchUpAwaiting(h.t.Context())
	}
	if err != nil {
		h.broken = append(h.broken, fmt.Sprintf("catch-up: %v", err))
	}
}

func (h *historyRig) restart() {
	h.t.Helper()
	h.restartOn(h.served)
}

func (h *historyRig) restartOn(client dispatch.TaskIssueClient) {
	h.t.Helper()
	queue, err := newTaskIssueQueue(h.w, client, h.wakeForAdmission)
	if err != nil {
		h.t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = h.w.life, h.w.handlers
	h.w.taskIssues, h.queue = queue, queue
	h.w.caughtUp = nil
	h.list(true)
	if h.labeled && (h.status == "todo" || h.status == "in_progress") {
		h.deliver(intake.IssueHint{Issue: xpRoot, Revision: h.board.revision(xpRoot), Reload: true})
	}
}

func (h *historyRig) admit() {
	h.t.Helper()
	h.passAdmission()
	h.settle()
}

func (h *historyRig) passAdmission() {
	h.t.Helper()
	h.passes++
	if _, err := h.w.applyOwedAdmissionPass(h.t.Context(), fmt.Sprintf("history-%d", h.passes), intake.OwedPass{Since: time.Now()}); err != nil {
		h.broken = append(h.broken, fmt.Sprintf("admission: %v", err))
	}
	drainFixtureRank(h.t, h.pool, h.w.admission, h.served, h.w.handlers...)
}

type rootEnd struct {
	Ends, Tree, Phase, Status, DispatchStatus, StoppedBy string
	Generation                                           uint64
	ReadmittedSeq, StopSeq, Cursor                       int64
	ClosedOnChecks, Lingers, Slotted                     bool
	Kept, Carried                                        int
	Start, Failing                                       string
}

func (h *historyRig) end() rootEnd {
	h.t.Helper()
	end := h.readEnd()
	if end.Ends == "runs" && end.Start != firstRun && end.Start != "starts" {
		h.settle()
		h.admit()
		end = h.readEnd()
	}
	return end
}

func (h *historyRig) readEnd() rootEnd {
	h.t.Helper()
	got := h.issue()
	end := rootEnd{Tree: got.Tree, Phase: string(got.Phase), Status: got.Status, DispatchStatus: got.DispatchStatus, StoppedBy: got.StoppedBy,
		Generation: got.Generation, ReadmittedSeq: got.ReadmittedSeq, StopSeq: got.StopSeq, Cursor: got.LastDispatchSeq,
		ClosedOnChecks: got.ClosedOnChecksAt != nil, Lingers: got.Lingers(), Slotted: h.slotted() || h.reserved(), Failing: strings.Join(append(h.failing, h.broken...), "; ")}
	if err := h.pool.QueryRow(h.t.Context(), `select count(*), count(*) filter (where carried_by = $2) from defects where issue = $1 and kind = 'check'`,
		xpRoot, got.Generation).Scan(&end.Kept, &end.Carried); err != nil {
		h.t.Fatal(err)
	}
	switch {
	case record.InWorkflow(got) && end.Slotted && got.StoppedBy == "":
		end.Ends, end.Start = "runs", h.start(got)
	case !end.Slotted && (!record.InWorkflow(got) || got.Phase == phase.Admitted && got.StoppedBy != ""):
		end.Ends = "stopped"
	default:
		end.Ends = "between"
	}
	return end
}

const firstRun = "its first run"

func (h *historyRig) start(root record.Issue) string {
	if root.Readmitted() == nil {
		return firstRun
	}
	if err := h.startReadmittedArchitect(root.Generation - 1); err != nil {
		return err.Error()
	}
	return "starts"
}

var readOrders = map[string]func(*historyRig, []rootStep){
	"in order": func(h *historyRig, steps []rootStep) {
		for _, step := range steps {
			h.deliver(h.store(step))
		}
	},
	"late": func(h *historyRig, steps []rootStep) { h.deliver(h.storeAll(steps)...) },
	"late, the newest first": func(h *historyRig, steps []rootStep) {
		hints := h.storeAll(steps)
		slices.Reverse(hints)
		h.deliver(hints...)
	},
	"late, after a listing": func(h *historyRig, steps []rootStep) {
		hints := h.storeAll(steps)
		h.list(false)
		h.deliver(hints...)
	},
	"late, after a listing and an admission pass": func(h *historyRig, steps []rootStep) {
		hints := h.storeAll(steps)
		h.list(false)
		h.admit()
		h.deliver(hints...)
	},
	"late, after a restart": func(h *historyRig, steps []rootStep) {
		hints := h.storeAll(steps)
		h.restart()
		h.deliver(hints...)
	},
	"in order, each todo lost": func(h *historyRig, steps []rootStep) {
		for _, step := range steps {
			if hint := h.store(step); step.status != "todo" {
				h.deliver(hint)
				h.admit()
			}
		}
	},
	"by a listing after each step": func(h *historyRig, steps []rootStep) {
		for _, step := range steps {
			h.store(step)
			h.listsUntilSettled()
		}
	},
	"only by listings": func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		h.listsUntilSettled()
	},
}

func (h *historyRig) listsUntilSettled() {
	h.t.Helper()
	for before := h.end(); ; {
		h.list(false)
		h.admit()
		h.deliver()
		after := h.end()
		if after == before {
			return
		}
		if h.rounds++; h.rounds > 12 {
			h.t.Fatalf("listings of an unchanged Dispatch do not settle: %+v, then %+v", before, after)
		}
		before = after
	}
}

func (h *historyRig) storeAll(steps []rootStep) []intake.IssueHint {
	hints := make([]intake.IssueHint, 0, len(steps))
	for _, step := range steps {
		hints = append(hints, h.store(step))
	}
	return hints
}

func endOfHistory(t *testing.T, edit rootEdit, history rootHistory, order string) rootEnd {
	t.Helper()
	return newHistoryRig(t, edit).endOf(history, order)
}

func endOfHistoryOnTheLog(t *testing.T, edit rootEdit, history rootHistory, order string) rootEnd {
	t.Helper()
	h := newHistoryRig(t, edit)
	h.served.omitLifecycle = true
	return h.endOf(history, order)
}

func (h *historyRig) endOf(history rootHistory, order string) rootEnd {
	h.t.Helper()
	for _, step := range history.steps[:history.known] {
		h.deliver(h.store(step))
		if !history.waits {
			h.admit()
		}
	}
	readOrders[order](h, history.steps[history.known:])
	h.list(false)
	h.admit()
	h.deliver()
	h.admit()
	return h.end()
}
