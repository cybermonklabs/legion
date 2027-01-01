package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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

const lineHolder = "LEGION-543"

func waitsForItsFirstStart(t *testing.T, edit rootEdit) *historyRig {
	t.Helper()
	h := historyRigOf(t, edit, xpShape{unrecorded: true})
	h.fillsTheLine()
	h.deliver(h.store(todoRoot))
	h.list(false)
	if got := h.issue(); got.Phase != phase.Admitted || got.Generation != 1 || h.slotted() || h.reserved() {
		h.t.Fatalf("premise: %s does not wait for its first start: phase %s, own state %s, generation %d, slot %v, reservation %v", xpRoot, got.Phase, got.OwnState, got.Generation, h.slotted(), h.reserved())
	}
	return h
}

func (h *historyRig) fillsTheLine() {
	h.t.Helper()
	putOutboxIssue(h.t, h.pool, record.NewStore(), record.Issue{Key: lineHolder, Tree: lineHolder, Project: "LEGION", Title: lineHolder, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	h.exec(`insert into slots (issue, index, admitted_at) values ($1, 0, now())`, lineHolder)
	if err := store.Transact(pg.InClass(h.t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", lineHolder) }); err != nil {
		h.t.Fatal(err)
	}
	h.board.put(lineHolder, "in_progress", "", true)
}

func (h *historyRig) lineMovesOn() {
	h.t.Helper()
	if h.board.issues[lineHolder] == nil {
		return
	}
	h.board.setStatus(lineHolder, "backlog")
	h.deliver(h.board.store(lineHolder, "issue.updated", gcPerson, map[string]any{"key": lineHolder, "title": lineHolder, "status": "backlog", "rank": "A",
		"resolved_repo": gcRepo, "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}, "parent": nil}))
}

func (h *historyRig) reserved() bool {
	h.t.Helper()
	var held bool
	if err := h.pool.QueryRow(h.t.Context(), `select exists (select 1 from admission_slot_reservations where issue = $1)`, xpRoot).Scan(&held); err != nil {
		h.t.Fatal(err)
	}
	return held
}

func waitsAfterAPersonsTodo(t *testing.T, edit rootEdit) *historyRig {
	t.Helper()
	h := newHistoryRig(t, edit)
	h.deliver(h.store(parkRoot))
	h.deliver(h.store(todoRoot))
	return h
}

func TestAListingPassesNoUnreadStopOfAWaitingRoot(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]func(*testing.T, rootEdit) *historyRig{"a root that never started": waitsForItsFirstStart, "a root that a person's todo returned": waitsAfterAPersonsTodo} {
		for _, edit := range []rootEdit{
			renameOfAFreeRoot,
			{name: "a link under an issue Legion does not run", field: "parent", after: idleParent},
			{name: "a rename of a linked root", field: "title", before: idleParent, after: idleParent},
		} {
			t.Run(name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				end := func(order string, steps ...rootStep) rootEnd {
					h := waits(t, edit)
					readOrders[order](h, steps)
					h.lineMovesOn()
					h.list(false)
					h.admit()
					return h.end()
				}
				if got := end("late, after a listing", editRoot); got.Ends != "runs" {
					t.Errorf("with no stop the root ends at\n%+v\nwant it to run", got)
				}
				want := end("in order", stopFromAbove, editRoot)
				if want.StoppedBy != liveParent || want.Slotted {
					t.Errorf("with the stop delivered before the listing the root ends at\n%+v\nwant it held by %s with no slot", want, liveParent)
				}
				if got := end("late, after a listing", stopFromAbove, editRoot); got != want {
					t.Errorf("with the listing first the root ends at\n%+v\nwant, as with the stop first,\n%+v", got, want)
				}
				h := waits(t, edit)
				h.storeAll([]rootStep{stopFromAbove, editRoot})
				h.lineMovesOn()
				h.list(false)
				h.admit()
				if got := h.end(); got.Slotted {
					t.Errorf("with a free slot a listing before the stop notice leaves the root at\n%+v\nwant it to start nothing", got)
				}
				if got := end("late, after a listing", stopFromAbove, editRoot, todoRoot); got.Ends != "runs" {
					t.Errorf("after a person's later todo the root ends at\n%+v\nwant it to run", got)
				}
			})
		}
	}
}

func TestAListingReadsTheLogOnlyOfAWaitingRootAndOnceForEachChange(t *testing.T) {
	t.Parallel()
	stands := func(steps ...rootStep) func(*testing.T, rootEdit) *historyRig {
		return func(t *testing.T, edit rootEdit) *historyRig {
			h := newHistoryRig(t, edit)
			for _, step := range steps {
				h.deliver(h.store(step))
			}
			return h
		}
	}
	for name, tc := range map[string]struct {
		stands       func(*testing.T, rootEdit) *historyRig
		first, again int64
	}{
		"a root that never started": {waitsForItsFirstStart, 1, 0},
		"a root that a person's todo returned": {func(t *testing.T, edit rootEdit) *historyRig {
			h := stands(parkRoot)(t, edit)
			h.list(false)
			h.admit()
			h.fillsTheLine()
			h.deliver(h.store(todoRoot))
			h.list(false)
			if got := h.issue(); got.Status != "todo" || got.ReadmittedSeq == 0 || h.slotted() || h.reserved() {
				t.Fatalf("premise: %s does not wait after a person's todo: %+v, slot %v, reservation %v", xpRoot, h.end(), h.slotted(), h.reserved())
			}
			return h
		}, 1, 0},
		"a running root": {stands(), 0, 0},
		"a running root that Dispatch shows at todo": {stands(todoRoot), 1, 0},
		"a root in the backlog":                      {stands(parkRoot), 1, 1},
		"a done root":                                {stands(provenClose), 0, 0},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, {name: "a rename of a linked root", field: "title", before: idleParent, after: idleParent}} {
			t.Run(name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				h := tc.stands(t, edit)
				listing := func() int64 {
					before := h.served.reads.Load()
					h.list(false)
					return h.served.reads.Load() - before
				}
				listing()
				h.store(editRoot)
				if got := listing(); got != tc.first {
					t.Errorf("the first listing after a change reads the root's event log %d times, want %d; root %+v", got, tc.first, h.end())
				}
				if got := listing(); got != tc.again {
					t.Errorf("a second listing with nothing changed reads the root's event log %d times, want %d; root %+v", got, tc.again, h.end())
				}
			})
		}
	}
}

func TestAStopTheWorkerMissedBeforeADeliveredCloseHoldsTheRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		missed    []rootStep
		closed    rootStep
		stoppedBy string
	}{
		{"a park", []rootStep{parkRoot}, otherClose, xpRoot},
		{"a park before a verified close", []rootStep{parkRoot}, provenClose, xpRoot},
		{"the label removed and set again", []rootStep{unlabelled, relabelled}, otherClose, xpRoot},
		{"a stop from above", []rootStep{stopFromAbove}, otherClose, liveParent},
		{"a park and a person's todo", []rootStep{parkRoot, todoRoot}, otherClose, ""},
		{"a park, a person's todo and a park", []rootStep{parkRoot, todoRoot, parkRoot}, otherClose, xpRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			h.deliver(h.store(editRoot))
			h.storeAll(tc.missed)
			h.deliver(h.store(tc.closed))
			h.admit()
			if got := readIssue(t, h.pool, xpRoot); got.StoppedBy != tc.stoppedBy || got.Status != record.DoneStatus {
				t.Fatalf("after its close the root is %q, held by %q; want it done and held by %q", got.Status, got.StoppedBy, tc.stoppedBy)
			}
			h.store(sessionTodo)
			h.list(false)
			h.admit()
			want := "stopped"
			if tc.stoppedBy == "" {
				want = "runs"
			}
			if got := h.end(); got.Ends != want {
				t.Fatalf("a session's todo after the close leaves the root at %+v, want the end %q", got, want)
			}
			h.deliver(h.store(todoRoot))
			h.admit()
			if got := h.end(); got.Ends != "runs" || got.StoppedBy != "" {
				t.Errorf("a person's todo leaves the root at %+v, want it running", got)
			}
		})
	}
}

