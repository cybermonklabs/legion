package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

const beneathRoot = "LEGION-561"

func (h *historyRig) asTree() *gcRig {
	return &gcRig{t: h.t, pool: h.pool, records: h.w.records, board: h.board.gcBoard, queue: h.queue, engine: h.engine, by: xpRoot}
}

// logBeneath gives the issue beneath the root a log that starts with its creation. The rig puts an
// issue in place at its first event without that event.
func (r *gcRig) logBeneath() {
	r.t.Helper()
	r.board.mu.Lock()
	r.board.issues[beneathRoot].seq = 0
	r.board.mu.Unlock()
	r.board.store(beneathRoot, "issue.created", gcPerson, map[string]any{"key": beneathRoot, "title": beneathRoot, "status": "in_progress", "rank": "Y9",
		"labels": r.board.labelsOf(beneathRoot), "resolved_repo": gcRepo, "parent": xpRoot})
}

func (r *gcRig) moveBeneath(status string) intake.IssueHint {
	r.t.Helper()
	r.board.setStatus(beneathRoot, status)
	kind := "issue.updated"
	payload := map[string]any{"key": beneathRoot, "title": beneathRoot, "status": status, "rank": "Y9",
		"labels": r.board.labelsOf(beneathRoot), "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": xpRoot}
	if status == record.DoneStatus {
		kind = "issue.closed"
		payload["closed_at"] = time.Date(2026, 12, 27, 12, 0, int(r.board.revision(beneathRoot))+1, 0, time.UTC)
		payload["close"] = map[string]any{"disposition": "ordinary", "request_id": nil}
	}
	return r.board.store(beneathRoot, kind, gcPerson, payload)
}

func TestAListedTodoOfARootLeavesAnIssueBeneathItAtItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		root          rootEdit
		open          bool
		cause         string
		before, after []rootStep
	}{
		{name: "a missed park", root: renameOfAFreeRoot, before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed park, which told the issue beneath it", root: renameOfAFreeRoot, open: true, cause: "backlog", before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed park of a root with a parent", root: renameOfALinkedRoot, before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed removal of its label", root: renameOfAFreeRoot, before: []rootStep{unlabelled}, after: []rootStep{relabelled, todoRoot}},
		{name: "a missed removal of its label, which told the issue beneath it", root: renameOfAFreeRoot, open: true, cause: "label_removed",
			before: []rootStep{unlabelled}, after: []rootStep{relabelled, todoRoot}},
		{name: "a missed park, verified close and todo of a root with a parent", root: renameOfALinkedRoot, before: []rootStep{parkRoot, provenClose, todoRoot}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, row.root)
			r := h.asTree()
			r.runningRoot(beneathRoot, xpRoot, "Y9")
			if !row.open {
				r.read(r.moveBeneath(record.DoneStatus))
			}
			h.storeAll(row.before)
			if row.open {
				r.notices(gcPerson, row.cause, h.board.revision(xpRoot), beneathRoot)
			}
			r.read(r.moveBeneath("todo"))
			r.requireStoppedBy("premise: at its own todo", beneathRoot, "")
			h.storeAll(row.after)
			h.list(false)
			r.requireStoppedBy("after the listing that shows its parent at todo", beneathRoot, "")
			if got := h.issue(); got.StoppedBy != "" || got.Generation != 1 {
				t.Errorf("%s stands stopped by %q in generation %d; want it to go on in its first run", xpRoot, got.StoppedBy, got.Generation)
			}
		})
	}
}

