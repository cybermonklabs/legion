package daemon

import (
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestAListingThatShowsTheLabelGoneEndsTheRunsOfTheWholeTree(t *testing.T) {
	t.Parallel()
	const member = "LEGION-560"
	unlabelled := rootStep{unlabels: true}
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

func TestAListingThatShowsAMemberUnlabelledAndParkedReleasesItOnce(t *testing.T) {
	t.Parallel()
	const member = "LEGION-560"
	type release struct {
		Run          treeRun
		Ends, Writes int
	}
	leaves := func(listed bool) release {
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
			h.board.issues[member].status, h.board.issues[member].labeled = status, false
			h.board.mu.Unlock()
			maps.Copy(change, map[string]any{"key": member, "title": member, "rank": "Y1", "resolved_repo": gcRepo, "status": status, "labels": []string{}, "parent": xpRoot})
			return h.board.store(member, "issue.updated", gcPerson, change)
		}
		for _, step := range []func() intake.IssueHint{
			func() intake.IssueHint {
				return move("in_progress", map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})
			},
			func() intake.IssueHint { return move("backlog", map[string]any{"changed": []string{"status"}}) },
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
		got := readIssue(t, h.pool, member)
		tree := &gcRig{t: t, pool: h.pool, queue: h.queue}
		return release{Run: treeRun{Phase: string(got.Phase), Status: got.DispatchStatus, StoppedBy: got.StoppedBy, Runs: tree.openFlowRuns(member), Ended: tree.sessionEnds(member, 0) > 0},
			Ends: tree.sessionEnds(member, 0), Writes: outboxWrites(t, h.pool, member, record.OutboxKindSupervise)}
	}
	want := leaves(false)
	if want.Run.Phase != string(phase.Done) || want.Run.StoppedBy != member || want.Ends != 1 {
		t.Fatalf("control: the delivered events leave %+v, want the member stopped and its session ended once", want)
	}
	if got := leaves(true); got != want {
		t.Errorf("a listing that shows both changes leaves\n%+v\nwant, as the delivered events leave it,\n%+v", got, want)
	}
}