func TestADeliveredClosePastAGapInTheLogEndsTheRoot(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, renameOfAFreeRoot)
	h.deliver(h.store(editRoot))
	lost := h.store(editRoot)
	h.store(editRoot)
	h.board.mu.Lock()
	delete(h.board.events, gcEventKey{issue: xpRoot, id: lost.Event})
	h.board.mu.Unlock()
	h.deliver(h.store(otherClose))
	if got := h.issue(); got.Phase != phase.Done || got.Status != record.DoneStatus || len(h.failing) != 0 {
		t.Errorf("the closed root is at phase %s, status %s, with failing events %q", got.Phase, got.Status, h.failing)
	}
}

func TestListingsReadTheLogOfAQueueOnceForEachNewerRevision(t *testing.T) {
	t.Parallel()
	h := waitsForItsFirstStart(t, renameOfAFreeRoot)
	queue := []string{"LEGION-544", "LEGION-545", "LEGION-546"}
	for _, key := range queue {
		h.board.put(key, "todo", "", true)
		h.deliver(h.board.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": "todo", "rank": "Z",
			"resolved_repo": gcRepo, "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}, "parent": nil}))
	}
	reads := func() int64 {
		before := h.served.reads.Load()
		h.list(false)
		return h.served.reads.Load() - before
	}
	reads()
	for _, key := range append(queue, xpRoot) {
		if got := readIssue(t, h.pool, key); got == nil || got.Phase != phase.Admitted || got.StoppedBy != "" {
			t.Fatalf("premise: %s does not wait in the queue: %+v", key, got)
		}
	}
	before := reads()
	edited := h.store(editRoot)
	if first, again := reads(), reads(); before != 0 || first != 1 || again != 0 || h.issue().LastDispatchSeq != edited.Revision {
		t.Errorf("with four roots in the queue, listings before and after a newer revision of one, and once more, read the log %d, %d and %d times and leave it at revision %d; want 0, 1 and 0 reads and revision %d",
			before, first, again, h.issue().LastDispatchSeq, edited.Revision)
	}
}

func (h *historyRig) storeLiveParent(kind, status string, labeled bool, more map[string]any) intake.IssueHint {
	h.t.Helper()
	h.board.mu.Lock()
	h.board.issues[liveParent].status, h.board.issues[liveParent].labeled = status, labeled
	h.board.mu.Unlock()
	payload := map[string]any{"key": liveParent, "title": liveParent, "status": status, "rank": "A", "resolved_repo": gcRepo, "labels": []string{}, "parent": nil}
	if labeled {
		payload["labels"] = []string{dispatch.LegionLabel}
	}
	maps.Copy(payload, more)
	return h.board.store(liveParent, kind, gcPerson, payload)
}

func TestAQueuedRootStartsAloneWhereTheTreeOfItsNewParentLeftUnread(t *testing.T) {
	t.Parallel()
	runs := func(*historyRig) []intake.IssueHint { return nil }
	parents := map[string]struct {
		leaves func(*historyRig) []intake.IssueHint
		tree   string
	}{
		"runs on": {runs, liveParent},
		"is parked": {func(h *historyRig) []intake.IssueHint {
			return []intake.IssueHint{h.storeLiveParent("issue.updated", "backlog", true, map[string]any{"changed": []string{"status"}})}
		}, xpRoot},
		"is closed": {func(h *historyRig) []intake.IssueHint {
			return []intake.IssueHint{h.storeLiveParent("issue.closed", record.DoneStatus, true, map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
				"close": map[string]any{"disposition": "ordinary", "request_id": nil}})}
		}, xpRoot},
		"loses its label": {func(h *historyRig) []intake.IssueHint {
			return []intake.IssueHint{h.storeLiveParent("issue.updated", "in_progress", false, map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})}
		}, xpRoot},
	}
	orders := map[string]func(*historyRig, func(*historyRig) []intake.IssueHint){
		"its event is read after the link": func(h *historyRig, leaves func(*historyRig) []intake.IssueHint) {
			left := leaves(h)
			h.deliver(h.store(editRoot))
			h.admit()
			h.deliver(left...)
		},
		"its event is lost": func(h *historyRig, leaves func(*historyRig) []intake.IssueHint) {
			leaves(h)
			h.deliver(h.store(editRoot))
			h.admit()
		},
		"the daemon restarts before the link": func(h *historyRig, leaves func(*historyRig) []intake.IssueHint) {
			leaves(h)
			h.restart()
			h.deliver(h.store(editRoot))
			h.admit()
		},
	}
	for state, parent := range parents {
		for order, read := range orders {
			for _, before := range []string{"", xpParent} {
				t.Run(fmt.Sprintf("the new parent %s, %s, the old parent is %q", state, order, before), func(t *testing.T) {
					t.Parallel()
					h := waitsForItsFirstStart(t, rootEdit{name: "a link", field: "parent", before: before, after: liveParent})
					read(h, parent.leaves)
					h.exec(`delete from slots where issue = $1`, lineHolder)
					h.exec(`update issues set phase = 'done', status = 'done', dispatch_status = 'done' where key = $1`, lineHolder)
					h.board.setStatus(lineHolder, record.DoneStatus)
					for range 2 {
						h.list(false)
						h.admit()
						h.deliver()
					}
					got := h.issue()
					if got.Tree != parent.tree || got.StoppedBy != "" || intake.ParentKey(got.Parent) != liveParent || !h.slotted() && parent.tree == xpRoot || len(h.broken) != 0 {
						t.Errorf("the root is in the tree of %s under %q, stopped by %q, with a slot %t, failed passes %q; want the tree of %s under %s, no stop, and a slot for a tree of its own",
							got.Tree, intake.ParentKey(got.Parent), got.StoppedBy, h.slotted(), h.broken, parent.tree, liveParent)
					}
				})
			}
		}
	}
}

