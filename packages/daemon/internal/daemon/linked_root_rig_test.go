package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	session          string
	asked            bool
	closes, fails    bool
	unverified       bool
}

var (
	editRoot      = rootStep{edits: true}
	parkRoot      = rootStep{status: "backlog"}
	todoRoot      = rootStep{status: "todo"}
	verifiedClose = rootStep{status: record.DoneStatus, closes: true, session: dispatch.DaemonSession(xpRoot)}
	failedCheck   = rootStep{fails: true}
	otherClose    = rootStep{status: record.DoneStatus, closes: true, unverified: true}
	begunBySome   = rootStep{status: "in_progress", session: "ses_other"}
	askedTodo     = rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot), asked: true}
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

	endsOncePassed string
}

func (h rootHistory) endsIn(order string) string {
	if h.endsOncePassed != "" && (order == "only by listings" || order == "late, after a listing and an admission pass") {
		return h.endsOncePassed
	}
	return h.ends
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
	{name: "park, edit, a session's todo", steps: []rootStep{parkRoot, editRoot, {status: "todo", session: "ses_other"}}, ends: "stopped", endsOncePassed: "runs"},
	{name: "label removed, edit", steps: []rootStep{{unlabels: true}, editRoot}, ends: "stopped"},
	{name: "close, edit", steps: []rootStep{verifiedClose, editRoot}, ends: "stopped"},
	{name: "close, edit, todo", steps: []rootStep{verifiedClose, editRoot, todoRoot}, ends: "runs"},
	{name: "close, todo, edit", steps: []rootStep{verifiedClose, todoRoot, editRoot}, ends: "runs"},
	{name: "close, failed check, edit, todo", steps: []rootStep{verifiedClose, failedCheck, editRoot, todoRoot}, ends: "runs", kept: 1},
	{name: "known close, edit, todo", known: 1, steps: []rootStep{verifiedClose, editRoot, todoRoot}, ends: "runs"},
	{name: "known close, todo, edit", known: 1, steps: []rootStep{verifiedClose, todoRoot, editRoot}, ends: "runs"},
	{name: "close, todo, edit and park in one event", steps: []rootStep{verifiedClose, todoRoot, parkRoot.withEdit()}, ends: "stopped"},
	{name: "close, park, edit", steps: []rootStep{verifiedClose, parkRoot, editRoot}, ends: "stopped"},
	{name: "close, park, edit, todo", steps: []rootStep{verifiedClose, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "close, a person's in_progress, edit and park in one event", steps: []rootStep{verifiedClose, {status: "in_progress"}, parkRoot.withEdit()}, ends: "stopped"},
	{name: "close, a person's in_progress, park, edit, todo", steps: []rootStep{verifiedClose, {status: "in_progress"}, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "close, a session's in_progress, edit, park", steps: []rootStep{verifiedClose, begunBySome, editRoot, parkRoot}, ends: "stopped"},
	{name: "a waiting root, edit", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, editRoot}, ends: "runs"},
	{name: "a waiting root, edit, park", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, editRoot, parkRoot}, ends: "stopped"},
	{name: "a waiting root, edit and park in one event", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, parkRoot.withEdit()}, ends: "stopped"},
	{name: "a waiting root, park, edit, todo", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, parkRoot, editRoot, todoRoot}, ends: "runs"},
	{name: "park, edit, the todo a person asked the daemon for", steps: []rootStep{parkRoot, editRoot, askedTodo}, ends: "runs"},
	{name: "park, the todo a person asked the daemon for, edit", steps: []rootStep{parkRoot, askedTodo, editRoot}, ends: "runs"},
	{name: "known park, the todo a person asked the daemon for, edit", known: 1, steps: []rootStep{parkRoot, askedTodo, editRoot}, ends: "runs"},
	{name: "known park, the todo a person asked the daemon for, edit, park", known: 1, steps: []rootStep{parkRoot, askedTodo, editRoot, parkRoot}, ends: "stopped"},
	{name: "known park, the todo a person asked the daemon for, edit, park, todo", known: 1, steps: []rootStep{parkRoot, askedTodo, editRoot, parkRoot, todoRoot}, ends: "runs"},
	{name: "close, todo, close, edit, todo", steps: []rootStep{verifiedClose, todoRoot, verifiedClose, editRoot, todoRoot}, ends: "runs"},
	{name: "known close, todo, close, edit, todo", known: 1, steps: []rootStep{verifiedClose, todoRoot, verifiedClose, editRoot, todoRoot}, ends: "runs"},
	{name: "known close, todo, close, edit, park", known: 1, steps: []rootStep{verifiedClose, todoRoot, verifiedClose, editRoot, parkRoot}, ends: "stopped"},
	{name: "close, todo, close, edit, park", steps: []rootStep{verifiedClose, todoRoot, verifiedClose, editRoot, parkRoot}, ends: "stopped"},
	{name: "close, a person's in_progress, edit", steps: []rootStep{verifiedClose, {status: "in_progress"}, editRoot}},
	{name: "known close, a person's in_progress, edit, park, todo", known: 1, steps: []rootStep{verifiedClose, {status: "in_progress"}, editRoot, parkRoot, todoRoot}, ends: "runs"},
	{name: "label removed, edit, label and todo", steps: []rootStep{{unlabels: true}, editRoot, {labels: true}, parkRoot, todoRoot}, ends: "runs"},
	{name: "park, todo, label removed, edit, label", steps: []rootStep{parkRoot, todoRoot, {unlabels: true}, editRoot, {labels: true}}, ends: "stopped", endsOncePassed: "runs"},
	{name: "park, todo, label removed, edit, label, park, todo",
		steps: []rootStep{parkRoot, todoRoot, {unlabels: true}, editRoot, {labels: true}, parkRoot, todoRoot}, ends: "runs"},
	{name: "close, a session's in_progress, edit, todo", steps: []rootStep{verifiedClose, begunBySome, editRoot, todoRoot}, ends: "runs"},
	{name: "close, a session's in_progress, edit, a session's todo", steps: []rootStep{verifiedClose, begunBySome, editRoot, {status: "todo", session: "ses_other"}}},
	{name: "close, a person's in_progress, todo, park, edit", steps: []rootStep{verifiedClose, {status: "in_progress"}, todoRoot, parkRoot, editRoot}, ends: "stopped"},
	{name: "close, failed check, a session's in_progress, edit, todo", steps: []rootStep{verifiedClose, failedCheck, begunBySome, editRoot, todoRoot}, ends: "runs", kept: 1},
	{name: "close, failed check, todo, close, failed check, edit, todo",
		steps: []rootStep{verifiedClose, failedCheck, todoRoot, verifiedClose, failedCheck, editRoot, todoRoot}, ends: "runs", kept: 2},
	{name: "known close, failed check, todo, close, failed check, edit, todo", known: 1,
		steps: []rootStep{verifiedClose, failedCheck, todoRoot, verifiedClose, failedCheck, editRoot, todoRoot}, ends: "runs", kept: 2},
	{name: "close, failed check, todo, close, failed check, edit, park",
		steps: []rootStep{verifiedClose, failedCheck, todoRoot, verifiedClose, failedCheck, editRoot, parkRoot}, ends: "stopped", kept: 2},
	{name: "close, todo, a person's close, edit, todo", steps: []rootStep{verifiedClose, todoRoot, otherClose, editRoot, todoRoot}, ends: "runs"},
	{name: "park, todo, edit, label removed", steps: []rootStep{parkRoot, todoRoot, editRoot, {unlabels: true}}, ends: "stopped"},
	{name: "known park, todo, edit, label removed", known: 1, steps: []rootStep{parkRoot, todoRoot, editRoot, {unlabels: true}}, ends: "stopped"},
	{name: "a waiting root, edit, label removed", known: 2, waits: true, steps: []rootStep{parkRoot, todoRoot, editRoot, {unlabels: true}}, ends: "stopped"},
	{name: "label removed, edit, todo", steps: []rootStep{{unlabels: true}, editRoot, todoRoot}, ends: "stopped"},
	{name: "label removed, edit, park", steps: []rootStep{{unlabels: true}, editRoot, parkRoot}, ends: "stopped"},
	{name: "label removed, edit, a person's close", steps: []rootStep{{unlabels: true}, editRoot, otherClose}, ends: "stopped"},
	{name: "a person's close, edit, todo", steps: []rootStep{otherClose, editRoot, todoRoot}, ends: "runs"},
}

