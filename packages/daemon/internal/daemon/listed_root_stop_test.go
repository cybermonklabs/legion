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
	const parked = "a root in the backlog"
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
		parked:        {stands(parkRoot), 1, 1},
		"a done root": {stands(provenClose), 0, 0},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, {name: "a rename of a linked root", field: "title", before: idleParent, after: idleParent}} {
			t.Run(name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				h := tc.stands(t, edit)
				first, again := tc.first, tc.again
				if name == parked && edit.before == "" && !h.served.omitLifecycle {
					first, again = 0, 0
				}
				listing := func() int64 {
					before := h.served.reads.Load()
					h.list(false)
					return h.served.reads.Load() - before
				}
				listing()
				h.store(editRoot)
				if got := listing(); got != first {
					t.Errorf("the first listing after a change reads the root's event log %d times, want %d; root %+v", got, first, h.end())
				}
				if got := listing(); got != again {
					t.Errorf("a second listing with nothing changed reads the root's event log %d times, want %d; root %+v", got, again, h.end())
				}
				if name == parked {
					if got := h.issue(); got.StoppedBy != xpRoot || got.Generation != 1 {
						t.Errorf("listing a rename left the parked root held by %q in generation %d", got.StoppedBy, got.Generation)
					}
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

func TestTheFirstLabelStartsAnIssueWhoseParentWasCancelledBeforeIt(t *testing.T) {
	t.Parallel()
	shows := map[string]func(*historyRig){
		"a listing": func(h *historyRig) { h.list(false); h.admit() },
		"a restart": func(h *historyRig) { h.restart() },
	}
	for cancelFrom, showsCancel := range shows {
		for _, labelFrom := range []string{"its event", "a listing", "a restart"} {
			for _, stoppedAgain := range []bool{false, true} {
				t.Run(fmt.Sprintf("the cancellation from %s, the label from %s, a stop after the label %t", cancelFrom, labelFrom, stoppedAgain), func(t *testing.T) {
					t.Parallel()
					h := historyRigOf(t, rootEdit{field: "title", before: liveParent, after: liveParent}, xpShape{unrecorded: true})
					h.labeled, h.status = false, "backlog"
					h.deliver(h.store(todoRoot))
					h.admit()
					if got := h.issue(); got.Tree != liveParent || got.HandedOver || got.StoppedBy != "" {
						t.Fatalf("premise: %s is in the tree of %s, with its label %t, stopped by %q; want it in the tree of %s without a label", xpRoot, got.Tree, got.HandedOver, got.StoppedBy, liveParent)
					}
					late := h.cancelLiveParent()
					showsCancel(h)
					label := h.store(relabelled)
					if showsLabel, listed := shows[labelFrom]; listed {
						showsLabel(h)
					} else {
						h.deliver(label)
					}
					want, tree := "runs", xpRoot
					if cancelFrom == "a restart" && labelFrom != "a listing" {
						want, tree = "stopped", liveParent
					}
					if stoppedAgain {
						late, want = append(late, h.storeStop(xpStopped, xpBySeq)), "stopped"
					}
					h.admit()
					h.deliver(late...)
					h.list(false)
					h.admit()
					if got := h.end(); got.Ends != want || got.Tree != tree || got.Failing != "" || want == "runs" && got.Start != firstRun && got.Start != "starts" {
						t.Errorf("the issue ends at\n%+v\nwant it in the tree of %s, %s", got, tree, want)
					}
				})
			}
		}
	}
}

func (h *historyRig) storeStop(by string, seq int64) intake.IssueHint {
	h.t.Helper()
	return h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": by, "by_seq": seq, "cause": "cancelled"})
}

func (h *historyRig) cancelLiveParent() []intake.IssueHint {
	h.t.Helper()
	cancel := h.storeLiveParent("issue.closed", record.DoneStatus, true, map[string]any{"changed": []string{"status", "closed_at"},
		"closed_at": time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC), "close": map[string]any{"disposition": "cancelled", "request_id": nil, "reason": "The work is not wanted."}})
	return []intake.IssueHint{cancel, h.storeStop(liveParent, cancel.Revision)}
}

func TestAListingOfAFirstLabelTakesTheStopsThatTheIssueMissed(t *testing.T) {
	t.Parallel()
	missed := map[string]struct {
		store        func(*historyRig) []intake.IssueHint
		waitsInATree bool
	}{
		"a person's in_progress, the label, todo, the parent is cancelled, an edit": {store: func(h *historyRig) []intake.IssueHint {
			hints := append(h.storeAll([]rootStep{begunByPerson, relabelled, todoRoot}), h.cancelLiveParent()...)
			return append(hints, h.store(editRoot))
		}},
		"the label, todo, the label goes and comes back": {waitsInATree: true, store: func(h *historyRig) []intake.IssueHint {
			return h.storeAll([]rootStep{relabelled, todoRoot, unlabelled, relabelled})
		}},
		"a stop from a live parent, the label": {store: func(h *historyRig) []intake.IssueHint {
			return h.storeAll([]rootStep{stopFromAbove, relabelled})
		}},
	}
	orders := map[string]struct {
		read  func(*historyRig, []intake.IssueHint)
		lists bool
	}{
		"its events in order":           {read: func(h *historyRig, hints []intake.IssueHint) { h.deliver(hints...) }},
		"a listing":                     {lists: true, read: func(h *historyRig, _ []intake.IssueHint) { h.list(false) }},
		"a restart":                     {read: func(h *historyRig, _ []intake.IssueHint) { h.restart() }},
		"a listing and its events late": {lists: true, read: func(h *historyRig, hints []intake.IssueHint) { h.list(false); h.admit(); h.deliver(hints...) }},
	}
	for name, history := range missed {
		for order, how := range orders {
			t.Run(name+", by "+order, func(t *testing.T) {
				t.Parallel()
				h := historyRigOf(t, rootEdit{field: "title", before: liveParent, after: liveParent}, xpShape{unrecorded: true})
				h.labeled, h.status = false, "backlog"
				h.deliver(h.store(todoRoot))
				h.admit()
				how.read(h, history.store(h))
				h.admit()
				h.list(false)
				h.admit()
				want := "stopped"
				if how.lists && history.waitsInATree {
					want = "between"
				}
				if got := h.end(); got.Ends != want || got.Slotted || got.Failing != "" {
					t.Errorf("the issue ends at\n%+v\nwant it %s with no slot", got, want)
				}
			})
		}
	}
}

func TestAListingReadsAStoppedRootAtMostOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		steps []rootStep
		reads int64
	}{
		"with its label":                          {steps: []rootStep{provenClose, todoRoot, stopFromAbove}, reads: 1},
		"without its label":                       {steps: []rootStep{provenClose, unlabelled, todoRoot, stopFromAbove}, reads: 1},
		"without its label, parked and set again": {steps: []rootStep{provenClose, unlabelled, todoRoot, stopFromAbove, parkRoot, todoRoot}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent})
			readOrders["in order"](h, tc.steps)
			for range 2 {
				h.admit()
				h.list(false)
			}
			before := h.served.workflows.Load()
			h.list(false)
			if reads, got := h.served.workflows.Load()-before, h.issue(); reads > tc.reads || record.InWorkflow(got) || h.slotted() || h.reserved() {
				t.Errorf("a listing with nothing new reads the root %d times and leaves it in phase %s with a slot %t; want at most %d reads, and the root stopped with no slot",
					reads, got.Phase, h.slotted() || h.reserved(), tc.reads)
			}
		})
	}
}

