package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAPersonsLinkOfARunningRootIsToldOnce(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	parent, root := r.runningRoot("Quarterly billing overhaul"), r.runningRoot("Ledger export rewrite")
	generation := r.record(root.Key).Generation
	r.linkUnder(root, parent, true, 0)
	toldOnce := func(when string) {
		t.Helper()
		r.dispatchRowsDone(root.Key)
		notices := writtenNotices(t, r.pool, parent.Key, "child-status")
		if len(notices) != 1 {
			t.Fatalf("%s the architect of %s holds %d notices that %s stays its own tree, want one: %+v", when, parent.Key, len(notices), root.Key, notices)
		}
		comments := slices.DeleteFunc(r.daemonPosts(root.Key), func(body string) bool { return !strings.Contains(body, notices[0].Reason) })
		if len(comments) != 1 {
			t.Fatalf("%s %s holds %d comments that it stays its own tree, want one: %q", when, root.Key, len(comments), comments)
		}
	}
	toldOnce("after the link")

	linked := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.changed("parent") })
	r.deliverAgain(root.Key, linked)
	toldOnce("after a second delivery of the link")
	r.restart()
	r.deliverAgain(root.Key, linked)
	toldOnce("after a restart and a third delivery of the link")

	if got := r.record(root.Key); got.Tree != root.Key || got.Parent == nil || *got.Parent != parent.Key || got.StoppedBy != "" || got.Generation != generation {
		t.Fatalf("%s is recorded in the tree of %s under %v, stopped by %q at generation %d; want its own tree under %s, running on at generation %d",
			root.Key, got.Tree, got.Parent, got.StoppedBy, got.Generation, parent.Key, generation)
	}
}

func TestARunningRootStopsWhenAPersonLinksAndParksIt(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	parent := r.runningRoot("Quarterly billing overhaul")
	for _, tc := range []struct {
		title string
		edits []map[string]any
	}{
		{"Harbor crane scheduler", []map[string]any{{"parent": parent.Key, "status": "backlog"}}},
		{"Violin tuning assistant", []map[string]any{{"parent": parent.Key}, {"status": "backlog"}}},
	} {
		root := r.runningRoot(tc.title)
		for _, edit := range tc.edits {
			r.patch(root.Key, asPerson, edit)
		}
		stopped := r.stoppedByItsPark(root)
		if stopped.Tree != root.Key || stopped.Parent == nil || *stopped.Parent != parent.Key {
			t.Fatalf("%s stopped in the tree of %s under %v, want its own tree under %s", root.Key, stopped.Tree, stopped.Parent, parent.Key)
		}
		r.deliverAgain(root.Key, r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool {
			return e.changed("status") && e.status() == "backlog"
		}))
		if again := r.stoppedByItsPark(root); again.Generation != stopped.Generation {
			t.Fatalf("%s stands at generation %d after a second delivery of its park, want %d", root.Key, again.Generation, stopped.Generation)
		}
		if told := outboxWrites(t, r.pool, root.Key, record.OutboxKindReparentSeed); told != 1 {
			t.Errorf("the daemon decided %d times to tell that %s stays its own tree, want once", told, root.Key)
		}
	}
}

