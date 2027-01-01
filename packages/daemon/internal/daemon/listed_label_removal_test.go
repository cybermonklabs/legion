package daemon

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type unlabelledTree struct {
	Root, Member             treeRun
	Handed, Lingers, Slotted bool
}

type treeRun struct {
	Phase, Status, StoppedBy string
	Runs                     int
	Ended                    bool
}

func TestAStopOfARootLeavesOneThatAPersonLinkedToItAfterwards(t *testing.T) {
	t.Parallel()
	const linked = "LEGION-570"
	for name, steps := range map[string][]rootStep{"the label alone": {unlabelled}, "then a backlog": {unlabelled, parkRoot}, "then a done": {unlabelled, otherClose}} {
		for _, late := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, delivered: %t", name, late), func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, renameOfAFreeRoot)
				run := h.runsATreeBeneath(xpRoot)
				h.exec(`update issues set parent = null where key = $1`, linked)
				before := run()
				hints := h.storeAll(steps)
				hint := h.board.store(linked, "issue.updated", gcPerson, map[string]any{"key": linked, "title": linked, "rank": "Z", "resolved_repo": gcRepo,
					"status": "in_progress", "labels": []string{dispatch.LegionLabel}, "changed": []string{"parent"}, "parent": xpRoot})
				hint.ParentChanged, hint.Lifecycle = true, false
				if late {
					h.deliver(append(hints, hint)...)
				}
				for range 2 {
					h.list(false)
					h.admit()
				}
				if root := h.end(); root.Ends != "stopped" || root.StoppedBy != xpRoot || root.Failing != "" {
					t.Fatalf("premise: the root that lost its label ends at %+v", root)
				}
				if got := run(); got != before || got.Runs != 1 {
					t.Errorf("the root linked after the stop ends at %+v, want it to run on as %+v", got, before)
				}
			})
		}
	}
}

func TestAListingThatShowsTheLabelGoneEndsTheRunsOfTheWholeTree(t *testing.T) {
	t.Parallel()
	const member = "LEGION-560"
	for _, tc := range []struct {
		name   string
		steps  []rootStep
		status string
	}{
		{name: "the label alone", steps: []rootStep{unlabelled}, status: "in_progress"},
		{name: "then a backlog", steps: []rootStep{unlabelled, parkRoot}, status: "backlog"},
		{name: "then a done", steps: []rootStep{unlabelled, otherClose}, status: record.DoneStatus},
		{name: "after a todo", steps: []rootStep{todoRoot, unlabelled}, status: "todo"},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, {name: "a rename of a linked root", before: liveParent, after: liveParent}} {
			t.Run(tc.name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				ends := func(read func(*historyRig)) unlabelledTree {
					h := newHistoryRig(t, edit)
					parent := xpRoot
					putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: member, Tree: xpRoot, Parent: &parent, Project: "LEGION", Title: member, Repo: gcRepo,
						DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
						Rank: "Y1", LastDispatchSeq: 1, HandedOver: true})
					gcClaim(t, h.pool, member, xpRoot)
					h.exec(`insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')`, member)
					h.board.put(member, "in_progress", xpRoot, true)
					read(h)
					h.list(false)
					h.admit()
					if len(h.broken) != 0 || len(h.failing) != 0 {
						t.Fatalf("failed passes %q, failed events %q", h.broken, h.failing)
					}
					tree := &gcRig{t: t, pool: h.pool, queue: h.queue}
					run := func(issue record.Issue) treeRun {
						return treeRun{Phase: string(issue.Phase), Status: issue.DispatchStatus, StoppedBy: issue.StoppedBy,
							Runs: tree.openFlowRuns(issue.Key), Ended: tree.sessionEnds(issue.Key, 0) > 0}
					}
					root := h.issue()
					return unlabelledTree{Root: run(root), Member: run(*readIssue(t, h.pool, member)), Handed: root.HandedOver, Lingers: root.Lingers(), Slotted: h.slotted()}
				}
				want := ends(func(h *historyRig) {
					for _, step := range tc.steps {
						h.deliver(h.store(step))
					}
				})
				if want.Handed || want.Slotted || !want.Lingers || want.Root != (treeRun{Phase: string(phase.Done), Status: tc.status, StoppedBy: xpRoot, Ended: true}) ||
					want.Member.Phase != string(phase.Done) || want.Member.StoppedBy != xpRoot || want.Member.Runs != 0 || !want.Member.Ended {
					t.Fatalf("the delivered removal leaves %+v, want the whole tree stopped: the control cannot fail", want)
				}
				if got := ends(func(h *historyRig) { h.storeAll(tc.steps) }); got != want {
					t.Errorf("a listing that shows the label gone leaves\n%+v\nwant, as the delivered events leave it,\n%+v", got, want)
				}
			})
		}
	}
}