type historyBoard struct {
	*xpBoard
	closes int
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
	h := &historyRig{xpRig: newXPRig(t, xpShape{}), edit: edit, parent: edit.before, status: "in_progress", labeled: true}
	h.exec(`update issues set parent = nullif($2, '') where key = $1`, xpRoot, edit.before)
	putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: liveParent, Tree: liveParent, Project: "LEGION", Title: liveParent, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	h.exec(`insert into slots (issue, index, admitted_at) values ($1, 1, now())`, liveParent)
	for _, tree := range []string{liveParent, xpRoot} {
		if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", tree) }); err != nil {
			t.Fatal(err)
		}
	}
	h.served = &historyBoard{xpBoard: h.board}
	h.w.dispatch, h.queue.client = h.served, h.served
	h.board.put(liveParent, "in_progress", "", true)
	h.board.put(idleParent, "in_progress", "", false)
	h.board.mu.Lock()
	h.board.issues[xpRoot].parent, h.board.issues[xpRoot].taskParent = edit.before, edit.bound
	h.board.mu.Unlock()
	return h
}

func (h *historyRig) store(step rootStep) intake.IssueHint {
	h.t.Helper()
	kind, actor := "issue.updated", gcPerson
	if step.session != "" {
		actor = dispatch.Actor{Kind: "session", ID: step.session}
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
	for range 3 {
		(&gcRig{t: h.t, queue: h.queue}).settle()
		if !h.queue.owesRetry() {
			return
		}
		h.queue.retry(h.t.Context())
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
	rows, err := h.board.ListIssues(h.t.Context(), "LEGION", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.w.reconcileTaskAdmission(h.t.Context(), rows, boot); err != nil {
		h.broken = append(h.broken, fmt.Sprintf("listing: %v", err))
	}
	h.settle()
}

func (h *historyRig) restart() {
	h.t.Helper()
	queue, err := newTaskIssueQueue(h.w, h.served, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		h.t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = h.w.life, h.w.handlers
	h.w.taskIssues, h.queue = queue, queue
	h.list(true)
	if h.labeled && (h.status == "todo" || h.status == "in_progress") {
		h.deliver(intake.IssueHint{Issue: xpRoot, Revision: h.board.revision(xpRoot), Reload: true})
	}
}

func (h *historyRig) admit() {
	h.t.Helper()
	h.passes++
	if _, err := h.w.applyOwedAdmissionPass(h.t.Context(), fmt.Sprintf("history-%d", h.passes), intake.OwedPass{Since: time.Now()}); err != nil {
		h.broken = append(h.broken, fmt.Sprintf("admission: %v", err))
	}
	drainFixtureRank(h.t, h.pool, h.w.admission, h.served, h.w.handlers...)
	h.settle()
}

type rootEnd struct {
	Ends, Tree, Phase, Status, DispatchStatus, StoppedBy string
	Generation                                           uint64
	ReadmittedSeq, StopSeq, Cursor                       int64
	ClosedOnChecks, Lingers, Slotted                     bool
	Kept, Carried                                        int
	Failing                                              string
}

func (h *historyRig) end() rootEnd {
	h.t.Helper()
	got := h.issue()
	end := rootEnd{Tree: got.Tree, Phase: string(got.Phase), Status: got.Status, DispatchStatus: got.DispatchStatus, StoppedBy: got.StoppedBy,
		Generation: got.Generation, ReadmittedSeq: got.ReadmittedSeq, StopSeq: got.StopSeq, Cursor: got.LastDispatchSeq,
		ClosedOnChecks: got.ClosedOnChecksAt != nil, Lingers: got.Lingers(), Slotted: h.slotted(), Failing: strings.Join(append(h.failing, h.broken...), "; ")}
	if err := h.pool.QueryRow(h.t.Context(), `select count(*), count(*) filter (where carried_by = $2) from defects where issue = $1 and kind = 'check'`,
		xpRoot, got.Generation).Scan(&end.Kept, &end.Carried); err != nil {
		h.t.Fatal(err)
	}
	switch {
	case record.InWorkflow(got) && end.Slotted && got.StoppedBy == "":
		end.Ends = "runs"
	case !end.Slotted && (!record.InWorkflow(got) || got.Phase == phase.Admitted && got.StoppedBy != ""):
		end.Ends = "stopped"
	default:
		end.Ends = "between"
	}
	return end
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
	h := newHistoryRig(t, edit)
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
