package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
			queue.work.engine = engine
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			hint := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4, ParentChanged: true, Lifecycle: tc.status == "backlog"}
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

func TestASessionsTodoResumesARootOnlyUnderATaskOfAnotherProject(t *testing.T) {
	t.Parallel()
	const root, own, other = "LEGION-430", "LEGION-431", "ACME-2"
	for _, tc := range []struct {
		name   string
		parent string
		bound  bool
		mover  dispatch.Actor
		held   string
	}{
		{name: "a task of its own project binds the root", parent: own, bound: true, mover: nativeManager, held: root},
		{name: "a plain parent of its own project", parent: own, mover: nativeManager, held: root},
		{name: "a plain parent of another project", parent: other, mover: nativeManager, held: root},
		{name: "control: a task of another project binds the root", parent: other, bound: true, mover: nativeManager},
		{name: "control: a person under a plain parent of another project", parent: other, mover: nativePerson},
		{name: "control: a person under a task of its own project", parent: own, bound: true, mover: nativePerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &tc.parent, Title: root, Phase: phase.Implementing, Generation: 1, Status: "backlog",
				DispatchStatus: "backlog", Rank: "A", LastDispatchSeq: 2, HandedOver: true})
			if _, err := pool.Exec(ctx, `update issues set stopped_by = key, stop_actor = $2, stop_seq = 2 where key = $1`,
				root, record.StopActorOf(nativeManager.Kind, nativeManager.ID, false)); err != nil {
				t.Fatalf("seed the session's stop of %s: %v", root, err)
			}
			board := &nativeStopBoard{events: map[int64]json.RawMessage{
				1003: nativeStatusMove(root, 3, tc.mover, "todo", map[string]any{"parent": tc.parent}),
			}}
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 3}
			if tc.bound {
				snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: tc.parent, TaskKey: "default/work"}
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.work.engine = engine
			if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(root, 3), queue.work.dispatch.IssueEvent); err != nil {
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
				seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.StartHandout(ctx, tx, root)
				})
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
				queue.work.engine = engine
				queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1002, Revision: 2, ParentChanged: true}); err != nil {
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
					ParentChanged: true, Lifecycle: parked}); err != nil {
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
		name    string
		linked  bool
		closed  bool
		missed  bool
		resumes bool
	}{
		{name: "a guarded first link and park", closed: true},
		{name: "a missed park after a linked verified close", linked: true, closed: true, missed: true, resumes: true},
		{name: "control a missed park without a close", linked: true, missed: true, resumes: true},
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
				seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.StartHandout(ctx, tx, root)
				})
				move := func(seq int64, status, under string, changed ...string) json.RawMessage {
					return nativeStatusMove(root, seq, nativePerson, status, map[string]any{"parent": record.ParentOf(under), "changed": changed})
				}
				snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 1,
					Admission: dispatch.WorkflowAdmission{Eligible: true}}
				board := &historicParkBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
					nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{}},
					log:             map[string][]json.RawMessage{root: {move(1, "in_progress", "", "title")}}, snapshot: &snapshot,
				}, row: dispatch.Issue{Key: root, Project: "LEGION", Title: root, Status: "in_progress",
					HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"}}
				show := func(seq int64, status, under string) {
					snapshot.Revision, snapshot.Status = seq, status
					board.row.LastSeq, board.row.Status, board.row.Parent = seq, status, record.ParentOf(under)
				}
				var queue *taskIssueQueue
				reconstruct := func() {
					t.Helper()
					engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
						Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
					admission := admit.New(records, engine, 2, "LEGION", quietLogger())
					queue = nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
					queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
					w := queue.work
					w.engine, w.admission, w.handlers, w.taskIssues = engine, admission, queue.lifecycleHandlers, queue
				}
				reconstruct()
				if setup.linked {
					linked := move(2, "in_progress", parent, "parent")
					board.log[root] = append(board.log[root], linked)
					board.events[1002] = linked
					show(2, "in_progress", parent)
					if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1002, Revision: 2, ParentChanged: true}); err != nil {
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
				show(4, "backlog", parent)
				if !setup.missed {
					if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4, ParentChanged: true, Lifecycle: true}); err != nil {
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
				show(5, "todo", rawParent.key)
				listed := dispatch.IssueSummary{Key: root, ResolvedRepo: "acme/widgets", Title: root, Status: "todo", Rank: "A",
					Parent: record.ParentOf(rawParent.key), HandedOver: true, LastSeq: 5}
				starts := func() int {
					t.Helper()
					var count int
					if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
						root).Scan(&count); err != nil {
						t.Fatal(err)
					}
					return count
				}
				if started := starts(); started != 0 {
					t.Fatalf("premise: %s holds %d durable start requests before its first todo, want none", root, started)
				}
				settle := func(pass string) {
					t.Helper()
					w := queue.work
					if _, err := w.applyOwedAdmissionPass(ctx, "guarded-root-"+pass, intake.OwedPass{Since: time.Now()}); err != nil {
						t.Fatalf("settle admission after %s: %v", pass, err)
					}
					drainFixtureRank(t, pool, w.admission, &listingDispatch{summaries: []dispatch.IssueSummary{listed}}, w.handlers...)
				}
				check := func(when string) {
					t.Helper()
					got := readIssue(t, pool, root)
					var stopActor string
					if err := pool.QueryRow(ctx, `select stop_actor from issues where key = $1`, root).Scan(&stopActor); err != nil {
						t.Fatal(err)
					}
					closeID, todoID := intake.DispatchEventID(1003), intake.DispatchEventID(1005)
					taken, err := intake.Applied(ctx, pool, "dispatch", []string{closeID, todoID})
					if err != nil {
						t.Fatal(err)
					}
					if !setup.resumes {
						if got.StoppedBy != root || got.StopSeq != 4 || stopActor != record.StopActorOf(nativePerson.Kind, nativePerson.ID, false) ||
							got.LastDispatchSeq != 1 || got.Parent != nil || got.Tree != root || got.Generation != 1 || got.ReadmittedSeq != 0 ||
							got.ClosedOnChecksAt != nil {
							t.Errorf("%s after the unsettled close = %+v, want the person's hold at 4, cursor 1, no parent and generation 1 kept", when, got)
						}
						if taken[todoID] {
							t.Errorf("%s spent the first todo while verified-close recovery is unsettled", when)
						}
						return
					}
					if got.StoppedBy != "" || got.StopSeq != 0 || stopActor != "" || got.LastDispatchSeq != 5 ||
						(got.Parent == nil) != (rawParent.key == "") || got.Parent != nil && *got.Parent != rawParent.key ||
						got.Tree != root || got.Generation != 2 || got.ReadmittedSeq != 5 || !taken[todoID] {
						t.Fatalf("%s = %+v actor=%q todo processed=%t, want its own tree under %q resumed once at generation 2 on todo 5 with the hold cleared",
							when, got, stopActor, taken[todoID], rawParent.key)
					}
					closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
					if setup.closed && (!taken[closeID] || got.ClosedOnChecksAt == nil || !got.ClosedOnChecksAt.Equal(closedAt)) {
						t.Fatalf("%s holds verified close %v with event 3 processed=%t, want the exact close at %s recovered under its own event",
							when, got.ClosedOnChecksAt, taken[closeID], closedAt)
					}
					if !setup.closed && got.ClosedOnChecksAt != nil {
						t.Fatalf("%s holds verified close %s from a close-free history", when, got.ClosedOnChecksAt)
					}
					if started := starts(); started != 1 {
						t.Fatalf("%s leaves %d durable start requests, want one", when, started)
					}
				}
				deliver := func(when string, hint intake.IssueHint) {
					t.Helper()
					if err := queue.reconcile(ctx, hint); err != nil {
						t.Fatalf("%s: %v", when, err)
					}
					if setup.resumes {
						settle(when)
					}
					check(when)
				}
				deliver("the first todo", nativeLifecycleHint(root, 5))
				deliver("a reload at the first todo", intake.IssueHint{Issue: root, Revision: 5, Reload: true})
				deliver("a second delivery of the first todo", nativeLifecycleHint(root, 5))
				if !setup.resumes {
					return
				}
				deliver("the late delivery of the missed park", nativeLifecycleHint(root, 4))
				reconstruct()
				const relisted = "a listing after the queue is reconstructed"
				if err := queue.work.reconcileTaskAdmission(ctx, []dispatch.IssueSummary{listed}, false); err != nil {
					t.Fatalf("%s: %v", relisted, err)
				}
				settle(relisted)
				check(relisted)
				deliver("the first todo after the queue is reconstructed", nativeLifecycleHint(root, 5))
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
			name       string
			eventFirst bool
			restart    bool
			failedRead bool
			mover      dispatch.Actor
		}{
			{name: "listing before delivery", mover: nativePerson},
			{name: "listing after restart before delivery", mover: nativePerson, restart: true},
			{name: "control event before listing", mover: nativePerson, eventFirst: true},
			{name: "failed read of the authoritative event", mover: nativePerson, failedRead: true},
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
				seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.DeletePlan(ctx, tx, writeChild, 2)
				})
				board.issues = map[string]dispatch.Issue{
					writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress",
						HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
					"CAPTURE-872": {Key: "CAPTURE-872", Project: "CAPTURE", Title: "CAPTURE-872", Status: "in_progress",
						HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
				}
				putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
					Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B", LastDispatchSeq: 1,
					HandedOver: true, HandoutSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				openTree(t, w.pool, "CAPTURE", writeChild)
				seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.StartHandout(ctx, tx, writeChild)
				})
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
						func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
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
				pages := &parentRootListingBoard{eventLogDispatch: board}
				if tc.failedRead {
					pages.failedReads = map[int64]error{1003: errors.New("the event service answered 503")}
				}
				w.dispatch = pages
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1002, Revision: 2, ParentChanged: true}); err != nil {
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
				wantResume := !tc.failedRead && tc.mover.Kind == "user"
				if !tc.eventFirst && wantResume {
					drainFixtureRank(t, w.pool, w.admission, w.dispatch, w.handlers...)
					got := readIssue(t, w.pool, writeChild)
					var stopActor string
					var starts int
					if err := w.pool.QueryRow(ctx, `select stop_actor,
						(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start')
						from issues where key = $1`, writeChild).Scan(&stopActor, &starts); err != nil {
						t.Fatal(err)
					}
					id := intake.DispatchEventID(1003)
					taken, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
					if err != nil {
						t.Fatal(err)
					}
					if got.StoppedBy != "" || got.StopSeq != 0 || stopActor != "" || got.Generation != 2 || got.ReadmittedSeq != 3 ||
						got.LastDispatchSeq != 3 || (got.Parent == nil) != (rawParent.key == "") ||
						got.Parent != nil && *got.Parent != rawParent.key || got.Tree != writeChild || !taken[id] || starts != 1 {
						t.Fatalf("listing did not apply original todo 3 once: issue=%+v actor=%q processed=%t starts=%d",
							got, stopActor, taken[id], starts)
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
					if tc.failedRead {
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
				id := intake.DispatchEventID(1003)
				if wantResume && !taken[id] || tc.failedRead && taken[id] {
					t.Fatalf("first todo processed = %t, resumed=%t deferred=%t", taken[id], wantResume, tc.failedRead)
				}
				if !wantResume && !tc.failedRead {
					if err := queue.reconcile(ctx, nativeLifecycleHint(writeChild, 3)); err != nil {
						t.Fatalf("replay the refused session todo: %v", err)
					}
					list("replayed-session-root-listing")
					again := readIssue(t, w.pool, writeChild)
					var starts int
					if err := w.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1
						and kind = 'supervise' and payload->>'op' = 'start'`, writeChild).Scan(&starts); err != nil {
						t.Fatal(err)
					}
					replayed, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
					if err != nil {
						t.Fatal(err)
					}
					if again.StoppedBy != got.StoppedBy || again.StopSeq != got.StopSeq || again.Generation != 1 ||
						again.ReadmittedSeq != 0 || again.LastDispatchSeq != 3 || again.Tree != writeChild ||
						intake.ParentKey(again.Parent) != rawParent.key || starts != 0 || replayed[id] != taken[id] {
						t.Fatalf("replaying a refused session todo changed its held root: %+v starts=%d processed=%t, previously %t",
							again, starts, replayed[id], taken[id])
					}
				}
			})
		}
	}
}

type parentRootOrderRig struct {
	t        *testing.T
	w        *workflowRuntime
	board    *parentRootListingBoard
	snapshot dispatch.WorkflowSnapshot
	queue    *taskIssueQueue
	ready    chan struct{}
	cancel   context.CancelFunc
}

func newParentRootOrderRig(t *testing.T, events []json.RawMessage) *parentRootOrderRig {
	t.Helper()
	seed := []json.RawMessage{
		nativeStatusMove(writeChild, 1, nativePerson, "in_progress", map[string]any{"parent": writeRoot}),
		nativeStatusMove(writeChild, 2, nativePerson, "backlog", map[string]any{"parent": writeRoot}),
	}
	w, board, _ := writeBoard(t, "backlog", 2, append(seed, events...), nil)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.DeletePlan(ctx, tx, writeChild, 2)
	})
	board.issues = map[string]dispatch.Issue{
		writeRoot:     {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress", LastSeq: 1, HandedOver: true, ResolvedRepo: "acme/widgets"},
		"CAPTURE-872": {Key: "CAPTURE-872", Project: "CAPTURE", Title: "CAPTURE-872", Status: "in_progress", LastSeq: 1, HandedOver: true, ResolvedRepo: "acme/widgets"},
	}
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
		Parent: new(writeRoot), Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B",
		LastDispatchSeq: 2, HandedOver: true, HandoutSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	openTree(t, w.pool, "CAPTURE", writeChild)
	if _, err := w.pool.Exec(t.Context(), `update issues set stopped_by = key, stop_actor = $2, stop_seq = 2 where key = $1`,
		writeChild, record.StopActorOf(nativePerson.Kind, nativePerson.ID, false)); err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.StartHandout(ctx, tx, writeChild); err != nil {
			return err
		}
		return records.ConfirmNeverMerged(ctx, tx, writeChild)
	})
	r := &parentRootOrderRig{t: t, w: w, board: &parentRootListingBoard{eventLogDispatch: board},
		snapshot: dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Labeled: true, Status: "backlog", Revision: 2}}
	w.dispatch = r.board
	r.reconstruct()
	return r
}

func parentRootOrderMove(seq int64, actor dispatch.Actor, status, parent string, changed ...string) json.RawMessage {
	return nativeStatusMove(writeChild, seq, actor, status, map[string]any{"parent": record.ParentOf(parent), "rank": "B", "changed": changed})
}

func (r *parentRootOrderRig) reconstruct() {
	r.t.Helper()
	if r.cancel != nil {
		r.cancel()
		r.drain()
	}
	r.w.engine = workflow.New(r.w.records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	r.w.admission = admit.New(r.w.records, r.w.engine, 2, "CAPTURE", quietLogger())
	q, err := newTaskIssueQueue(r.w, nativeRecoverySnapshots{snapshot: &r.snapshot},
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		r.t.Fatal(err)
	}
	life, cancel := context.WithCancel(r.t.Context())
	r.cancel, r.ready, r.queue = cancel, make(chan struct{}), q
	r.t.Cleanup(cancel)
	q.life, q.ready = life, r.ready
	q.lifecycleHandlers = admit.Handlers(r.w.records, "CAPTURE", r.w.engine, r.w.admission)
	r.w.handlers, r.w.taskIssues, r.w.life = q.lifecycleHandlers, q, life
}

func (r *parentRootOrderRig) show(seq int64) {
	r.t.Helper()
	raw, found, err := storedEvent(r.board.logs[writeChild], writeChild, 1000+seq)
	if err != nil || !found {
		r.t.Fatalf("show revision %d: found=%t error=%v", seq, found, err)
	}
	fact, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, raw)
	if err != nil {
		r.t.Fatal(err)
	}
	issue := fact.(intake.DispatchIssue)
	r.snapshot.Revision, r.snapshot.Status, r.snapshot.Labeled = seq, issue.Status, issue.HandedOver
	r.snapshot.Admission.Eligible = r.snapshot.Open && r.snapshot.Labeled && !record.OutOfWorkflow(issue.Status)
	for i := range r.board.listed {
		if r.board.listed[i].Key == writeChild {
			r.board.listed[i].Status, r.board.listed[i].LastSeq, r.board.listed[i].Parent = issue.Status, seq, record.ParentOf(issue.Parent)
			r.board.listed[i].HandedOver = issue.HandedOver
		}
	}
	r.board.issues[writeChild] = dispatch.Issue{Key: writeChild, Project: "CAPTURE", Title: writeChild, Status: issue.Status,
		Parent: record.ParentOf(issue.Parent), Rank: "B", HandedOver: issue.HandedOver, LastSeq: seq, ResolvedRepo: "acme/widgets"}
}

func (r *parentRootOrderRig) deliver(seq int64) error {
	r.t.Helper()
	raw, found, err := storedEvent(r.board.logs[writeChild], writeChild, 1000+seq)
	if err != nil || !found {
		r.t.Fatalf("deliver revision %d: found=%t error=%v", seq, found, err)
	}
	var event struct {
		Payload struct {
			Changed []string `json:"changed"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		r.t.Fatal(err)
	}
	return r.queue.reconcile(r.t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1000 + seq, Revision: seq,
		Lifecycle: slices.Contains(event.Payload.Changed, "status"), ParentChanged: slices.Contains(event.Payload.Changed, "parent")})
}

func (r *parentRootOrderRig) listingRead() {
	r.t.Helper()
	var summary dispatch.IssueSummary
	for _, listed := range r.board.listed {
		if listed.Key == writeChild {
			summary = listed
		}
	}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatal(err)
	}
}

func (r *parentRootOrderRig) listing() {
	r.t.Helper()
	r.listingRead()
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "ordered-root-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *parentRootOrderRig) release() {
	r.t.Helper()
	if r.ready != nil {
		close(r.ready)
		r.ready = nil
	}
	r.drain()
}

func (r *parentRootOrderRig) drain() {
	r.t.Helper()
	testwait.Eventually(r.t, "the ordered root's queued reads to settle", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r *parentRootOrderRig) marks(seq int64) bool {
	r.t.Helper()
	id := intake.DispatchEventID(1000 + seq)
	taken, err := intake.Applied(r.t.Context(), r.w.pool, "dispatch", []string{id})
	if err != nil {
		r.t.Fatal(err)
	}
	return taken[id]
}

func (r *parentRootOrderRig) starts() int {
	r.t.Helper()
	var count int
	if err := r.w.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		writeChild).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *parentRootOrderRig) held(cursor, stop int64, parent string) {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, writeChild)
	var actor string
	if err := r.w.pool.QueryRow(r.t.Context(), `select stop_actor from issues where key = $1`, writeChild).Scan(&actor); err != nil {
		r.t.Fatal(err)
	}
	if got.Tree != writeChild || got.Generation != 1 || got.ReadmittedSeq != 0 || got.StoppedBy != writeChild || got.StopSeq != stop ||
		actor != record.StopActorOf(nativePerson.Kind, nativePerson.ID, false) || got.LastDispatchSeq != cursor ||
		(got.Parent == nil) != (parent == "") || got.Parent != nil && *got.Parent != parent || r.starts() != 0 {
		r.t.Fatalf("held root = %+v actor=%q starts=%d, want original generation, stop %d, cursor %d, parent %q and no start",
			got, actor, r.starts(), stop, cursor, parent)
	}
}