func (h *historyRig) runsATreeBeneath(parent string) func() treeRun {
	h.t.Helper()
	const beneath = "LEGION-570"
	putOutboxIssue(h.t, h.pool, record.NewStore(), record.Issue{Key: beneath, Tree: beneath, Parent: &parent, Project: "LEGION", Title: beneath, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
	gcClaim(h.t, h.pool, beneath, beneath)
	h.exec(`insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')`, beneath)
	if err := store.Transact(pg.InClass(h.t.Context(), pg.ClassFacts), h.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", beneath) }); err != nil {
		h.t.Fatal(err)
	}
	h.board.put(beneath, "in_progress", parent, true)
	return func() treeRun {
		tree, got := &gcRig{t: h.t, pool: h.pool, queue: h.queue}, readIssue(h.t, h.pool, beneath)
		return treeRun{Phase: string(got.Phase), Status: got.DispatchStatus, StoppedBy: got.StoppedBy, Runs: tree.openFlowRuns(beneath), Ended: tree.sessionEnds(beneath, 0) > 0}
	}
}

func TestARemovedLabelEndsATreeBehindAnIssueLegionDoesNotRecord(t *testing.T) {
	t.Parallel()
	const unrecorded = "LEGION-569"
	for name, steps := range map[string][]rootStep{"the label alone": {unlabelled}, "then a backlog": {unlabelled, parkRoot}, "then a done": {unlabelled, otherClose}} {
		for read, listed := range map[string]bool{"delivered": false, "only in a listing": true} {
			t.Run(name+", "+read, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, renameOfAFreeRoot)
				h.board.put(unrecorded, "in_progress", xpRoot, false)
				run := h.runsATreeBeneath(unrecorded)
				if before := run(); before.Runs != 1 || before.Ended {
					t.Fatalf("premise: the tree beneath does not run: %+v", before)
				}
				for _, step := range steps {
					if hint := h.store(step); !listed {
						h.deliver(hint)
					}
				}
				h.list(false)
				h.admit()
				if got, want := run(), (treeRun{Phase: string(phase.Done), Status: "in_progress", StoppedBy: xpRoot, Ended: true}); got != want || len(h.broken) != 0 || len(h.failing) != 0 {
					t.Errorf("the tree beneath ends at %+v, failed passes %q, failed events %q, want %+v", got, h.broken, h.failing, want)
				}
			})
		}
	}
}

func TestARootThatWaitsForItsFirstSlotIsStoppedWhereItStandsWhenItsLabelGoes(t *testing.T) {
	t.Parallel()
	const waiting = "LEGION-571"
	for read, listed := range map[string]bool{"delivered": false, "only in a listing": true} {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			recordOutboxWrites(t, h.pool)
			putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: waiting, Tree: waiting, Project: "LEGION", Title: waiting, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Admitted, Status: "todo", DispatchStatus: "todo", Generation: 1, Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
			h.board.put(waiting, "todo", "", true)
			run := h.runsATreeBeneath(waiting)
			move := func(status string, labeled bool, changed string, change string) {
				h.board.mu.Lock()
				h.board.issues[waiting].status, h.board.issues[waiting].labeled = status, labeled
				h.board.mu.Unlock()
				payload := map[string]any{"key": waiting, "title": waiting, "rank": "Z", "resolved_repo": gcRepo, "status": status, "labels": []string{}, "changed": []string{changed}, "parent": nil}
				if labeled {
					payload["labels"] = []string{dispatch.LegionLabel}
				}
				if change != "" {
					payload["legion_label_change"] = change
				}
				hint := h.board.store(waiting, "issue.updated", gcPerson, payload)
				hint.Lifecycle = true
				if !listed || changed == "status" {
					h.deliver(hint)
				}
				h.list(false)
				h.admit()
				if len(h.broken) != 0 || len(h.failing) != 0 {
					t.Fatalf("failed passes %q, failed events %q", h.broken, h.failing)
				}
			}
			move("todo", false, "labels", "removed")
			got := readIssue(t, h.pool, waiting)
			if got.Phase != phase.Admitted || got.Status != "todo" || got.StoppedBy != waiting || got.HandedOver || got.Lingers() || got.Generation != 1 {
				t.Errorf("the waiting root is %+v, want it in line, stopped and without its label", got)
			}
			if writes := outboxWrites(t, h.pool, waiting, record.OutboxKindSupervise); writes != 0 {
				t.Errorf("the root that never ran has %d writes to its agents, want none", writes)
			}
			if beneath := run(); beneath.StoppedBy != waiting || beneath.Runs != 0 || !beneath.Ended {
				t.Errorf("the tree beneath is %+v, want its run ended by %s", beneath, waiting)
			}
			move("todo", true, "labels", "added")
			if got := readIssue(t, h.pool, waiting); got.StoppedBy != waiting {
				t.Errorf("the label alone cleared the stop of the waiting root: %+v", got)
			}
			move("backlog", true, "status", "")
			move("todo", true, "status", "")
			if got := readIssue(t, h.pool, waiting); got.StoppedBy != "" || got.Status != "todo" || !got.HandedOver || !record.InWorkflow(*got) {
				t.Errorf("after a person's todo the root is %+v, want it back in line", got)
			}
		})
	}
}