func TestAPersonsTodoRunsAParkedRootAgainUnderItsNewParent(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	parent := r.runningRoot("Quarterly billing overhaul")
	for _, tc := range []struct {
		title string
		edits []map[string]any
	}{
		{"Orchard frost warning", []map[string]any{{"parent": parent.Key, "status": "todo"}}},
		{"Glacier telemetry probe", []map[string]any{{"parent": parent.Key}, {"status": "todo"}}},
	} {
		root := r.runningRoot(tc.title)
		r.setStatus(root.Key, "backlog")
		stopped := r.stoppedByItsPark(root)
		for _, edit := range tc.edits {
			r.patch(root.Key, asPerson, edit)
			if _, resumes := edit["status"]; !resumes {
				testwait.Eventually(t, "the parent edit of "+root.Key+" to apply before its todo", func() bool {
					got := r.record(root.Key)
					return got.Parent != nil && *got.Parent == parent.Key
				})
				if got := r.record(root.Key); got.StoppedBy != root.Key || got.Generation != stopped.Generation {
					t.Fatalf("the parent edit resumed %s before its todo: stopped by %q at generation %d, want itself at generation %d",
						root.Key, got.StoppedBy, got.Generation, stopped.Generation)
				}
			}
		}
		todo := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool {
			return e.changed("status") && e.status() == "todo"
		})
		settled(t, r.d, "run "+root.Key+" again under "+parent.Key, func(s api.State) bool {
			return slices.Contains(s.Admission.Active, root.Key) && s.Issues[root.Key].Generation == stopped.Generation+1
		})
		if got := r.record(root.Key); got.Tree != root.Key || got.Parent == nil || *got.Parent != parent.Key || got.StoppedBy != "" ||
			got.ReadmittedSeq != todo.Seq {
			t.Fatalf("%s runs again in the tree of %s under %v, stopped by %q on todo %d; want its own tree under %s with no stop on its first todo %d",
				root.Key, got.Tree, got.Parent, got.StoppedBy, got.ReadmittedSeq, parent.Key, todo.Seq)
		}
	}
}

func TestAnEditThatLinksARootPassesNoUnseenVerifiedClose(t *testing.T) {
	t.Parallel()
	const root, parent = "LEGION-420", "LEGION-421"
	edit := func(seq int64, status string, changed ...string) json.RawMessage {
		return nativeStatusMove(root, seq, nativePerson, status, map[string]any{"changed": changed})
	}
	renamed := []json.RawMessage{edit(2, "in_progress", "title"), edit(3, "in_progress", "title")}
	closedAndReopened := []json.RawMessage{
		issueEvent(root, 2, "issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}, map[string]any{
			"key": root, "title": root, "status": record.DoneStatus, "rank": "A", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets",
			"closed_at": "2026-10-23T17:00:02Z", "close": map[string]any{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}}),
		edit(3, "in_progress", "status", "closed_at"),
	}
	for _, tc := range []struct {
		name    string
		between []json.RawMessage
		status  string
		changed []string
		applies bool
	}{
		{name: "a link after edits alone", between: renamed, status: "in_progress", changed: []string{"parent"}, applies: true},
		{name: "a link that parks after edits alone", between: renamed, status: "backlog", changed: []string{"parent", "status"}, applies: true},
		{name: "a link after an unseen verified close", between: closedAndReopened, status: "in_progress", changed: []string{"parent"}},
		{name: "a link that parks after an unseen verified close", between: closedAndReopened, status: "backlog", changed: []string{"parent", "status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true})
			if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, root); err != nil {
				t.Fatalf("seed the admission slot of %s: %v", root, err)
			}
			if !readIssue(t, pool, root).TaskRootNeedsHistory(4) {
				t.Fatalf("premise: the record of %s needs no history through 4", root)
			}
			linked := nativeStatusMove(root, 4, nativePerson, tc.status, map[string]any{"parent": parent, "changed": tc.changed})
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: tc.status, Revision: 4}
			board := &historicParkBoard{
				nativeRecoveryBoard: &nativeRecoveryBoard{
					nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1004: linked}},
					log:             map[string][]json.RawMessage{root: slices.Concat([]json.RawMessage{edit(1, "in_progress", "title")}, tc.between, []json.RawMessage{linked})},
					snapshot:        &snapshot,
				},
				row: dispatch.Issue{Key: root, Project: "LEGION", Title: root, Status: tc.status, Parent: new(parent),
					HandedOver: true, LastSeq: 4, ResolvedRepo: "acme/widgets"},
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			hint := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4, Parent: true, Lifecycle: tc.status == "backlog"}
			if err := queue.reconcile(ctx, hint); err != nil {
				t.Fatalf("the worker's read of the link at 4: %v", err)
			}

			got := readIssue(t, pool, root)
			if !tc.applies {
				if got.LastDispatchSeq != 1 || got.Parent != nil || got.Tree != root || got.Generation != 1 ||
					got.Status != "in_progress" || got.ClosedOnChecksAt != nil {
					t.Fatalf("%s is recorded through %d in the tree of %s under %v at %s/%s, generation %d, verified close %v; want its original status, generation and cursor before the close at 2",
						root, got.LastDispatchSeq, got.Tree, got.Parent, got.Phase, got.Status, got.Generation, got.ClosedOnChecksAt)
				}
				wantStop, wantSeq := "", int64(0)
				if tc.status == "backlog" {
					wantStop, wantSeq = root, 4
				}
				if got.StoppedBy != wantStop || got.StopSeq != wantSeq {
					t.Fatalf("%s is stopped by %q at %d after a link with status %s, want %q at %d",
						root, got.StoppedBy, got.StopSeq, tc.status, wantStop, wantSeq)
				}
				return
			}
			if got.LastDispatchSeq != 4 || got.Parent == nil || *got.Parent != parent || got.Tree != root {
				t.Fatalf("%s is recorded through %d in the tree of %s under %v, want it through 4 in its own tree under %s",
					root, got.LastDispatchSeq, got.Tree, got.Parent, parent)
			}
			if stopped := got.StoppedBy == root && !record.InWorkflow(*got); stopped != (tc.status == "backlog") {
				t.Fatalf("%s stands at %s/%s, stopped by %q, after a link with the status %s", root, got.Phase, got.Status, got.StoppedBy, tc.status)
			}
		})
	}
}

