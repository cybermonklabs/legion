package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const lineHolder = "LEGION-543"

func waitsForItsFirstStart(t *testing.T, edit rootEdit) *historyRig {
	t.Helper()
	h := historyRigOf(t, edit, xpShape{unrecorded: true})
	putOutboxIssue(h.t, h.pool, record.NewStore(), record.Issue{Key: lineHolder, Tree: lineHolder, Project: "LEGION", Title: lineHolder, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	h.exec(`insert into slots (issue, index, admitted_at) values ($1, 0, now())`, lineHolder)
	if err := store.Transact(pg.InClass(h.t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", lineHolder) }); err != nil {
		h.t.Fatal(err)
	}
	h.board.put(lineHolder, "in_progress", "", true)
	h.deliver(h.store(todoRoot))
	h.list(false)
	if got := h.issue(); got.Phase != phase.Admitted || got.Generation != 1 || h.slotted() || h.reserved() {
		h.t.Fatalf("premise: %s does not wait for its first start: phase %s, own state %s, generation %d, slot %v, reservation %v", xpRoot, got.Phase, got.OwnState, got.Generation, h.slotted(), h.reserved())
	}
	return h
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
	haltRoot := rootStep{halts: true}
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
				want := end("in order", haltRoot, editRoot)
				if want.StoppedBy != xpStopped || want.Slotted {
					t.Errorf("with the stop delivered before the listing the root ends at\n%+v\nwant it held by %s with no slot", want, xpStopped)
				}
				if got := end("late, after a listing", haltRoot, editRoot); got != want {
					t.Errorf("with the listing first the root ends at\n%+v\nwant, as with the stop first,\n%+v", got, want)
				}
				h := waits(t, edit)
				h.storeAll([]rootStep{haltRoot, editRoot})
				h.lineMovesOn()
				h.list(false)
				h.admit()
				if got := h.end(); got.Slotted {
					t.Errorf("with a free slot a listing before the stop notice leaves the root at\n%+v\nwant it to start nothing", got)
				}
				if got := end("late, after a listing", haltRoot, editRoot, todoRoot); got.Ends != "runs" {
					t.Errorf("after a person's later todo the root ends at\n%+v\nwant it to run", got)
				}
			})
		}
	}
}