func TestAListingThatReopensARootAfterItsParentsStopReadsItOnce(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent})
	h.deliver(h.store(otherClose))
	h.admit()
	reopened := h.board.revision(xpRoot) + 4
	h.storeAll([]rootStep{todoRoot, stopFromAbove, begunBySome, todoRoot})
	closed := h.issue().Generation
	before := h.served.workflows.Load()
	h.readListing(false)
	reads := h.served.workflows.Load() - before
	h.settle()
	h.admit()
	if got := h.issue(); reads != 1 || got.ReadmittedSeq != reopened || got.Generation != closed+1 || got.StoppedBy != "" || !record.InWorkflow(got) || !h.slotted() {
		t.Errorf("the listing reads the root %d times, and the admission after it leaves the root in phase %s at generation %d, reopened at %d and stopped by %q, with a slot %t; want one read, and the root reopened once, at %d, with a slot and no stop",
			reads, got.Phase, got.Generation, got.ReadmittedSeq, got.StoppedBy, h.slotted(), reopened)
	}
}

func TestAListingOfAParkedParentAndItsQueuedRootLeavesTheRootStopped(t *testing.T) {
	t.Parallel()
	queued := map[string]struct {
		waits  func(*testing.T, rootEdit) *historyRig
		parent string
	}{
		"a root that never started":            {waitsForItsFirstStart, idleParent},
		"a root that a person's todo returned": {waitsAfterAPersonsTodo, liveParent},
	}
	for root, tc := range queued {
		for order, passes := range map[string]int{"the worker takes the stop first": 0, "the worker takes the stop after two admission passes": 2} {
			t.Run(root+", "+order, func(t *testing.T) {
				t.Parallel()
				h := tc.waits(t, rootEdit{field: "title", before: tc.parent, after: tc.parent})
				h.lineMovesOn()
				h.board.setStatus(tc.parent, "backlog")
				parked := h.board.store(tc.parent, "issue.updated", gcPerson, map[string]any{"key": tc.parent, "title": tc.parent, "status": "backlog", "rank": "A",
					"resolved_repo": gcRepo, "labels": h.board.labelsOf(tc.parent), "changed": []string{"status"}, "parent": nil})
				h.storeStop(tc.parent, parked.Revision)
				held := make(chan struct{})
				if passes > 0 {
					h.queue.beforeSnapshot = func(ctx context.Context, key string) {
						if key == xpRoot {
							select {
							case <-held:
							case <-ctx.Done():
							}
						}
					}
				}
				h.readListing(false)
				for range passes {
					h.passAdmission()
				}
				t.Logf("before the worker may go on the root holds a slot: %t", h.slotted() || h.reserved())
				close(held)
				h.settle()
				for range 2 {
					h.admit()
					h.list(false)
				}
				if got := h.end(); got.Ends != "stopped" || got.StoppedBy != tc.parent || got.Slotted || got.Failing != "" {
					t.Errorf("the root ends at\n%+v\nwant it stopped by %s with no slot", got, tc.parent)
				}
			})
		}
	}
}