func (r *parentRootOrderRig) resumed(todo, cursor int64, parent string) {
	r.t.Helper()
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "ordered-root-result-"+time.Now().Format(time.RFC3339Nano),
		intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatal(err)
	}
	drainFixtureRank(r.t, r.w.pool, r.w.admission, r.board, r.w.handlers...)
	got := readIssue(r.t, r.w.pool, writeChild)
	var actor string
	if err := r.w.pool.QueryRow(r.t.Context(), `select stop_actor from issues where key = $1`, writeChild).Scan(&actor); err != nil {
		r.t.Fatal(err)
	}
	starts := r.starts()
	if got.Tree != writeChild || got.Generation != 2 || got.ReadmittedSeq != todo || got.StoppedBy != "" || got.StopSeq != 0 || actor != "" ||
		got.LastDispatchSeq != cursor || (got.Parent == nil) != (parent == "") || got.Parent != nil && *got.Parent != parent ||
		!r.marks(todo) || starts != 1 {
		accepted, rank := r.w.admission.RankDecision()
		r.t.Logf("admission=%+v rank accepted=%d decision=%+v members owed=%t handout=%d", r.snapshot.Admission, accepted, rank, got.MembersOwed, got.HandoutSeq)
		r.t.Fatalf("resumed root = %+v actor=%q todo processed=%t starts=%d, want generation 2 from original todo %d, cursor %d, parent %q and one durable start request",
			got, actor, r.marks(todo), starts, todo, cursor, parent)
	}
}

func TestNativeIndependentRootOrderedCatchUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		todoFirst bool
		parent    string
		metadata  bool
		schedule  string
	}{
		{name: "the todo and then the unlink are each delivered in order", todoFirst: true, schedule: "in-order"},
		{name: "the unlink is delivered before the todo that precedes it", todoFirst: true, schedule: "reverse"},
		{name: "a listing shows the unlink and the todo that precedes it", todoFirst: true, schedule: "listing"},
		{name: "the unlink is delivered before the todo, then a restart and a listing", todoFirst: true, schedule: "later-restart"},
		{name: "the unlink and then the todo are each delivered in order", schedule: "in-order"},
		{name: "the todo is delivered before the unlink that precedes it", schedule: "reverse"},
		{name: "a listing shows the todo and the unlink that precedes it", schedule: "listing"},
		{name: "the listing at boot shows the todo and the unlink that precedes it", schedule: "listing-restart"},
		{name: "a move to another parent is delivered before the todo that precedes it", todoFirst: true, parent: "CAPTURE-872", schedule: "reverse"},
		{name: "the todo is delivered before the move to another parent that precedes it", parent: "CAPTURE-872", schedule: "reverse"},
		{name: "a title edit is delivered before the todo that precedes it", todoFirst: true, parent: writeRoot, metadata: true, schedule: "reverse"},
		{name: "a listing shows a title edit and the todo that precedes it", todoFirst: true, parent: writeRoot, metadata: true, schedule: "listing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parentChanged := "parent"
			if tc.metadata {
				parentChanged = "title"
			}
			todo := int64(4)
			events := []json.RawMessage{
				parentRootOrderMove(3, nativePerson, "backlog", tc.parent, parentChanged),
				parentRootOrderMove(4, nativePerson, "todo", tc.parent, "status"),
			}
			if tc.todoFirst {
				todo = 3
				events = []json.RawMessage{
					parentRootOrderMove(3, nativePerson, "todo", writeRoot, "status"),
					parentRootOrderMove(4, nativePerson, "todo", tc.parent, parentChanged),
				}
			}
			r := newParentRootOrderRig(t, events)
			deliver := func(seq int64) {
				t.Helper()
				if err := r.deliver(seq); err != nil {
					t.Fatal(err)
				}
			}
			checkpoint := func() {
				t.Helper()
				if readIssue(t, r.w.pool, writeChild).Generation == 2 {
					r.resumed(todo, 4, tc.parent)
				} else {
					r.held(2, 2, writeRoot)
					if r.marks(todo) || r.marks(4) {
						t.Fatal("the deferred interval marked an original event processed")
					}
				}
			}
			switch tc.schedule {
			case "in-order":
				r.board.logs[writeChild] = r.board.logs[writeChild][:3]
				r.show(3)
				deliver(3)
				if tc.todoFirst {
					r.resumed(3, 3, writeRoot)
				}
				r.board.logs[writeChild] = append(r.board.logs[writeChild], events[1])
				r.show(4)
				deliver(4)
			case "reverse", "later-restart":
				r.show(4)
				deliver(4)
				if tc.todoFirst {
					checkpoint()
				}
				if tc.schedule == "later-restart" {
					r.reconstruct()
					r.listing()
					r.release()
					r.resumed(todo, 4, tc.parent)
				}
				deliver(3)
			case "listing", "listing-restart":
				r.show(4)
				if tc.schedule == "listing-restart" {
					r.reconstruct()
					if err := r.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
						t.Fatal(err)
					}
				} else {
					r.listingRead()
				}
				r.release()
			}
			r.resumed(todo, 4, tc.parent)
			deliver(4)
			deliver(3)
			r.release()
			r.listing()
			r.drain()
			r.reconstruct()
			r.listing()
			r.release()
			r.resumed(todo, 4, tc.parent)
		})
	}
}