func TestASessionsTodoResumesNoRootUnderAParentOfItsProject(t *testing.T) {
	t.Parallel()
	const root = "LEGION-430"
	parent := "LEGION-431"
	for _, tc := range []struct {
		name  string
		mover dispatch.Actor
		held  string
	}{
		{name: "the session that parked the root", mover: nativeManager, held: root},
		{name: "control: a person", mover: nativePerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &parent, Title: root, Phase: phase.Implementing, Generation: 1, Status: "backlog",
				DispatchStatus: "backlog", Rank: "A", LastDispatchSeq: 2, HandedOver: true})
			if _, err := pool.Exec(ctx, `update issues set stopped_by = key, stop_actor = $2, stop_seq = 2 where key = $1`,
				root, record.StopActorOf(nativeManager.Kind, nativeManager.ID, false)); err != nil {
				t.Fatalf("seed the session's stop of %s: %v", root, err)
			}
			board := &nativeStopBoard{events: map[int64]json.RawMessage{
				1003: nativeStatusMove(root, 3, tc.mover, "todo", map[string]any{"parent": parent}),
			}}
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 3,
				Parent: &dispatch.WorkflowTaskReference{Issue: parent}}
			if _, err := nativeStopQueue(t, pool, records, board).applyLifecycle(ctx, snapshot, nativeLifecycleHint(root, 3)); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, root).StoppedBy; got != tc.held {
				t.Fatalf("%s is stopped by %q after the todo of %s, want %q", root, got, tc.name, tc.held)
			}
		})
	}
}