func TestAListedTodoThatReadmitsARootLeavesAnIssueBeneathItAtItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name, cause   string
		before, after []rootStep
	}{
		{name: "a missed park", cause: "backlog", before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed removal of its label", cause: "label_removed", before: []rootStep{unlabelled}, after: []rootStep{relabelled, todoRoot}},
	} {
		for _, place := range []struct {
			name           string
			edit           rootEdit
			closed, member bool
		}{
			{name: "a root at its check", edit: renameOfAFreeRoot},
			{name: "a root at its check with an issue in its tree", edit: renameOfAFreeRoot, member: true},
			{name: "a linked root at its check", edit: renameOfALinkedRoot},
			{name: "a linked root at its check with an issue in its tree", edit: renameOfALinkedRoot, member: true},
			{name: "a closed root", edit: renameOfAFreeRoot, closed: true},
			{name: "a closed linked root", edit: renameOfALinkedRoot, closed: true},
		} {
			for _, listed := range []bool{false, true} {
				name := place.name + ", " + stop.name
				if listed {
					name += ", which only a listing shows beneath it too"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, place.edit)
					r := h.asTree()
					if place.closed {
						h.deliver(h.store(otherClose))
						h.store(todoRoot)
					} else {
						recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
					}
					if place.member {
						r.runningMember(beneathRoot, xpRoot, "Y9")
						r.handOver(beneathRoot)
					} else {
						r.runningRoot(beneathRoot, xpRoot, "Y9")
					}
					h.storeAll(stop.before)
					r.notices(gcPerson, stop.cause, h.board.revision(xpRoot), beneathRoot)
					own := r.moveBeneath("todo")
					if !listed {
						r.read(own)
						r.requireStoppedBy("premise: at its own todo", beneathRoot, "")
					}
					h.storeAll(stop.after)
					todo := h.board.revision(xpRoot)
					h.list(false)
					h.list(false)
					r.requireStoppedBy("after the listing that shows its parent at todo", beneathRoot, "")
					if got := h.issue(); got.Generation != 2 || got.StoppedBy != "" || got.ReadmittedSeq != todo {
						t.Errorf("%s stands as %+v; want a new run at its todo %d", xpRoot, got, todo)
					}
					h.deliver(h.store(editRoot))
					r.requireStoppedBy("after an edit of its parent", beneathRoot, "")
				})
			}
		}
	}
}

func TestAListedTodoOfARootStillTakesAMissedStop(t *testing.T) {
	t.Parallel()
	for _, alone := range []struct {
		name  string
		root  rootEdit
		steps []rootStep
	}{
		{name: "its own park where nothing stands beneath it", root: renameOfAFreeRoot, steps: []rootStep{parkRoot, todoRoot}},
		{name: "its own park and verified close under a parent where nothing stands beneath it", root: renameOfALinkedRoot, steps: []rootStep{parkRoot, provenClose, todoRoot}},
	} {
		t.Run(alone.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, alone.root)
			h.storeAll(alone.steps)
			h.list(false)
			if got := h.issue(); got.Generation != 2 || got.StoppedBy != "" {
				t.Errorf("%s stands as %+v; want a new run at its todo after the stop", xpRoot, got)
			}
		})
	}
	t.Run("a stop from above with an issue beneath it", func(t *testing.T) {
		t.Parallel()
		h := newHistoryRig(t, renameOfALinkedRoot)
		r := h.asTree()
		r.runningRoot(beneathRoot, xpRoot, "Y9")
		h.storeAll([]rootStep{stopFromAbove, sessionTodo})
		h.list(false)
		r.requireStoppedBy("after a session's todo that follows the stop from above", xpRoot, liveParent)
	})
}

func TestALaterTodoFreesAnIssueThatWasClosedWhenItsParentStopped(t *testing.T) {
	t.Parallel()
	for _, member := range []bool{false, true} {
		for _, restarts := range []bool{false, true} {
			name := "a tree of its own"
			if member {
				name = "in its parent's tree"
			}
			if restarts {
				name += ", its park and its todo read after a restart"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, renameOfAFreeRoot)
				h.served.omitLifecycle = false
				r := h.asTree()
				if member {
					r.runningMember(beneathRoot, xpRoot, "Y9")
					r.handOver(beneathRoot)
				} else {
					r.runningRoot(beneathRoot, xpRoot, "Y9")
				}
				r.logBeneath()
				r.read(r.moveBeneath(record.DoneStatus))
				park := h.store(parkRoot)
				r.read(r.moveBeneath("todo"))
				r.requireStoppedBy("premise: at its own todo", beneathRoot, "")
				h.deliver(park)
				seedCatchUp(t, h.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					_, err := records.MarkStopped(ctx, tx, []string{beneathRoot}, xpRoot)
					return err
				})
				if got := readIssue(t, h.pool, beneathRoot); got.StoppedBy != xpRoot || got.StopSeq != 0 {
					t.Fatalf("premise: %s stands stopped by %q at %d; want it stopped by %s at no event of its own",
						beneathRoot, got.StoppedBy, got.StopSeq, xpRoot)
				}
				ownPark := r.moveBeneath("backlog")
				if !restarts {
					r.read(ownPark)
					r.requireStoppedBy("after its own park", beneathRoot, xpRoot)
				}
				ownTodo := r.moveBeneath("todo")
				if restarts {
					h.restart()
					r.queue = h.queue
					r.settle()
				} else {
					r.read(ownTodo)
				}
				r.requireStoppedBy("after its own park and a new todo", beneathRoot, "")
			})
		}
	}
}