func TestNativeIndependentRootOrderedAuthorityBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		actor      dispatch.Actor
		changed    []string
		controller bool
	}{
		{name: "a session's todo resumes nothing until a person's todo", actor: nativeManager, changed: []string{"status"}},
		{name: "a controller's todo resumes nothing until a person's todo", actor: nativeController, changed: []string{"status"}, controller: true},
		{name: "a person's title edit at todo resumes nothing until a person's todo", actor: nativePerson, changed: []string{"title"}},
		{name: "the daemon's own todo that no person asked for resumes nothing until a person's todo",
			actor: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, changed: []string{"status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := parentRootOrderMove(3, tc.actor, "todo", writeRoot, tc.changed...)
			if tc.controller {
				first = nativeStatusMove(writeChild, 3, tc.actor, "todo", map[string]any{"parent": writeRoot, "rank": "B",
					"status_role": "controller", "changed": tc.changed})
			}
			r := newParentRootOrderRig(t, []json.RawMessage{first})
			r.show(3)
			if err := r.deliver(3); err != nil {
				t.Fatal(err)
			}
			r.held(3, 2, writeRoot)
			got := readIssue(t, r.w.pool, writeChild)
			if got.StoppedBy != writeChild || got.StopSeq != 2 || got.Generation != 1 || r.starts() != 0 {
				t.Fatalf("unauthorized observation resumed the root: %+v, starts=%d", got, r.starts())
			}
			var stopActor string
			if err := r.w.pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, writeChild).Scan(&stopActor); err != nil {
				t.Fatal(err)
			}
			if stopActor != record.StopActorOf(nativePerson.Kind, nativePerson.ID, false) || got.ReadmittedSeq != 0 {
				t.Fatalf("refused todo changed stop actor %q or readmission %d", stopActor, got.ReadmittedSeq)
			}
			r.board.logs[writeChild] = append(r.board.logs[writeChild],
				parentRootOrderMove(4, nativePerson, "backlog", writeRoot, "status"),
				parentRootOrderMove(5, nativePerson, "todo", writeRoot, "status"))
			r.show(5)
			if err := r.deliver(5); err != nil {
				t.Fatal(err)
			}
			r.resumed(5, 5, writeRoot)
		})
	}
	t.Run("an unreadable todo and a stop that lands during the replay each spend no event", func(t *testing.T) {
		t.Parallel()
		r := newParentRootOrderRig(t, []json.RawMessage{
			parentRootOrderMove(3, nativePerson, "todo", writeRoot, "status"),
			parentRootOrderMove(4, nativePerson, "todo", "", "parent"),
		})
		r.show(4)
		r.board.missingRead = true
		r.board.missingTodo = true
		_ = r.deliver(4)
		r.held(2, 2, writeRoot)
		if r.marks(3) || r.marks(4) {
			t.Fatal("unreadable authority spent an original event")
		}
		r.board.missingRead = false
		r.board.missingTodo = false
		if err := r.deliver(4); err != nil {
			t.Fatal(err)
		}
		r.resumed(3, 4, "")

		r.board.logs[writeChild] = append(r.board.logs[writeChild],
			parentRootOrderMove(5, nativePerson, "in_progress", "", "status"),
			parentRootOrderMove(6, nativeManager, "backlog", writeRoot, "status", "parent"))
		r.show(6)
		if err := r.deliver(6); err != nil {
			t.Fatal(err)
		}
		before := readIssue(t, r.w.pool, writeChild)
		sessionActor := record.StopActorOf(nativeManager.Kind, nativeManager.ID, false)
		var actor string
		if err := r.w.pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, writeChild).Scan(&actor); err != nil {
			t.Fatal(err)
		}
		if before.Generation != 2 || before.LastDispatchSeq != 6 || before.StoppedBy != writeChild || before.StopSeq != 6 ||
			actor != sessionActor || intake.ParentKey(before.Parent) != writeRoot || r.starts() != 1 {
			t.Fatalf("the later real session park did not establish the race baseline: issue=%+v actor=%q starts=%d", before, actor, r.starts())
		}
		r.board.logs[writeChild] = append(r.board.logs[writeChild],
			parentRootOrderMove(7, nativePerson, "todo", writeRoot, "status"),
			parentRootOrderMove(8, nativePerson, "todo", "", "parent"))
		r.show(8)
		r.board.during = func() {
			if err := store.Transact(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.w.records.MarkStoppedBy(ctx, tx, []string{writeRoot, writeChild}, writeRoot,
					record.StopActorOf(nativePerson.Kind, nativePerson.ID, false))
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.deliver(8); err != nil {
			t.Fatal(err)
		}
		if r.board.during != nil || !r.queue.owesRetry() {
			t.Fatalf("the stale replay did not race and defer a fresh read: armed=%t retry=%t", r.board.during != nil, r.queue.owesRetry())
		}
		assertConcurrentHold := func() {
			t.Helper()
			got := readIssue(t, r.w.pool, writeChild)
			if err := r.w.pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, writeChild).Scan(&actor); err != nil {
				t.Fatal(err)
			}
			if got.Generation != 2 || got.ReadmittedSeq != 3 || got.StoppedBy != writeChild || got.StopSeq != 6 ||
				actor != record.StopActorOf(nativePerson.Kind, nativePerson.ID, false) || got.LastDispatchSeq != 6 ||
				intake.ParentKey(got.Parent) != writeRoot || got.TodoMoveSeq != before.TodoMoveSeq ||
				got.ClosedOnChecksAt != nil || r.marks(7) || r.marks(8) || r.starts() != 1 {
				t.Fatalf("stale prehistory custody was adopted or spent: issue=%+v actor=%q todo=%t parent=%t starts=%d",
					got, actor, r.marks(7), r.marks(8), r.starts())
			}
			var defects int
			if err := r.w.pool.QueryRow(t.Context(), `select count(*) from defects where issue = $1`, writeChild).Scan(&defects); err != nil {
				t.Fatal(err)
			}
			if defects != 0 {
				t.Fatalf("the stale replay retained %d close/result effects", defects)
			}
		}
		assertConcurrentHold()
	})
	t.Run("a park after the todo holds the root when the later unlink is delivered first", func(t *testing.T) {
		t.Parallel()
		r := newParentRootOrderRig(t, []json.RawMessage{
			parentRootOrderMove(3, nativePerson, "todo", writeRoot, "status"),
			parentRootOrderMove(4, nativePerson, "backlog", writeRoot, "status"),
			parentRootOrderMove(5, nativePerson, "backlog", "", "parent"),
		})
		if _, err := r.w.pool.Exec(t.Context(), `update issues set stopped_by = '', stop_actor = '', stop_seq = 0, status = 'in_progress', dispatch_status = 'in_progress' where key = $1`, writeChild); err != nil {
			t.Fatal(err)
		}
		r.show(5)
		if err := r.deliver(5); err != nil {
			t.Fatal(err)
		}
		if err := r.deliver(3); err != nil {
			t.Fatal(err)
		}
		r.held(5, 4, "")
		r.board.logs[writeChild] = append(r.board.logs[writeChild], parentRootOrderMove(6, nativePerson, "todo", "", "status"))
		r.show(6)
		if err := r.deliver(6); err != nil {
			t.Fatal(err)
		}
		r.resumed(6, 6, "")
	})
}

