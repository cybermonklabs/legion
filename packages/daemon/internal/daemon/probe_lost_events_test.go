package daemon

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var lostOrders = map[string]func(*historyRig, []rootStep){
	"lost, two listings": func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		h.list(false)
		h.admit()
	},
	"lost, a restart": func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		h.restart()
		h.admit()
	},
	"lost, a later rename arrives": func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		field := h.edit
		h.edit = rootEdit{field: "title", after: h.parent}
		rename := h.store(rootStep{edits: true})
		h.edit = field
		h.deliver(rename)
	},
	"lost, a listing, a later rename arrives": func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		h.list(false)
		h.admit()
		field := h.edit
		h.edit = rootEdit{field: "title", after: h.parent}
		rename := h.store(rootStep{edits: true})
		h.edit = field
		h.deliver(rename)
	},
}

func TestProbeLostEvents(t *testing.T) {
	t.Parallel()
	edits := append([]rootEdit{renameOfAFreeRoot, linkUnderALiveTree, unlink}, probeEdits...)
	for _, history := range rootHistories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			for order, read := range lostOrders {
				for _, edit := range edits {
					t.Run(edit.name+", "+order, func(t *testing.T) {
						h := newHistoryRig(t, edit)
						for _, step := range history.steps[:history.known] {
							h.deliver(h.store(step))
							if !history.waits {
								h.admit()
							}
						}
						read(h, history.steps[history.known:])
						h.list(false)
						h.admit()
						h.list(false)
						h.admit()
						got := h.end()
						mark := "ok"
						if history.ends != "" && got.Ends != history.ends {
							mark = "WRONG"
						} else if got.Failing != "" {
							mark = "FAILING"
						}
						fmt.Fprintf(os.Stdout, "LPROBE|%s|%s|%s|%s|want=%s|%+v\n", mark, edit.name, order, history.name, history.ends, got)
					})
				}
			}
		})
	}
}

func TestProbeATreeBeneathAnUnrecordedChildOfARootThatLostItsLabel(t *testing.T) {
	t.Parallel()
	const middle, beneath = "LEGION-569", "LEGION-570"
	unlabelled := rootStep{unlabels: true}
	for name, steps := range map[string][]rootStep{"label": {unlabelled}, "label, backlog": {unlabelled, parkRoot}, "label, done": {unlabelled, otherClose}} {
		for _, listing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s listing=%t", name, listing), func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, renameOfAFreeRoot)
				above := middle
				putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: beneath, Tree: beneath, Parent: &above, Project: "LEGION", Title: beneath, Repo: gcRepo,
					DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
					Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
				gcClaim(t, h.pool, beneath, beneath)
				h.exec(`insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')`, beneath)
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", beneath) }); err != nil {
					t.Fatal(err)
				}
				h.board.put(middle, "in_progress", xpRoot, false)
				h.board.put(beneath, "in_progress", middle, true)
				tree := &gcRig{t: t, pool: h.pool, queue: h.queue}
				say := func(stage string) {
					y := *readIssue(t, h.pool, beneath)
					root := h.issue()
					fmt.Fprintf(os.Stdout, "TPROBE|%s|listing=%t|%s|beneath phase=%s stopped_by=%q runs=%d ends=%d|root phase=%s stopped_by=%q lingers=%t|broken=%q failing=%q\n", name, listing, stage,
						y.Phase, y.StoppedBy, tree.openFlowRuns(beneath), tree.sessionEnds(beneath, 0), root.Phase, root.StoppedBy, root.Lingers(), h.broken, h.failing)
				}
				if listing {
					h.storeAll(steps)
					h.list(false)
				} else {
					for _, step := range steps {
						h.deliver(h.store(step))
					}
				}
				say("after the read")
				h.list(false)
				h.admit()
				say("after a pass")
				h.deliver(h.board.store(beneath, intake.StopReachedEventType, gcPerson, map[string]any{"by": xpRoot, "by_seq": int64(2), "cause": "label_removed"}))
				h.admit()
				say("after its own notice")
			})
		}
	}
}