func TestASecondLinkOfARootPassesNoUnseenVerifiedClose(t *testing.T) {
	t.Parallel()
	const root, first, second = "LEGION-440", "LEGION-441", "LEGION-442"
	for _, closed := range []bool{false, true} {
		for _, parked := range []bool{false, true} {
			name := map[bool]string{false: "edits alone", true: "missed verified close and reopen"}[closed]
			name += map[bool]string{false: ", parent only", true: ", link and park"}[parked]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true, HandoutSeq: 1})
				move := func(seq int64, status, parent string, changed ...string) json.RawMessage {
					return nativeStatusMove(root, seq, nativePerson, status, map[string]any{"parent": parent, "changed": changed})
				}
				linked := move(2, "in_progress", first, "parent")
				snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2}
				board := &historicParkBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
					nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: linked}},
					log:             map[string][]json.RawMessage{root: {move(1, "in_progress", "", "title"), linked}}, snapshot: &snapshot,
				}, row: dispatch.Issue{Key: root, Project: "LEGION", Title: root, Status: "in_progress", Parent: new(first),
					HandedOver: true, LastSeq: 2, ResolvedRepo: "acme/widgets"}}
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				admission := admit.New(records, engine, 2, "LEGION", quietLogger())
				queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
				queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1002, Revision: 2, Parent: true}); err != nil {
					t.Fatalf("apply the first link: %v", err)
				}
				if got := readIssue(t, pool, root); got.Parent == nil || *got.Parent != first || got.Tree != root || got.LastDispatchSeq != 2 {
					t.Fatalf("first link = %+v, want its own tree under %s at sequence 2", got, first)
				}
				between := []json.RawMessage{move(3, "in_progress", first, "title"), move(4, "in_progress", first, "title")}
				if closed {
					between = []json.RawMessage{
						parentRootVerifiedClose(root, first, 3),
						move(4, "in_progress", first, "status", "closed_at"),
					}
				}
				status, changed := "in_progress", []string{"parent"}
				if parked {
					status, changed = "backlog", []string{"parent", "status"}
				}
				relinked := move(5, status, second, changed...)
				board.log[root] = append(board.log[root], append(between, relinked)...)
				board.events[1005] = relinked
				snapshot.Status, snapshot.Revision = status, 5
				board.row.Status, board.row.LastSeq, board.row.Parent = status, 5, new(second)
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1005, Revision: 5,
					Parent: true, Lifecycle: parked}); err != nil {
					t.Fatalf("apply the second link: %v", err)
				}
				got := readIssue(t, pool, root)
				wantParent, wantSeq := second, int64(5)
				if closed {
					wantParent, wantSeq = first, 2
				}
				if got.Parent == nil || *got.Parent != wantParent || got.LastDispatchSeq != wantSeq ||
					got.Tree != root || got.Generation != 1 || got.ClosedOnChecksAt != nil {
					t.Fatalf("second link = tree %s, parent %v, cursor %d, generation %d, verified close %v; want its own tree under %s at %d, generation 1, close unconsumed",
						got.Tree, got.Parent, got.LastDispatchSeq, got.Generation, got.ClosedOnChecksAt, wantParent, wantSeq)
				}
				wantStop, wantStopSeq := "", int64(0)
				if parked {
					wantStop, wantStopSeq = root, 5
				}
				if got.StoppedBy != wantStop || got.StopSeq != wantStopSeq {
					t.Fatalf("second link holds %q at %d, want %q at %d", got.StoppedBy, got.StopSeq, wantStop, wantStopSeq)
				}
			})
		}
	}
}