func TestNativeIndependentRootOrderedOwnWriteEntries(t *testing.T) {
	t.Parallel()
	t.Run("a listing recovers the daemon's interrupted todo once", func(t *testing.T) {
		t.Parallel()
		r := newParentRootOrderRig(t, []json.RawMessage{
			parentRootOrderMove(3, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, "todo", writeRoot, "status"),
			parentRootOrderMove(4, nativePerson, "todo", "", "parent"),
		})
		recordOwnWriteIn(t, r.w.pool, record.OwnWriteAsker{Issue: writeChild, ReadingSeq: 2, Status: "todo",
			Requester: record.RequesterPerson, Person: nativePerson.ID, Operation: "listed-ordered-root-todo"})
		r.show(4)
		for pass := range 2 {
			left := r.w.reconcileIssues(t.Context(), "ordered-own-todo-listing", []string{writeChild})
			if left.all || len(left.issues) != 0 {
				t.Fatalf("listing pass %d left issue reconciliation owed: %+v", pass, left)
			}
			r.resumed(3, 4, "")
		}
		var remaining int
		if err := r.w.pool.QueryRow(t.Context(), `select count(*) from own_write_askers where issue = $1`, writeChild).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Fatalf("listing recovery retained %d interrupted askers", remaining)
		}
		r.reconstruct()
		if err := r.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.release()
		r.listing()
		for _, seq := range []int64{4, 3} {
			if err := r.deliver(seq); err != nil {
				t.Fatal(err)
			}
		}
		r.resumed(3, 4, "")
		id := ownWriteCatchUpID(writeChild, 3)
		applied, err := intake.Applied(t.Context(), r.w.pool, catchUpSource, []string{id})
		if err != nil || applied[id] {
			t.Fatalf("listing recovery consumed a synthetic own-write event: processed=%t error=%v", applied[id], err)
		}
	})
	for _, tc := range []struct {
		name   string
		listed bool
	}{
		{name: "a parent edit recovers the daemon's interrupted todo"},
		{name: "a listed todo of the stopped root recovers the daemon's interrupted todo", listed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			t.Run("a readable park before an unavailable page holds the root and spends nothing", func(t *testing.T) {
				events := []json.RawMessage{
					parentRootOrderMove(3, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, "todo", writeRoot, "status"),
					parentRootOrderMove(4, nativePerson, "backlog", writeRoot, "status"),
					parentRootOrderMove(5, nativePerson, "backlog", "", "parent"),
					parentRootOrderMove(6, nativePerson, "backlog", "", "title"),
				}
				for seq := int64(7); seq <= 203; seq++ {
					events = append(events, issueEvent(writeChild, seq, "comment.created", nativePerson, map[string]any{"body": "history"}))
				}
				events = append(events, parentRootOrderMove(204, nativePerson, "backlog", "", "title"))
				r := newParentRootOrderRig(t, events)
				asker := record.OwnWriteAsker{Issue: writeChild, ReadingSeq: 2, Status: "todo",
					Requester: record.RequesterPerson, Person: nativePerson.ID, Operation: "partial-ordered-root-todo"}
				recordOwnWriteIn(t, r.w.pool, asker)
				r.show(204)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					if request.Method != http.MethodGet || request.URL.Path != "/api/v1/issues/"+writeChild+"/events" ||
						request.URL.Query().Get("limit") != "200" {
						t.Errorf("unexpected history request: %s %s", request.Method, request.URL.RequestURI())
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					switch request.URL.Query().Get("after") {
					case "2":
						w.Header().Set("Content-Type", "application/json")
						if err := json.NewEncoder(w).Encode(r.board.logs[writeChild][2:202]); err != nil {
							t.Error(err)
						}
					case "202":
						http.Error(w, "the next own-write history page is unavailable", http.StatusServiceUnavailable)
					default:
						t.Errorf("unexpected history cursor: %s", request.URL.RawQuery)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				t.Cleanup(server.Close)
				r.w.dispatch = &parentRootPagedOwnWriteBoard{Client: r.board,
					history: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)}
				catchUp := func() error {
					if !tc.listed {
						fact, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, r.board.logs[writeChild][203])
						if err != nil {
							t.Fatal(err)
						}
						return r.w.catchUpPendingOwnWrite(t.Context(), fact.(intake.DispatchIssue))
					}
					_, err := r.w.catchUpListedOwnWrites(t.Context(), []dispatch.IssueSummary{summaryOf(r.board.issues[writeChild])})
					return err
				}
				finish := r.w.pool.InFlight().Begin(asker.Operation)
				err := catchUp()
				finish()
				var waiting *intake.RetryLater
				if !tc.listed && !errors.As(err, &waiting) || tc.listed && err != nil {
					t.Fatalf("an active writer did not retain its existing wait: %v", err)
				}
				r.held(2, 2, writeRoot)
				err = catchUp()
				var refusal *dispatch.Error
				if !tc.listed && (!errors.As(err, &refusal) || refusal.Status != http.StatusServiceUnavailable) ||
					tc.listed && err != nil {
					t.Fatalf("own-write catch-up returned %v, want the route's existing later-page failure handling", err)
				}
				r.held(2, 4, writeRoot)
				if r.marks(3) || r.marks(4) || r.marks(5) || r.marks(204) {
					t.Fatalf("own-write recovery spent partial history: marks=%t,%t,%t,%t",
						r.marks(3), r.marks(4), r.marks(5), r.marks(204))
				}
				var pending int
				var reading, landed int64
				var requester string
				if err := r.w.pool.QueryRow(t.Context(), `select count(*), min(reading_seq), min(landed_seq), min(requester)
					from own_write_askers where issue = $1`, writeChild).Scan(&pending, &reading, &landed, &requester); err != nil {
					t.Fatal(err)
				}
				if pending != 1 || reading != 2 || landed != 0 || requester != string(record.RequesterPerson) {
					t.Fatalf("partial history changed interrupted attribution: askers=%d reading=%d landed=%d requester=%q",
						pending, reading, landed, requester)
				}
			})
			r := newParentRootOrderRig(t, []json.RawMessage{parentRootOrderMove(3,
				dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, "todo", writeRoot, "status"),
				parentRootOrderMove(4, nativePerson, "todo", "", "parent")})
			asker := record.OwnWriteAsker{Issue: writeChild, ReadingSeq: 2, Status: "todo", Requester: record.RequesterPerson,
				Person: nativePerson.ID, Operation: "ordered-root-todo"}
			recordOwnWriteIn(t, r.w.pool, asker)
			if r.w.pool.InFlight().Active(asker.Operation) {
				t.Fatal("the interrupted landing still has an active writer")
			}
			r.show(4)
			recover := func() error {
				if !tc.listed {
					return r.queue.applyRootParent(t.Context(), r.snapshot, intake.IssueHint{
						Issue: writeChild, Kind: "issue.updated", Event: 1004, Revision: 4, ParentChanged: true}, r.w.dispatch.IssueEvent)
				}
				got := readIssue(t, r.w.pool, writeChild)
				return r.w.applyStoppedTodo(t.Context(), got, r.board.logs[writeChild], 4)
			}
			unlinkFact, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, r.board.logs[writeChild][len(r.board.logs[writeChild])-1])
			if err != nil {
				t.Fatal(err)
			}
			r.board.missingRead = true
			r.board.missingTodo = true
			if err := r.w.catchUpPendingOwnWrite(t.Context(), unlinkFact.(intake.DispatchIssue)); !errors.Is(err, errTaskRootHistoryPending) {
				t.Fatalf("own-write catch-up on an incomplete interval returned %v, want pending history", err)
			}
			if err := recover(); !errors.Is(err, errTaskRootHistoryPending) {
				t.Fatalf("the assigned recovery entry returned %v without readable todo authority", err)
			}
			r.held(2, 2, writeRoot)
			var pending int
			var reading, landed int64
			var requester string
			if err := r.w.pool.QueryRow(t.Context(), `select count(*), min(reading_seq), min(landed_seq), min(requester)
				from own_write_askers where issue = $1`, writeChild).Scan(&pending, &reading, &landed, &requester); err != nil {
				t.Fatal(err)
			}
			if reading != 2 || landed != 0 || requester != string(record.RequesterPerson) {
				t.Fatalf("the incomplete interval changed interrupted attribution: reading=%d landed=%d requester=%q", reading, landed, requester)
			}
			catchUpID := ownWriteCatchUpID(writeChild, 3)
			before, err := intake.Applied(t.Context(), r.w.pool, catchUpSource, []string{catchUpID})
			if err != nil || pending != 1 || r.marks(3) || r.marks(4) || before[catchUpID] {
				t.Fatalf("unreadable own todo lost its asker or replayability: askers=%d original=%t later=%t synthetic=%t error=%v",
					pending, r.marks(3), r.marks(4), before[catchUpID], err)
			}
			r.board.missingRead = false
			r.board.missingTodo = false
			if err := recover(); err != nil {
				t.Fatal(err)
			}
			got := readIssue(t, r.w.pool, writeChild)
			if got.Generation != 2 || got.ReadmittedSeq != 3 || got.StoppedBy != "" || !r.marks(3) {
				t.Fatalf("the assigned recovery entry did not apply original todo 3: %+v processed=%t", got, r.marks(3))
			}
			r.resumed(3, 4, "")
			var remaining int
			if err := r.w.pool.QueryRow(t.Context(), `select count(*) from own_write_askers where issue = $1`, writeChild).Scan(&remaining); err != nil {
				t.Fatal(err)
			}
			if remaining != 0 {
				t.Fatalf("successful lifecycle application retained %d askers", remaining)
			}
			catchUp, err := intake.Applied(t.Context(), r.w.pool, catchUpSource, []string{catchUpID})
			if err != nil {
				t.Fatal(err)
			}
			if catchUp[catchUpID] {
				t.Fatal("ordered lifecycle recovery also consumed a synthetic own-write event")
			}
		})
	}
}

