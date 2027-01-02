package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestProbeAnOlderListingAfterTheLinkOfAWaitingRoot(t *testing.T) {
	t.Parallel()
	const holder = "LEGION-549"
	for _, lists := range []string{"read before the link", "read after the link", "no listing"} {
		for _, free := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, free slot %t", lists, free), func(t *testing.T) {
				t.Parallel()
				h := historyRigOf(t, rootEdit{name: "a link", field: "parent", before: "", after: liveParent}, xpShape{unrecorded: true})
				putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: holder, Tree: holder, Project: "LEGION", Title: holder, Repo: gcRepo,
					DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
					Rank: "A", LastDispatchSeq: 1, HandedOver: true})
				h.exec(`insert into slots (issue, index, admitted_at) values ($1, 0, now())`, holder)
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", holder) }); err != nil {
					t.Fatal(err)
				}
				h.board.put(holder, "in_progress", "", true)
				h.deliver(h.store(todoRoot))
				h.list(false)
				show := func(at string) {
					got := h.issue()
					t.Errorf("%s / free %t / %s: parent %q ancestry %v cursor %d revision %d tree %s phase %s slot %t stopped %q broken %q", lists, free, at,
						intake.ParentKey(got.Parent), got.Ancestry, got.LastDispatchSeq, h.board.revision(xpRoot), got.Tree, got.Phase, h.slotted() || h.reserved(), got.StoppedBy, h.broken)
				}
				show("waits")
				older, err := h.board.ListIssues(t.Context(), "LEGION", nil)
				if err != nil {
					t.Fatal(err)
				}
				link := h.store(editRoot)
				if err := h.queue.reconcile(t.Context(), link); err != nil {
					t.Errorf("link: %v", err)
				}
				show("link taken")
				if free {
					h.exec(`delete from slots where issue = $1`, holder)
					h.exec(`update issues set phase = 'done', status = 'done', dispatch_status = 'done' where key = $1`, holder)
					h.board.setStatus(holder, record.DoneStatus)
					for i := range older {
						if older[i].Key == holder {
							older[i].Status = record.DoneStatus
						}
					}
				}
				rows := older
				if lists == "read after the link" {
					if rows, err = h.board.ListIssues(t.Context(), "LEGION", nil); err != nil {
						t.Fatal(err)
					}
				}
				if lists != "no listing" {
					if err := h.w.reconcileReadTaskAdmission(t.Context(), rows, nil, false, h.w.wakeIssueReconcile); err != nil {
						t.Errorf("listing: %v", err)
					}
				}
				show("listing applied")
				for range 2 {
					h.settle()
					h.admit()
					h.list(false)
				}
				show("end")
			})
		}
	}
}