func TestATodoAfterAGuardedLinkAndParkKeepsItsHoldAndEvent(t *testing.T) {
	t.Parallel()
	const root, parent, other = "LEGION-450", "LEGION-451", "LEGION-452"
	for _, setup := range []struct {
		name   string
		linked bool
		closed bool
		missed bool
	}{
		{name: "a guarded first link and park", closed: true},
		{name: "a missed park after a linked verified close", linked: true, closed: true, missed: true},
		{name: "control a missed park without a close", linked: true, missed: true},
	} {
		for _, rawParent := range []struct {
			name string
			key  string
		}{
			{name: "retained parent", key: parent},
			{name: "changed parent", key: other},
			{name: "removed parent"},
		} {
			t.Run(setup.name+"/"+rawParent.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true, HandoutSeq: 1})
				move := func(seq int64, status, under string, changed ...string) json.RawMessage {
					return nativeStatusMove(root, seq, nativePerson, status, map[string]any{"parent": record.ParentOf(under), "changed": changed})
				}
				snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 1}
				board := &historicParkBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
					nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{}},
					log:             map[string][]json.RawMessage{root: {move(1, "in_progress", "", "title")}}, snapshot: &snapshot,
				}, row: dispatch.Issue{Key: root, Project: "LEGION", Title: root, Status: "in_progress",
					HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"}}
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				admission := admit.New(records, engine, 2, "LEGION", quietLogger())
				queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
				queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
				if setup.linked {
					linked := move(2, "in_progress", parent, "parent")
					board.log[root] = append(board.log[root], linked)
					board.events[1002] = linked
					snapshot.Revision, board.row.LastSeq, board.row.Parent = 2, 2, new(parent)
					if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1002, Revision: 2, Parent: true}); err != nil {
						t.Fatalf("apply the first link: %v", err)
					}
					if got := readIssue(t, pool, root); got.Parent == nil || *got.Parent != parent || got.Tree != root ||
						got.LastDispatchSeq != 2 || got.StoppedBy != "" || got.Generation != 1 {
						t.Fatalf("first link = %+v, want its own running tree under %s at sequence 2 and generation 1", got, parent)
					}
					if setup.closed {
						board.log[root] = append(board.log[root], parentRootVerifiedClose(root, parent, 3))
					} else {
						board.log[root] = append(board.log[root], move(3, "in_progress", parent, "title"))
					}
				} else {
					board.log[root] = append(board.log[root], parentRootVerifiedClose(root, "", 2),
						move(3, "in_progress", "", "status", "closed_at"))
				}
				parkChanged := []string{"parent", "status"}
				if setup.linked {
					parkChanged = []string{"status"}
					if setup.closed {
						parkChanged = append(parkChanged, "closed_at")
					}
				}
				park := move(4, "backlog", parent, parkChanged...)
				board.log[root] = append(board.log[root], park)
				board.events[1004] = park
				snapshot.Status, snapshot.Revision = "backlog", 4
				board.row.Status, board.row.LastSeq, board.row.Parent = "backlog", 4, new(parent)
				if !setup.missed {
					if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4, Parent: true, Lifecycle: true}); err != nil {
						t.Fatalf("apply the guarded link and park: %v", err)
					}
					held := readIssue(t, pool, root)
					if held.StoppedBy != root || held.StopSeq != 4 || held.LastDispatchSeq != 1 || held.Parent != nil {
						t.Fatalf("guarded park = %+v, want custody stopped at 4 with the issue cursor at 1 and no parent applied", held)
					}
				}
				todoChanged := []string{"status"}
				if rawParent.key != parent {
					todoChanged = append(todoChanged, "parent")
				}
				todo := move(5, "todo", rawParent.key, todoChanged...)
				board.log[root] = append(board.log[root], todo)
				board.events[1005] = todo
				snapshot.Status, snapshot.Revision, board.row.Status, board.row.LastSeq = "todo", 5, "todo", 5
				board.row.Parent = record.ParentOf(rawParent.key)
				for _, hint := range []intake.IssueHint{nativeLifecycleHint(root, 5), {Issue: root, Revision: 5, Reload: true}, nativeLifecycleHint(root, 5)} {
					if err := queue.reconcile(ctx, hint); err != nil {
						t.Fatalf("read the first todo after the guarded park: %v", err)
					}
					got := readIssue(t, pool, root)
					var stopActor string
					if err := pool.QueryRow(ctx, `select stop_actor from issues where key = $1`, root).Scan(&stopActor); err != nil {
						t.Fatal(err)
					}
					if setup.closed {
						wantSeq, wantParent := int64(1), ""
						if setup.linked {
							wantSeq, wantParent = 2, parent
						}
						if got.StoppedBy != root || got.StopSeq != 4 || stopActor != record.StopActorOf(nativePerson.Kind, nativePerson.ID, false) ||
							got.LastDispatchSeq != wantSeq || (got.Parent == nil) != (wantParent == "") || got.Parent != nil && *got.Parent != wantParent ||
							got.Tree != root || got.Generation != 1 || got.ReadmittedSeq != 0 || got.ClosedOnChecksAt != nil {
							t.Errorf("todo after the unsettled close = %+v, want the person's hold at 4, cursor %d, parent %q and generation 1 kept",
								got, wantSeq, wantParent)
						}
					} else if got.StoppedBy != "" || got.StopSeq != 0 || stopActor != "" || got.LastDispatchSeq != 5 ||
						(got.Parent == nil) != (rawParent.key == "") || got.Parent != nil && *got.Parent != rawParent.key ||
						got.Tree != root || got.Generation != 2 || got.ReadmittedSeq != 5 || got.ClosedOnChecksAt != nil {
						t.Errorf("todo after a close-free park = %+v, want its own tree under %q resumed once at generation 2 on sequence 5", got, rawParent.key)
					}
					taken, err := intake.Applied(ctx, pool, "dispatch", []string{intake.DispatchEventID(1005)})
					if err != nil {
						t.Fatal(err)
					}
					if taken[intake.DispatchEventID(1005)] != !setup.closed {
						t.Errorf("first todo processed = %t, want %t while verified-close recovery is unsettled",
							taken[intake.DispatchEventID(1005)], !setup.closed)
					}
				}
			})
		}
	}
}