type parentRootPagedOwnWriteBoard struct {
	dispatch.Client
	history *dispatch.HTTPClient
}

func (b *parentRootPagedOwnWriteBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	return b.history.EventsAfter(ctx, key, after)
}

func (b *parentRootPagedOwnWriteBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	return b.history.EventsPage(ctx, key, after)
}

func TestNativeIndependentRootOrderedClosedHistory(t *testing.T) {
	t.Parallel()
	const parked = "a closed period with no todo after it stays unsettled"
	const missingFailure = "an unavailable failure keeps the closed period from settling"
	const failedReads = "a failed history read and a failed todo read each keep the closed period from settling"
	for _, name := range []string{parked, missingFailure, failedReads} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const retained, retracted = "44bd3c8a-265d-4a38-9331-f85e15c5f301", "44bd3c8a-265d-4a38-9331-f85e15c5f302"
			result := func(seq int64, kind, receipt string) json.RawMessage {
				return issueEvent(writeChild, seq, kind, nativePerson, map[string]any{"issue": writeChild, "check_issue": writeChild,
					"result_id": receipt, "check_block_id": "verify-doc", "verdict": "fail",
					"commit_sha": "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"})
			}
			finalParent := ""
			if name == failedReads {
				finalParent = "CAPTURE-872"
			}
			events := []json.RawMessage{
				parentRootVerifiedClose(writeChild, writeRoot, 3),
				result(4, "result.recorded", retained),
				result(5, "result.recorded", retracted),
				result(6, "result.retracted", retracted),
				parentRootOrderMove(7, nativePerson, "backlog", writeRoot, "status", "closed_at"),
				parentRootOrderMove(8, nativePerson, "backlog", finalParent, "parent"),
				parentRootOrderMove(9, nativePerson, "todo", finalParent, "status"),
			}
			if name == failedReads {
				events[5] = nativeStatusMove(writeChild, 8, nativePerson, "backlog", map[string]any{
					"parent": finalParent, "rank": "B", "changed": []string{"parent", "external_links"},
					"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/8", "kind": "url"}},
				})
				events[6] = nativeStatusMove(writeChild, 9, nativePerson, "todo", map[string]any{
					"parent": finalParent, "rank": "B", "changed": []string{"status", "external_links"},
					"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/9", "kind": "url"}},
				})
			}
			if name == parked {
				events = events[:len(events)-1]
			}
			r := newParentRootOrderRig(t, events)
			if name == failedReads {
				seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.ReplacePullRequestLinks(ctx, tx, writeChild,
						[]record.PullRequestLink{{Issue: writeChild, Repo: "acme/widgets", Number: 8}})
				})
			}
			assertLinks := func() {
				t.Helper()
				if name != failedReads {
					return
				}
				links, err := store.ReadOnly(t.Context(), r.w.pool, "read the recovered root's pull-request links",
					func(ctx context.Context, tx pgx.Tx) ([]record.PullRequestLink, error) {
						return r.w.records.PullRequestLinksOf(ctx, tx, writeChild)
					})
				if err != nil {
					t.Fatal(err)
				}
				if len(links) != 1 || links[0].Repo != "acme/widgets" || links[0].Number != 9 {
					t.Fatalf("the exact recovered todo left stale pull-request links: %+v, want only acme/widgets#9", links)
				}
			}
			revision := int64(9)
			if name == parked {
				revision = 8
			}
			r.show(revision)
			transport := errors.New("the next exact history read lost its transport")
			switch name {
			case parked:
				r.board.pageRead = func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
					if after >= 7 {
						return dispatch.EventPage{}, transport
					}
					return dispatch.EventPage{Events: slices.Clone(r.board.logs[key][2:7]), Last: 7, More: true}, nil
				}
				r.listingRead()
				r.held(2, 7, writeRoot)
				if !r.queue.owesRetry() || r.marks(3) || r.marks(7) || r.marks(revision) {
					t.Fatalf("the parked listing lost its safety hold or retry: retry=%t close=%t park=%t parent=%t",
						r.queue.owesRetry(), r.marks(3), r.marks(7), r.marks(revision))
				}
				if err := r.deliver(revision); !errors.Is(err, transport) {
					t.Fatalf("the readable park's later page failure was hidden: %v", err)
				}
				r.held(2, 7, writeRoot)
				if r.marks(3) || r.marks(7) || r.marks(revision) {
					t.Fatal("the partial history spent close, safety park or parent observation")
				}
				r.board.pageRead = nil
				r.board.missingResult = true
				r.listingRead()
				r.held(2, 7, writeRoot)
				if !r.queue.owesRetry() || r.marks(3) || r.marks(7) || r.marks(revision) {
					t.Fatal("the unresolved parked listing spent its interval or lost its retry")
				}
				_ = r.deliver(revision)
				r.held(2, 7, writeRoot)
				if r.marks(revision) {
					t.Fatal("unresolved closed history spent the parent observation")
				}
				r.board.missingResult = false
				replay := func() {
					t.Helper()
					r.listingRead()
					if err := r.deliver(revision); err != nil {
						t.Fatal(err)
					}
					r.held(2, 7, writeRoot)
					if !r.queue.owesRetry() || r.marks(3) || r.marks(7) || r.marks(revision) {
						t.Fatal("readable history without an eligible todo spent the unsettled interval or lost its retry")
					}
				}
				replay()
				r.reconstruct()
				replay()
				return
			case missingFailure:
				r.board.missingResult = true
				_ = r.deliver(revision)
				r.held(2, 7, writeRoot)
				if r.marks(revision) {
					t.Fatal("unreadable closed history spent the triggering event")
				}
			case failedReads:
				r.board.historyErr = errors.New("the exact closed period is unavailable")
				if err := r.deliver(revision); !errors.Is(err, r.board.historyErr) {
					t.Fatalf("the failed first page returned %v, want the read error", err)
				}
				r.held(2, 2, writeRoot)
				if r.marks(revision) {
					t.Fatal("unreadable closed history spent the triggering event")
				}
				r.board.historyErr = nil
				r.board.failedReads = map[int64]error{1009: transport}
				if err := r.deliver(revision); !errors.Is(err, transport) {
					t.Fatalf("the readable park's later exact-authority failure was hidden: %v", err)
				}
				r.held(2, 7, writeRoot)
				if r.marks(3) || r.marks(7) || r.marks(9) {
					t.Fatal("the unreadable exact todo spent the safety interval")
				}
				r.board.failedReads = nil
			}
			r.board.historyErr = nil
			r.board.missingResult = false
			if err := r.deliver(revision); err != nil {
				t.Fatal(err)
			}
			r.resumed(9, 9, finalParent)
			assertLinks()
			closed := readIssue(t, r.w.pool, writeChild)
			closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
			if closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(closedAt) || !r.marks(3) {
				t.Fatalf("the exact verified close at revision 3 was not retained and processed: close=%v processed=%t",
					closed.ClosedOnChecksAt, r.marks(3))
			}
			var defects []record.Defect
			if err := store.Transact(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				defects, err = r.w.records.Defects(ctx, tx, writeChild)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			open := slices.DeleteFunc(slices.Clone(defects), func(d record.Defect) bool { return !d.Open() })
			if len(open) != 2 || !slices.ContainsFunc(open, func(d record.Defect) bool {
				return d.Kind == record.DefectKindCheck && d.Result == retained && d.Check == "verify-doc" &&
					d.Head == "8d393bec13e211a3d9c8d00b5ea2fa543897ebea" && d.CarriedBy == 2
			}) || !slices.ContainsFunc(open, func(d record.Defect) bool { return d.Kind == record.DefectKindRequest }) ||
				slices.ContainsFunc(defects, func(d record.Defect) bool { return d.Result == retracted && d.Open() }) {
				t.Fatalf("closed-period failures/retractions were not retained exactly: %+v", defects)
			}
			if err := r.deliver(revision); err != nil {
				t.Fatal(err)
			}
			if name == failedReads {
				r.listing()
				r.release()
				r.reconstruct()
				r.listing()
				r.release()
			}
			r.resumed(9, 9, finalParent)
			assertLinks()
		})
	}
}