func TestAnAutomaticCloseWaitsForTheArchitectOfAReopenedRootWithAParentToo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit   rootEdit
		member bool
		held   bool
	}{
		"a root with no parent":     {edit: renameOfAFreeRoot, held: true},
		"a linked root":             {edit: rootEdit{field: "title", before: liveParent, after: liveParent}, held: true},
		"a root that a task binds":  {edit: renameOfABoundRoot},
		"a child in another's tree": {edit: rootEdit{field: "title", before: liveParent, after: liveParent}, member: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, tc.edit)
			for _, step := range []rootStep{provenClose, todoRoot} {
				h.deliver(h.store(step))
				h.admit()
			}
			if got := h.issue(); got.Readmitted() == nil || !record.InWorkflow(got) {
				t.Fatalf("premise: a person's todo does not reopen the closed root: %+v", got)
			}
			if tc.member {
				h.exec(`update issues set tree = $2 where key = $1`, xpRoot, liveParent)
			}
			before := h.served.workflows.Load()
			held, again, err := h.w.readAutomaticCloseWait(t.Context(), dispatch.Issue{Key: xpRoot, LastSeq: h.board.revision(xpRoot)})
			if reads := h.served.workflows.Load() - before; err != nil || held != tc.held || again || tc.member && reads != 0 {
				t.Errorf("the close waits %t, is sent back %t, after %d reads of the workflow, error %v; want it to wait %t, never sent back, and no read for a child", held, again, reads, err, tc.held)
			}
		})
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
	r.listingShows(7, "todo", true)
	seedFixtureRank(t, r.w.pool, "CAPTURE", nil, []string{writeChild}, []string{writeChild})
	r.listingShows(7, "todo", true)
	if got := r.child(); got.StoppedBy != "" || got.Generation != child.Generation+1 || !slotHeld(t, r.w.pool, writeChild) {
		t.Fatalf("a person's later todo leaves the root stopped by %q at generation %d with its slot %t; want it started once more",
			got.StoppedBy, got.Generation, slotHeld(t, r.w.pool, writeChild))
	}
}