func TestAListingReplaysTheFirstPersonTodoOfALinkedStoppedRoot(t *testing.T) {
	t.Parallel()
	for _, rawParent := range []struct {
		name string
		key  string
	}{
		{name: "retained parent", key: writeRoot},
		{name: "changed parent", key: "CAPTURE-872"},
		{name: "removed parent"},
	} {
		for _, tc := range []struct {
			name        string
			eventFirst  bool
			restart     bool
			missingRead bool
			mover       dispatch.Actor
		}{
			{name: "listing before delivery", mover: nativePerson},
			{name: "listing after restart before delivery", mover: nativePerson, restart: true},
			{name: "control event before listing", mover: nativePerson, eventFirst: true},
			{name: "unavailable authoritative event", mover: nativePerson, missingRead: true},
			{name: "a session todo authorizes no resume", mover: nativeManager},
		} {
			t.Run(rawParent.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				move := func(seq int64, actor dispatch.Actor, status, under string, changed ...string) json.RawMessage {
					return nativeStatusMove(writeChild, seq, actor, status, map[string]any{"parent": record.ParentOf(under), "rank": "B", "changed": changed})
				}
				todoChanged := []string{"status"}
				if rawParent.key != writeRoot {
					todoChanged = append(todoChanged, "parent")
				}
				log := []json.RawMessage{
					nativeStatusMove(writeChild, 1, nativePerson, "backlog", map[string]any{"rank": "B"}),
					move(2, nativePerson, "backlog", writeRoot, "parent"),
					move(3, tc.mover, "todo", rawParent.key, todoChanged...),
				}
				w, board, _ := writeBoard(t, "todo", 3, log[:2], nil)
				board.issues = map[string]dispatch.Issue{
					writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress",
						HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
					"CAPTURE-872": {Key: "CAPTURE-872", Project: "CAPTURE", Title: "CAPTURE-872", Status: "in_progress",
						HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
				}
				putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
					Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B", LastDispatchSeq: 1,
					HandedOver: true, HandoutSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				if _, err := w.pool.Exec(ctx, `update issues set stopped_by = key, stop_actor = $2, stop_seq = 1 where key = $1`,
					writeChild, record.StopActorOf(nativeManager.Kind, nativeManager.ID, false)); err != nil {
					t.Fatal(err)
				}
				snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Labeled: true, Status: "backlog", Revision: 2}
				var ready chan struct{}
				makeQueue := func() *taskIssueQueue {
					t.Helper()
					w.engine = workflow.New(w.records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
					w.admission = admit.New(w.records, w.engine, 2, "CAPTURE", quietLogger())
					queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &snapshot},
						func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
					if err != nil {
						t.Fatal(err)
					}
					life, cancel := context.WithCancel(ctx)
					t.Cleanup(cancel)
					ready = make(chan struct{})
					queue.life, queue.ready = life, ready
					queue.lifecycleHandlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
					w.handlers = queue.lifecycleHandlers
					w.taskIssues, w.life = queue, life
					return queue
				}
				queue := makeQueue()
				pages := &parentRootListingBoard{eventLogDispatch: board, missingRead: tc.missingRead}
				w.dispatch = pages
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1002, Revision: 2, Parent: true}); err != nil {
					t.Fatalf("link the stopped root: %v", err)
				}
				if got := readIssue(t, w.pool, writeChild); got.Parent == nil || *got.Parent != writeRoot ||
					got.Tree != writeChild || got.LastDispatchSeq != 2 || got.StoppedBy != writeChild || got.Generation != 1 {
					t.Fatalf("linked parked root = %+v, want its own stopped tree at sequence 2 and generation 1", got)
				}
				if tc.restart {
					queue = makeQueue()
				}
				board.logs[writeChild] = log
				snapshot.Status, snapshot.Revision = "todo", 3
				if tc.eventFirst {
					if err := queue.reconcile(ctx, nativeLifecycleHint(writeChild, 3)); err != nil {
						t.Fatalf("deliver the first todo: %v", err)
					}
				}
				list := func(pass string) {
					t.Helper()
					summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
						Parent: record.ParentOf(rawParent.key), HandedOver: true, LastSeq: 3}
					if err := w.reconcileTaskAdmission(ctx, []dispatch.IssueSummary{summary}, tc.restart); err != nil {
						t.Fatalf("%s: %v", pass, err)
					}
					if _, err := w.applyOwedAdmissionPass(ctx, pass, intake.OwedPass{Since: time.Now()}); err != nil {
						t.Fatalf("settle %s: %v", pass, err)
					}
				}
				list("first-linked-root-listing")
				wantResume := !tc.missingRead && tc.mover.Kind == "user"
				if !tc.eventFirst && wantResume {
					got := readIssue(t, w.pool, writeChild)
					if got.StoppedBy != writeChild || got.StopSeq != 1 || got.Generation != 1 || got.ReadmittedSeq != 0 ||
						got.LastDispatchSeq != 2 || got.Parent == nil || *got.Parent != writeRoot || got.Tree != writeChild {
						t.Fatalf("listing overtook the unprocessed todo: %+v, want its own held tree under %s at generation 1 and cursor 2", got, writeRoot)
					}
				}
				close(ready)
				testwait.Eventually(t, "the listing's authoritative-event replay to finish", func() bool {
					queue.mu.Lock()
					defer queue.mu.Unlock()
					return len(queue.issues) == 0
				})
				got := readIssue(t, w.pool, writeChild)
				var stopActor string
				if err := w.pool.QueryRow(ctx, `select stop_actor from issues where key = $1`, writeChild).Scan(&stopActor); err != nil {
					t.Fatal(err)
				}
				if wantResume {
					if got.StoppedBy != "" || got.StopSeq != 0 || stopActor != "" || got.Tree != writeChild ||
						(got.Parent == nil) != (rawParent.key == "") || got.Parent != nil && *got.Parent != rawParent.key ||
						got.Generation != 2 || got.ReadmittedSeq != 3 || got.LastDispatchSeq != 3 {
						t.Fatalf("first todo after listing = %+v, want its own tree under %q resumed once at generation 2 on sequence 3", got, rawParent.key)
					}
					if err := queue.reconcile(ctx, nativeLifecycleHint(writeChild, 3)); err != nil {
						t.Fatalf("deliver the todo after replay: %v", err)
					}
					list("second-linked-root-listing")
					if again := readIssue(t, w.pool, writeChild); again.Generation != 2 || again.ReadmittedSeq != 3 || again.StoppedBy != "" ||
						again.StopSeq != 0 || again.LastDispatchSeq != 3 || again.Tree != writeChild ||
						(again.Parent == nil) != (rawParent.key == "") || again.Parent != nil && *again.Parent != rawParent.key {
						t.Fatalf("replayed first todo changed the resumed generation, cursor or parent: %+v", again)
					}
				} else {
					wantSeq, wantParent := int64(3), rawParent.key
					if tc.missingRead {
						wantSeq, wantParent = 2, writeRoot
					}
					if got.StoppedBy != writeChild || got.StopSeq != 1 || stopActor != record.StopActorOf(nativeManager.Kind, nativeManager.ID, false) ||
						got.Generation != 1 || got.ReadmittedSeq != 0 || got.LastDispatchSeq != wantSeq || got.Tree != writeChild ||
						(got.Parent == nil) != (wantParent == "") || got.Parent != nil && *got.Parent != wantParent {
						t.Fatalf("a listing without readable person authority changed the held root: %+v, want cursor %d, parent %q and generation 1", got, wantSeq, wantParent)
					}
				}
				taken, err := intake.Applied(ctx, w.pool, "dispatch", []string{intake.DispatchEventID(1003)})
				if err != nil {
					t.Fatal(err)
				}
				if taken[intake.DispatchEventID(1003)] != wantResume {
					t.Fatalf("first todo processed = %t, want %t", taken[intake.DispatchEventID(1003)], wantResume)
				}
			})
		}
	}
}