func TestAnIndependentRootsSafetyHoldLeavesItsSourceFenceForSettledReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		actor      dispatch.Actor
		verifying  bool
		controller bool
		unlabel    bool
	}{
		{name: "a person's park", actor: nativePerson},
		{name: "a session's park", actor: nativeManager},
		{name: "a controller's verification park", actor: dispatch.Actor{Kind: "session", ID: "ses-controller"}, verifying: true, controller: true},
		{name: "a person's label removal", actor: nativePerson, unlabel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, changed := "backlog", "status"
			fields := map[string]any{"parent": writeRoot}
			if tc.unlabel {
				status, changed = "in_progress", "labels"
				fields["labels"] = []string{}
				fields["legion_label_change"] = "removed"
			}
			if tc.controller {
				fields["status_role"] = "controller"
			}
			fields["changed"] = []string{changed}
			park := nativeStatusMove(writeChild, 3, tc.actor, status, fields)
			fields["changed"] = []string{"title"}
			delete(fields, "legion_label_change")
			later := nativeStatusMove(writeChild, 4, tc.actor, status, fields)
			r := newParentRootOrderRig(t, []json.RawMessage{park, later})
			at := phase.Implementing
			if tc.verifying {
				at = phase.Verifying
			}
			putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
				Parent: new(writeRoot), Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B",
				LastDispatchSeq: 2, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			if _, err := r.w.pool.Exec(t.Context(), `update issues set stopped_by = '', stop_actor = '', stop_seq = 0 where key = $1`, writeChild); err != nil {
				t.Fatal(err)
			}
			const descendant = "CAPTURE-874"
			putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: descendant, Tree: writeChild, Project: "CAPTURE", Title: descendant,
				Parent: new(writeChild), Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			r.board.children = map[string][]dispatch.IssueSummary{
				writeChild: {{Key: descendant, Status: "in_progress", Parent: new(writeChild)}},
			}
			r.show(4)
			transport := errors.New("the page after the readable stop failed")
			r.board.pageRead = func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
				if after >= 3 {
					return dispatch.EventPage{}, transport
				}
				return dispatch.EventPage{Events: []json.RawMessage{park}, Last: 3, More: true}, nil
			}
			custody := func(cursor, fence int64) {
				t.Helper()
				got := readIssue(t, r.w.pool, writeChild)
				var actor string
				var suspension, ends, statusWrites int
				var bySeq int64
				if err := r.w.pool.QueryRow(t.Context(), `select stop_actor,
					(select count(*) from outbox where issue = $1 and kind = 'issue_suspend'),
					(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'),
					coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $1), 0),
					(select count(*) from outbox where issue = $1 and kind = 'dispatch_status')
					from issues where key = $1`, writeChild).Scan(&actor, &suspension, &ends, &bySeq, &statusWrites); err != nil {
					t.Fatal(err)
				}
				expectedActor := record.StopActorOf(tc.actor.Kind, tc.actor.ID, tc.controller)
				expectedSuspension := 1
				if tc.verifying {
					expectedSuspension = 0
				}
				expectedStatus, expectedDispatchStatus := "in_progress", "in_progress"
				if cursor == 4 {
					expectedStatus, expectedDispatchStatus = status, status
				}
				if got.StoppedBy != writeChild || got.StopSeq != 3 || got.Generation != 1 || got.LastDispatchSeq != cursor ||
					intake.ParentKey(got.Parent) != writeRoot || actor != expectedActor || bySeq != fence ||
					suspension != expectedSuspension || ends == 0 || got.Status != expectedStatus ||
					got.DispatchStatus != expectedDispatchStatus || statusWrites != 0 {
					t.Fatalf("safety custody = %+v actor=%q fence=%d suspensions=%d end rows=%d status writes=%d, want stop 3, cursor %d, fence %d, %d suspensions and status %s/%s",
						got, actor, bySeq, suspension, ends, statusWrites, cursor, fence, expectedSuspension, expectedStatus, expectedDispatchStatus)
				}
				child := readIssue(t, r.w.pool, descendant)
				var childEnds int
				if err := r.w.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1
					and kind = 'supervise' and payload->>'op' = 'end_session'`, descendant).Scan(&childEnds); err != nil {
					t.Fatal(err)
				}
				r.queue.mu.Lock()
				_, woken := r.queue.issues[descendant]
				r.queue.mu.Unlock()
				if child.StoppedBy != writeChild || childEnds == 0 || !woken {
					t.Fatalf("safety hold left descendant %+v with %d end rows and queued wake=%t", child, childEnds, woken)
				}
			}
			for range 2 {
				if err := r.deliver(4); !errors.Is(err, transport) {
					t.Fatalf("the partial-history attempt returned %v, want its transport error", err)
				}
				custody(2, 0)
				if r.marks(3) || r.marks(4) {
					t.Fatal("the safety hold spent an original event before the history settled")
				}
			}
			r.board.pageRead = nil
			if err := r.deliver(4); err != nil {
				t.Fatal(err)
			}
			if !r.marks(3) {
				t.Fatal("the complete history did not process the original stop")
			}
			if tc.actor == nativeManager {
				custody(4, 0)
			} else {
				custody(4, 3)
			}
		})
	}
}

func TestNativeIndependentRootMaskedParentKeepsOriginalTodo(t *testing.T) {
	t.Parallel()
	r := newParentRootOrderRig(t, nil)
	putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
		Phase: phase.Admitted, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B",
		LastDispatchSeq: 14, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.StartHandout(ctx, tx, writeChild)
	})
	if got := readIssue(t, r.w.pool, writeChild); got.HandoutSeq != 14 || got.Phase != phase.Admitted {
		t.Fatalf("the masked-parent premise has no prior admitted handout at 14: %+v", got)
	}
	if _, err := r.w.pool.Exec(t.Context(), `update issues set stopped_by = key, stop_actor = '', stop_seq = 0 where key = $1`, writeChild); err != nil {
		t.Fatal(err)
	}
	r.board.logs[writeChild] = []json.RawMessage{
		parentRootOrderMove(15, nativePerson, "backlog", "", "title"),
		parentRootOrderMove(16, nativePerson, "backlog", "", "title"),
		parentRootOrderMove(17, nativePerson, "todo", "", "status"),
		parentRootOrderMove(18, nativePerson, "todo", "", "parent"),
	}
	r.show(18)
	if err := r.deliver(17); err != nil {
		t.Fatal(err)
	}
	r.resumed(17, 18, "")
	if err := r.deliver(18); err != nil {
		t.Fatal(err)
	}
	r.release()
	r.listing()
	r.drain()
	r.resumed(17, 18, "")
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
	missingRead   bool
	historyErr    error
	missingResult bool
	missingTodo   bool
	during        func()
	pageRead      func(context.Context, string, int64) (dispatch.EventPage, error)
	failedReads   map[int64]error
	children      map[string][]dispatch.IssueSummary
}

func (b *parentRootListingBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	return b.children[parent], nil
}

func (b *parentRootListingBoard) visible(events []json.RawMessage) []json.RawMessage {
	if !b.missingResult && !b.missingTodo {
		return events
	}
	return slices.DeleteFunc(slices.Clone(events), func(raw json.RawMessage) bool {
		var event struct {
			ID int64 `json:"id"`
		}
		return json.Unmarshal(raw, &event) == nil && (b.missingResult && event.ID == 1004 || b.missingTodo && event.ID == 1003)
	})
}

func (b *parentRootListingBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := b.eventLogDispatch.EventsAfter(ctx, key, after)
	if err != nil {
		return nil, err
	}
	return b.visible(events), nil
}

func (b *parentRootListingBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if during := b.during; during != nil {
		b.during = nil
		during()
	}
	if b.pageRead != nil {
		return b.pageRead(ctx, key, after)
	}
	if b.historyErr != nil {
		return dispatch.EventPage{}, b.historyErr
	}
	page, err := storedEventsPage(key, after, b.logs[key])
	page.Events = b.visible(page.Events)
	return page, err
}

func (b *parentRootListingBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if err := b.failedReads[id]; err != nil {
		return nil, false, err
	}
	if (b.missingRead || b.missingTodo) && id == 1003 || b.missingResult && id == 1004 {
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