func TestListingsReadTheStopNoticeOfAClosedRootOnceWhereNoTodoCanStartIt(t *testing.T) {
	t.Parallel()
	child := closedWriteChild()
	child.Tree, child.DispatchStatus, child.LastDispatchSeq = writeChild, record.DoneStatus, 3
	child.ReadmittedSeq, child.ReadmittedGeneration, child.HandedOver = 2, child.Generation, true
	r := newListedProofRig(t, []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, true),
		listedProofMove(4, listedProofPerson, "in_progress", true),
		listedProofNotice(5, 9),
		listedProofMove(6, listedProofPerson, "in_progress", true, "title"),
		listedProofMove(7, listedProofPerson, "todo", true),
	}, child, lingeringProofRoot())
	r.w.dispatch.(listedProofLog).issues = map[string]dispatch.Issue{writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot,
		Status: record.DoneStatus, Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 1}}
	notice := &countedIssueEventBoard{Client: r.w.dispatch, event: intake.IssueHint{Issue: writeChild, Event: 1005}}
	r.w.dispatch = notice
	for range 3 {
		r.listingShows(6, "in_progress", true)
	}
	if got := r.child(); notice.reads != 1 || got.Phase != phase.Done || got.StoppedBy != "" {
		t.Fatalf("three listings read the notice of the closed root %d times and leave it at phase %s, stopped by %q; want it read once, phase done and no stop",
			notice.reads, got.Phase, got.StoppedBy)
	}
	for n := range 4 {
		r.listingShows(7, "todo", true)
		got := r.child()
		t.Logf("TRACE listing %d at 7: phase %s generation %d stopped by %q readmitted %d cursor %d slot %t reads %d", n+1, got.Phase, got.Generation, got.StoppedBy, got.ReadmittedSeq, got.LastDispatchSeq, slotHeld(t, r.w.pool, writeChild), notice.reads)
	}
	if got := r.child(); got.StoppedBy != "" || got.Generation != child.Generation+1 || !slotHeld(t, r.w.pool, writeChild) {
		t.Fatalf("a person's later todo leaves the root stopped by %q at generation %d with its slot %t; want it started once more",
			got.StoppedBy, got.Generation, slotHeld(t, r.w.pool, writeChild))
	}
}