func parentRootVerifiedClose(root, parent string, seq int64) json.RawMessage {
	payload := map[string]any{
		"key": root, "title": root, "status": record.DoneStatus, "rank": "A", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": "acme/widgets", "closed_at": "2026-10-23T17:00:02Z",
		"close": map[string]any{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"},
	}
	if parent != "" {
		payload["parent"] = parent
	}
	return issueEvent(root, seq, "issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(root)}, payload)
}

type parentRootListingBoard struct {
	*eventLogDispatch
	missingRead bool
}

func (b *parentRootListingBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(key, after, b.logs[key])
}

func (b *parentRootListingBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if b.missingRead && id == 1003 {
		return nil, false, nil
	}
	return b.eventLogDispatch.IssueEvent(ctx, key, id)
}

func (r *personHandoverRig) runningRoot(title string) scratchIssue {
	r.t.Helper()
	root := r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
	r.admit(root.Key)
	return root
}

func (r *personHandoverRig) stoppedByItsPark(root scratchIssue) record.Issue {
	t := r.t
	t.Helper()
	settled(t, r.d, "release the slot of "+root.Key+" once a person parked it", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, root.Key)
	})
	r.cleaned(root.Key)
	recorded := r.record(root.Key)
	if recorded.Status != "backlog" || recorded.StoppedBy != root.Key {
		t.Fatalf("%s is recorded at %s, stopped by %q, want it at backlog, stopped by itself", root.Key, recorded.Status, recorded.StoppedBy)
	}
	return recorded
}

func (e scratchEvent) changed(field string) bool {
	var payload struct {
		Changed []string `json:"changed"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return slices.Contains(payload.Changed, field)
}

func (r *personHandoverRig) deliverAgain(key string, event scratchEvent) {
	t := r.t
	t.Helper()
	r.applied(event)
	js, subject := r.bus(), dispatchSubject(key, event.Type)
	ack, err := js.Publish(testwait.Context(t), subject, r.busMessage(js, subject, event).Data)
	if err != nil {
		t.Fatalf("deliver %s again: %v", event.factID(), err)
	}
	dispatchHandled(t, js, r.cfg.Project, ack.Sequence)
}