func TestAListingThatShowsTheLabelGoneAndAParkReleasesOnce(t *testing.T) {
	t.Parallel()
	const member = "LEGION-560"
	type release struct {
		Run          treeRun
		Ends, Writes int
	}
	leaves := func(t *testing.T, stopped, status string, listed bool) map[string]release {
		t.Helper()
		h := newHistoryRig(t, renameOfAFreeRoot)
		recordOutboxWrites(t, h.pool)
		parent := xpRoot
		putOutboxIssue(t, h.pool, record.NewStore(), record.Issue{Key: member, Tree: xpRoot, Parent: &parent, Project: "LEGION", Title: member, Repo: gcRepo,
			DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: "Y1", LastDispatchSeq: 1, HandedOver: true})
		gcClaim(t, h.pool, member, xpRoot)
		h.board.put(member, "in_progress", xpRoot, true)
		move := func(status string, change map[string]any) intake.IssueHint {
			h.board.mu.Lock()
			h.board.issues[stopped].status, h.board.issues[stopped].labeled = status, false
			h.board.mu.Unlock()
			maps.Copy(change, map[string]any{"key": stopped, "title": stopped, "rank": "Y1", "resolved_repo": gcRepo, "status": status, "labels": []string{}, "parent": nil})
			if stopped == member {
				change["parent"] = xpRoot
			}
			return h.board.store(stopped, "issue.updated", gcPerson, change)
		}
		for _, step := range []func() intake.IssueHint{
			func() intake.IssueHint {
				return move("in_progress", map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})
			},
			func() intake.IssueHint { return move(status, map[string]any{"changed": []string{"status"}}) },
		} {
			if hint := step(); !listed {
				h.deliver(hint)
			}
		}
		h.list(false)
		h.admit()
		if len(h.broken) != 0 || len(h.failing) != 0 {
			t.Fatalf("failed passes %q, failed events %q", h.broken, h.failing)
		}
		tree := &gcRig{t: t, pool: h.pool, queue: h.queue}
		got := map[string]release{}
		for _, key := range []string{xpRoot, member} {
			issue := readIssue(t, h.pool, key)
			got[key] = release{Run: treeRun{Phase: string(issue.Phase), Status: issue.DispatchStatus, StoppedBy: issue.StoppedBy, Runs: tree.openFlowRuns(key), Ended: tree.sessionEnds(key, 0) > 0},
				Ends: tree.sessionEnds(key, 0), Writes: outboxWrites(t, h.pool, key, record.OutboxKindSupervise)}
		}
		return got
	}
	for _, stopped := range []string{xpRoot, member} {
		for _, status := range []string{"backlog", "icebox"} {
			t.Run(stopped+" "+status, func(t *testing.T) {
				t.Parallel()
				want := leaves(t, stopped, status, false)
				if want[member].Run.Phase != string(phase.Done) || want[member].Run.StoppedBy != stopped || want[member].Ends != 1 {
					t.Fatalf("control: the delivered events leave %+v, want the member stopped by %s and its session ended once", want, stopped)
				}
				if got := leaves(t, stopped, status, true); !maps.Equal(got, want) {
					t.Errorf("a listing that shows both changes leaves\n%+v\nwant, as the delivered events leave it,\n%+v", got, want)
				}
			})
		}
	}
}

func TestAStopOfARootLeavesOneThatAPersonUnlinkedFromItBefore(t *testing.T) {
	t.Parallel()
	const unlinked = "LEGION-570"
	for name, steps := range map[string][]rootStep{"the label alone": {unlabelled}, "then a backlog": {unlabelled, parkRoot}, "then a done": {unlabelled, otherClose}} {
		for read, deliver := range map[string]func(*historyRig, []intake.IssueHint){
			"its events arrive late":    func(h *historyRig, late []intake.IssueHint) { h.deliver(late...) },
			"only its last event":       func(h *historyRig, late []intake.IssueHint) { h.deliver(late[len(late)-1]) },
			"only listings show a stop": func(*historyRig, []intake.IssueHint) {},
		} {
			t.Run(name+", "+read, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, renameOfAFreeRoot)
				run := h.runsATreeBeneath(xpRoot)
				h.board.mu.Lock()
				h.board.issues[unlinked].parent = ""
				h.board.mu.Unlock()
				h.board.store(unlinked, "issue.updated", gcPerson, map[string]any{"key": unlinked, "title": unlinked, "rank": "Z", "resolved_repo": gcRepo,
					"status": "in_progress", "labels": []string{dispatch.LegionLabel}, "changed": []string{"parent"}, "parent": nil})
				before := run()
				deliver(h, h.storeAll(steps))
				for range 2 {
					h.list(false)
					h.admit()
				}
				if root := h.end(); root.Ends != "stopped" || root.StoppedBy != xpRoot || root.Failing != "" {
					t.Fatalf("premise: the root that lost its label ends at %+v", root)
				}
				if got := run(); got != before || got.Runs != 1 {
					t.Errorf("the root unlinked before the stop ends at %+v, want it to run on as %+v", got, before)
				}
			})
		}
	}
}
