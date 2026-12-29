package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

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
