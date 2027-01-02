package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type nativeRecoveryBoard struct {
	*nativeStopBoard
	log      map[string][]json.RawMessage
	snapshot *dispatch.WorkflowSnapshot
	pageErr  error
	walkErr  error
}

func (b *nativeRecoveryBoard) IssueRow(context.Context, string) (dispatch.Issue, error) {
	s := b.snapshot
	return dispatch.Issue{Key: s.Issue, Project: s.Project, Title: s.Issue, Status: s.Status, HandedOver: s.Labeled, LastSeq: s.Revision}, nil
}

func (b *nativeRecoveryBoard) ListChildren(ctx context.Context, issue string) ([]dispatch.IssueSummary, error) {
	if b.walkErr != nil {
		return nil, b.walkErr
	}
	return b.nativeStopBoard.ListChildren(ctx, issue)
}

func (b *nativeRecoveryBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if b.pageErr != nil {
		return dispatch.EventPage{}, b.pageErr
	}
	events := b.log[issue]
	if after >= int64(len(events)) {
		return dispatch.EventPage{Last: after}, nil
	}
	return dispatch.EventPage{Events: events[after:], Last: int64(len(events))}, nil
}

type nativeRecoverySnapshots struct {
	dispatch.TaskIssueClient
	snapshot *dispatch.WorkflowSnapshot
}

func (c nativeRecoverySnapshots) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return *c.snapshot, nil
}

// TestANativeStopTheWorkerMissedIsTakenAtTheSourcesOwnEvent withholds the source's own stop at 2 (a
// controller's backlog of a labelled running root, a session's backlog of it, or a person's removal
// of a running root's legion label) from the native issue worker, which then reads only the later
// title edit at 3. Dispatch's event log proves the stop at 2. The worker must take that stop at its
// own event (R36): the root is marked by itself with its receipt at 2, the open child the stop
// reaches is marked, and the child that took the stop at 2 from its own notice and runs again since
// keeps its run, with no new end row. A move to in_progress at 4, with no authorized todo between,
// leaves the root held. The same holds where the worker first reads the issue after Dispatch already
// shows it back at work with its label (a direct move to in_progress at 3, or a relabel at 3, then a
// title edit at 4): the stop is judged at its own event, not against the later snapshot. A session's
// park is a stop as the controller's is: Dispatch decides who may park an issue, so each park it
// accepted stops work (R36). The stop keeps the actor of its own event, which decides who may clear
// it. The control: the root architect's move of the root to needs_review at 2, a status in the
// Legion lifecycle that is no park, is no stop, and the root and its open child keep running. On
// a labelled root that runs Dispatch tasks, as this native root does, Dispatch lets only the root
// architect's proven session make that move (authorizeRootDisplayStatus), and the event names that
// session.
func TestANativeStopTheWorkerMissedIsTakenAtTheSourcesOwnEvent(t *testing.T) {
	t.Parallel()
	const root, resumed, open = "LEGION-330", "LEGION-331", "LEGION-332"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	labelled := []string{dispatch.LegionLabel}
	event := func(seq int64, actor dispatch.Actor, status string, labels []string, changed []string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": labels,
			"resolved_repo": "acme/widgets", "changed": changed}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(root, seq, "issue.updated", actor, payload)
	}
	for _, tc := range []struct {
		name    string
		stop    json.RawMessage
		back    json.RawMessage
		status  string
		labels  []string
		stopped bool
		actor   string
	}{
		{name: "a controller's backlog of a labelled root", status: "backlog", labels: labelled, stopped: true, actor: record.StopActorController,
			stop: event(2, dispatch.Actor{Kind: "session", ID: "ses-controller"}, "backlog", labelled, []string{"status"},
				map[string]any{"status_role": string(claim.RoleController)}),
			back: event(3, person, "in_progress", labelled, []string{"status"}, nil)},
		{name: "a person's removal of a running root's label", status: "in_progress", labels: []string{}, stopped: true, actor: "user:smoke",
			stop: event(2, person, "in_progress", []string{}, []string{"labels"}, map[string]any{"legion_label_change": "removed"}),
			back: event(3, person, "in_progress", labelled, []string{"labels"}, map[string]any{"legion_label_change": "added"})},
		{name: "a session's backlog of a labelled root", status: "backlog", labels: labelled, stopped: true, actor: "session:ses-other",
			stop: event(2, dispatch.Actor{Kind: "session", ID: "ses-other"}, "backlog", labelled, []string{"status"}, nil),
			back: event(3, person, "in_progress", labelled, []string{"status"}, nil)},
		{name: "control: the root architect's move of the root to needs_review, which is no park", status: "needs_review", labels: labelled,
			stop: event(2, dispatch.Actor{Kind: "session", ID: "ses-root-architect"}, "needs_review", labelled, []string{"status"}, nil),
			back: event(3, person, "in_progress", labelled, []string{"status"}, nil)},
	} {
		for _, late := range []bool{false, true} {
			name := tc.name
			if late {
				name += ", read after a return to work with no todo"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				under := root
				putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
				for _, key := range []string{resumed, open} {
					putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
						Project: "LEGION", Tree: root, Parent: &under, Title: key, Phase: phase.Implementing, Generation: 2, Status: "in_progress",
						DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 3})
				}
				worker := mustClaimToken(t, resumed, claim.RoleImplementer)
				var flow int64
				seed := func(what, sql string, args ...any) {
					t.Helper()
					if _, err := pool.Exec(ctx, sql, args...); err != nil {
						t.Fatalf("seed %s: %v", what, err)
					}
				}
				seed("the receipt of the stop at 2 that "+resumed+" took from its own notice",
					`insert into issue_stops_seen (issue, by_key, by_seq, seen_at) values ($1, $2, 2, now())`, resumed, root)
				seed("the implementer claim of "+resumed+"'s new run", `insert into claims (token, project, tree, issue, role, generation, session,
				session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $3, $4, 2, 'ses-resumed', '/sessions/resumed.jsonl', 'idle', 0, 0, 0, 0)`,
					string(worker), root, resumed, string(claim.RoleImplementer))
				if err := pool.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')
				returning id`, resumed).Scan(&flow); err != nil {
					t.Fatalf("seed the open flow run of %s: %v", resumed, err)
				}
				ends := func() (rows int64) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'end_session'`, resumed).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					return rows
				}
				receipt := func(key string) int64 {
					t.Helper()
					seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+key, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
						return records.StopsSeen(ctx, tx, key)
					})
					if err != nil {
						t.Fatal(err)
					}
					return seen[root].BySeq
				}

				edit := event(3, person, tc.status, tc.labels, []string{"title"}, nil)
				moved := event(4, person, "in_progress", tc.labels, []string{"status"}, nil)
				snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: len(tc.labels) != 0, Status: tc.status, Revision: 3}
				log := []json.RawMessage{event(1, person, "in_progress", labelled, []string{"title"}, nil), tc.stop, edit}
				stored := map[int64]json.RawMessage{1002: tc.stop, 1003: edit, 1004: moved}
				read := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3}
				if late {
					edit = event(4, person, "in_progress", labelled, []string{"title"}, nil)
					snapshot = dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 4}
					log = []json.RawMessage{log[0], tc.stop, tc.back, edit}
					stored = map[int64]json.RawMessage{1002: tc.stop, 1003: tc.back, 1004: edit}
					read = intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4}
				}
				board := &nativeRecoveryBoard{
					nativeStopBoard: &nativeStopBoard{
						events: stored,
						children: map[string][]dispatch.IssueSummary{root: {
							{Key: resumed, Status: "in_progress", Parent: &under}, {Key: open, Status: "in_progress", Parent: &under}}},
					},
					log:      map[string][]json.RawMessage{root: log},
					snapshot: &snapshot,
				}
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				queue := nativeStopQueue(t, pool, records, board, engine)
				queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
				before := ends()

				if err := queue.reconcile(ctx, read); err != nil {
					t.Fatalf("the worker's read of the title edit at %d: %v", read.Revision, err)
				}
				if !tc.stopped {
					if got := readIssue(t, pool, root); got.StoppedBy != "" || !record.InWorkflow(*got) {
						t.Fatalf("control: %s after its architect's move to needs_review and the title edit stands at %s/%s, stopped by %q; want it running, unstopped",
							root, got.Phase, got.Status, got.StoppedBy)
					}
					if got := readIssue(t, pool, open).StoppedBy; got != "" {
						t.Fatalf("control: the open child %s after %s's move to needs_review is stopped by %q, want no stop", open, root, got)
					}
					return
				}
				if got := readIssue(t, pool, root); got.StoppedBy != root || record.InWorkflow(*got) {
					t.Fatalf("%s after the title edit at %d, whose log proves the stop at 2, stands at %s/%s, stopped by %q; want it out of the workflow, stopped by itself",
						root, read.Revision, got.Phase, got.Status, got.StoppedBy)
				}
				if got := receipt(root); got != 2 {
					t.Fatalf("the receipt of %s's own stop holds sequence %d, want 2, the stop's own event", root, got)
				}
				if got := backlogStopActor(t, pool, root); got != tc.actor {
					t.Fatalf("the stop of %s taken at its own event keeps the actor %q, want %q, who made that event", root, got, tc.actor)
				}
				if got := readIssue(t, pool, open).StoppedBy; got != root {
					t.Fatalf("the open child %s is stopped by %q after the stop of %s, want %s", open, got, root, root)
				}
				if got := readIssue(t, pool, resumed); got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 {
					t.Fatalf("the child %s that took the stop at 2 and runs again stands at %s/%s, generation %d, stopped by %q; want its run kept",
						resumed, got.Phase, got.Status, got.Generation, got.StoppedBy)
				}
				var ended bool
				if err := pool.QueryRow(ctx, `select ended_at is not null from flow_runs where id = $1`, flow).Scan(&ended); err != nil || ended {
					t.Fatalf("the flow run of %s's new run ended: %t (%v), want it open", resumed, ended, err)
				}
				if got := ends(); got != before {
					t.Fatalf("end rows of %s after the recovered stop = %d, want %d: it took that stop already", resumed, got, before)
				}
				if late {
					return
				}

				board.log[root] = append(board.log[root], moved)
				snapshot.Status, snapshot.Revision = "in_progress", 4
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4}); err != nil {
					t.Fatalf("the worker's read of the move to in_progress at 4: %v", err)
				}
				if got := readIssue(t, pool, root); got.StoppedBy != root {
					t.Fatalf("%s after a move to in_progress with no authorized todo is stopped by %q, want itself", root, got.StoppedBy)
				}
			})
		}
	}
}

// TestANativeStopNoticeTheWorkerMissedIsAppliedAtItsOwnSequence leaves another project's stop notice
// on a running root's log undelivered, and lets only a later edit or a reload of the root reach the
// issue worker (R45: the first successful read of the issue). The worker must apply the notice found
// in the log after the record's cursor as a delivered one applies: it stops a run that began before
// the notice, once, with the receipt of the source's sequence, and a second read applies nothing
// more. A person's todo after the notice that the worker also missed proves no new run, so the notice
// still ends the old one, and no new run starts on a todo the root cannot reopen on. The inverse: a
// notice written before the root's own move back to todo that opened its current run, read again or
// delivered late, leaves that run alone.
func TestANativeStopNoticeTheWorkerMissedIsAppliedAtItsOwnSequence(t *testing.T) {
	t.Parallel()
	const root, source = "LEGION-340", "OTHER-1"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	labelled := []string{dispatch.LegionLabel}
	edit := func(seq int64, status string, changed ...string) json.RawMessage {
		return issueEvent(root, seq, "issue.updated", person, map[string]any{"key": root, "title": root, "status": status, "rank": "U",
			"labels": labelled, "resolved_repo": "acme/widgets", "changed": changed})
	}
	notice := func(seq int64) json.RawMessage {
		return issueEvent(root, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": 14, "cause": "backlog"})
	}
	for _, tc := range []struct {
		name      string
		recorded  int64
		readmit   int64
		log       []json.RawMessage
		reload    bool
		wantStop  bool
		readAgain bool
		deliver   int64
	}{
		{name: "a notice after the run began stops it once", recorded: 1, log: []json.RawMessage{edit(1, "in_progress", "title"), notice(2), edit(3, "in_progress", "title")},
			wantStop: true, readAgain: true},
		{name: "inverse: a notice before the move that opened the run, read again or delivered late, leaves it running", recorded: 3, readmit: 3,
			log:     []json.RawMessage{edit(1, "in_progress", "title"), notice(2), edit(3, "todo", "status"), edit(4, "in_progress", "status"), edit(5, "in_progress", "title")},
			deliver: 2},
		{name: "a notice before a person's todo the worker also missed still ends the old run", recorded: 1, reload: true,
			log:      []json.RawMessage{edit(1, "in_progress", "title"), notice(2), edit(3, "todo", "status"), edit(4, "in_progress", "status"), edit(5, "in_progress", "title")},
			wantStop: true},
		{name: "control: a notice after the move that opened the run stops it", recorded: 3, readmit: 3,
			log:      []json.RawMessage{edit(1, "in_progress", "title"), edit(2, "backlog", "status"), edit(3, "todo", "status"), notice(4), edit(5, "in_progress", "title")},
			wantStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: tc.recorded, ReadmittedSeq: tc.readmit, HandedOver: true})
			worker := mustClaimToken(t, root, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
				string(worker), root, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", root, err)
			}
			ends := func() (rows int64) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'end_session'`, root).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			receipt := func() int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+root, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, root)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[source].BySeq
			}
			last := int64(len(tc.log))
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: last}
			stored := make(map[int64]json.RawMessage, len(tc.log))
			for i, raw := range tc.log {
				stored[int64(1001+i)] = raw
			}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{root: tc.log}, snapshot: &snapshot}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			read := func() {
				t.Helper()
				hint := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1000 + last, Revision: last}
				if tc.reload {
					hint = intake.IssueHint{Issue: root, Reload: true}
				}
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("the worker's read of %s at %d: %v", root, last, err)
				}
			}
			before := ends()
			read()
			got := readIssue(t, pool, root)
			if !tc.wantStop {
				if got.StoppedBy != "" || !record.InWorkflow(*got) || ends() != before || receipt() != 0 {
					t.Fatalf("%s after the edit at %d stands at %s/%s, stopped by %q, end rows %d (were %d), receipt %d; want its run kept, no end row, no receipt",
						root, last, got.Phase, got.Status, got.StoppedBy, ends(), before, receipt())
				}
				if tc.deliver == 0 {
					return
				}
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: intake.StopReachedEventType, Event: 1000 + tc.deliver, Revision: tc.deliver}); err != nil {
					t.Fatalf("the late delivery of the notice at %d: %v", tc.deliver, err)
				}
				if got := readIssue(t, pool, root); got.StoppedBy != "" || !record.InWorkflow(*got) || ends() != before || receipt() != 0 {
					t.Fatalf("%s after the late delivery of the notice at %d, before its run's move at %d, stands at %s/%s, stopped by %q, end rows %d (were %d), receipt %d; want its run kept",
						root, tc.deliver, tc.readmit, got.Phase, got.Status, got.StoppedBy, ends(), before, receipt())
				}
				return
			}
			if got.StoppedBy != source || record.InWorkflow(*got) || got.Generation != 1 || receipt() != 14 || ends() == before {
				t.Fatalf("%s after the read at %d, whose log holds %s's notice, stands at %s/%s, generation %d, stopped by %q, receipt %d, end rows %d (were %d); want generation 1 stopped by %s at 14, its session ended and no new run",
					root, last, source, got.Phase, got.Status, got.Generation, got.StoppedBy, receipt(), ends(), before, source)
			}
			if !tc.readAgain {
				return
			}
			stopped := ends()
			read()
			if again := ends(); again != stopped || receipt() != 14 || readIssue(t, pool, root).StoppedBy != source {
				t.Fatalf("a second read of %s changed its end rows from %d to %d (receipt %d); want the notice applied once", root, stopped, again, receipt())
			}
		})
	}
	t.Run("snapshot orders a missed Todo before the later ancestor stop", func(t *testing.T) {
		t.Parallel()
		const child, parent = "LEGION-342", "LEGION-341"
		ctx := t.Context()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: parent, Project: "LEGION", Tree: parent, Title: parent,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "U",
			Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress", Generation: 1, HandedOver: true})
		putOutboxIssue(t, pool, records, record.Issue{Key: child, Project: "LEGION", Tree: parent, Parent: new(parent), Title: child,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "V",
			Phase: phase.Done, Status: "backlog", DispatchStatus: "backlog", Generation: 1, HandedOver: true,
			LastDispatchSeq: 2})
		if _, err := pool.Exec(ctx, `update issues set stopped_by = key, stop_seq = 2, stop_actor = 'user:person' where key = $1`, child); err != nil {
			t.Fatal(err)
		}
		last := &report.TaskLifecycleEvent{ID: 1004, Seq: 4, Cause: "backlog", By: parent, BySeq: 14}
		todo := &report.TaskLifecycleEvent{ID: 1003, Seq: 3, By: child, BySeq: 2, ClearsSeq: 2, Status: "todo",
			Actor: report.TaskLifecycleActor{Kind: "user", ID: "person"}, Parent: parent, Labeled: true}
		snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 4,
			Parent:    &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "delegate"},
			Lifecycle: &report.TaskLifecycle{Last: last, Holding: last, HoldSeq: 4, Resumed: todo}}
		board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{}, snapshot: &snapshot, pageErr: errors.New("event pages are unavailable")}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
		if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Revision: snapshot.Revision, Reload: true}); err != nil {
			t.Fatal(err)
		}
		got := readIssue(t, pool, child)
		if got.StoppedBy != parent || got.StopSeq != 4 {
			t.Fatalf("child is held by %q at %d, want %s at 4", got.StoppedBy, got.StopSeq, parent)
		}
		ids := []string{intake.DispatchEventID(1003), intake.DispatchEventID(1004)}
		applied, err := intake.Applied(ctx, pool, "dispatch", ids)
		recovered, readErr := intake.Applied(ctx, pool, taskStopReadSource, ids)
		if err != nil || readErr != nil || !applied[ids[0]] || applied[ids[1]] || !recovered[ids[1]] {
			t.Fatalf("Todo event receipts %v (%v), ancestor stop from the current read %v (%v)", applied, err, recovered, readErr)
		}
	})
}

func TestAReparentedRootRecoversTheStopNamedByDispatch(t *testing.T) {
	t.Parallel()
	const root, parent = "LEGION-344", "LEGION-345"
	const reached, joined = "LEGION-348", "LEGION-349"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Project: "LEGION", Tree: root, Title: root,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "U",
		Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress",
		Generation: 1, LastDispatchSeq: 1, HandedOver: true})
	for _, key := range []string{reached, joined} {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Project: "LEGION", Tree: root, Parent: new(root), Title: key,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "U",
			Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress",
			Generation: 1, LastDispatchSeq: 1, HandedOver: true})
	}
	stop := &report.TaskLifecycleEvent{ID: 1002, Seq: 2, Cause: "backlog", By: root, BySeq: 2, Parent: parent,
		Status: "backlog", Labeled: true, Actor: report.TaskLifecycleActor{Kind: "user", ID: "smoke"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "icebox", Revision: 3,
		Parent:    &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "delegate"},
		Lifecycle: &report.TaskLifecycle{Last: stop, Holding: stop, HoldSeq: 2}}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{}, snapshot: &snapshot,
		pageErr: errors.New("event pages are unavailable"), walkErr: errors.New("the later tree must not choose stop recipients")}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Reload: true}); err != nil {
		t.Fatal(err)
	}
	got := readIssue(t, pool, root)
	if got == nil || got.StoppedBy != root || got.StopSeq != 2 || got.Generation != 1 || record.InWorkflow(*got) {
		t.Fatalf("a reparented root must keep the Backlog hold at sequence 2, not Icebox at 3: %+v", got)
	}
	if got := readIssue(t, pool, joined); got.StoppedBy != "" || !record.InWorkflow(*got) {
		t.Fatalf("the current tree's unnotified member was stopped: %+v", got)
	}
	notice := &report.TaskLifecycleEvent{ID: 1004, Seq: 4, Cause: "backlog", By: root, BySeq: 2}
	snapshot = dispatch.WorkflowSnapshot{Issue: reached, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 5,
		Parent:    &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "delegate"},
		Lifecycle: &report.TaskLifecycle{Last: notice, Holding: notice, HoldSeq: notice.Seq}}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: reached, Reload: true}); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, pool, reached); got.StoppedBy != root || got.StopSeq != notice.Seq || record.InWorkflow(*got) {
		t.Fatalf("the moved recipient did not take its own committed hold: %+v", got)
	}
}

func TestFirstArchitectCannotStartAChildHeldByDispatch(t *testing.T) {
	const child, parent = "LEGION-346", "LEGION-347"
	snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 4,
		Parent: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "delegate"}}
	local := record.Issue{Key: child, Project: "LEGION", Tree: parent, Parent: new(parent), LastDispatchSeq: 3}
	for _, tc := range []struct {
		name string
		life *report.TaskLifecycle
		stop bool
	}{
		{name: "the parent's stop reached the child", life: &report.TaskLifecycle{
			Holding: &report.TaskLifecycleEvent{ID: 1004, Seq: 4, By: parent, BySeq: 8, Cause: "backlog"}, HoldSeq: 4,
		}, stop: true},
		{name: "no standing hold", life: &report.TaskLifecycle{}},
		{name: "an older server supplies no lifecycle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot.Lifecycle = tc.life
			stopped, native, err := firstArchitectAdmissionStopped(t.Context(), nativeRecoverySnapshots{snapshot: &snapshot}, local, time.Time{})
			if err != nil || !native || stopped != tc.stop {
				t.Fatalf("first start: stopped=%t, snapshot read=%t, err=%v; want stopped=%t", stopped, native, err, tc.stop)
			}
		})
	}
}

// TestANativeRecoveryReadThatFailsIsRetriedNotTakenAsEmpty fails the native issue worker's read of
// the issue's log after the record's cursor, while that log holds the controller's backlog of the
// running root that the worker missed. The read must answer its error, so the reconcile is tried
// again, and change nothing: a failed read is no proof that the log holds no stop. Once Dispatch
// answers, the next reconcile takes the stop at its own event.
func TestANativeRecoveryReadThatFailsIsRetriedNotTakenAsEmpty(t *testing.T) {
	t.Parallel()
	const root = "LEGION-370"
	ctx := t.Context()
	person, controller := dispatch.Actor{Kind: "user", ID: "smoke"}, dispatch.Actor{Kind: "session", ID: "ses-controller"}
	labelled := []string{dispatch.LegionLabel}
	event := func(seq int64, actor dispatch.Actor, status string, changed string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": labelled,
			"resolved_repo": "acme/widgets", "changed": []string{changed}}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(root, seq, "issue.updated", actor, payload)
	}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	backlog := event(2, controller, "backlog", "status", map[string]any{"status_role": string(claim.RoleController)})
	edit := event(3, person, "backlog", "title", nil)
	snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 3}
	unreachable := errors.New("Dispatch answered 503 to the read of the events page")
	board := &nativeRecoveryBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: backlog, 1003: edit}},
		log:             map[string][]json.RawMessage{root: {event(1, person, "in_progress", "title", nil), backlog, edit}},
		snapshot:        &snapshot,
		pageErr:         unreachable,
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
	read := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3}

	if err := queue.reconcile(ctx, read); !errors.Is(err, unreachable) {
		t.Fatalf("the worker's read of the title edit at 3 while the events page fails answered %v; want the page's error, so the read is tried again", err)
	}
	if got := readIssue(t, pool, root); got.StoppedBy != "" || !record.InWorkflow(*got) || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the failed read stands at %s/%s, stopped by %q, at %d; want it as before, running at 1", root, got.Phase, got.Status,
			got.StoppedBy, got.LastDispatchSeq)
	}
	board.pageErr = nil
	if err := queue.reconcile(ctx, read); err != nil {
		t.Fatalf("the worker's read of the title edit at 3 once Dispatch answers: %v", err)
	}
	if got := readIssue(t, pool, root); got.StoppedBy != root || record.InWorkflow(*got) {
		t.Fatalf("%s after the read that Dispatch answered stands at %s/%s, stopped by %q; want it out of the workflow, stopped by itself",
			root, got.Phase, got.Status, got.StoppedBy)
	}
}

type logRead struct {
	after  int64
	reader string
	caller string
}

type logReadsBoard struct {
	*nativeRecoveryBoard
	mu    sync.Mutex
	reads []logRead
}

func (b *logReadsBoard) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	read := logRead{after: after}
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		name := path.Base(frame.Function)
		if strings.HasPrefix(name, "intake.") {
			read.reader = name
		} else if read.reader != "" {
			read.caller = name
			break
		}
		if !more {
			break
		}
	}
	b.mu.Lock()
	b.reads = append(b.reads, read)
	b.mu.Unlock()
	return b.nativeRecoveryBoard.EventsPage(ctx, issue, after)
}

// TestANativeStopTakenFromAReadResumesTheReadOfMissedStops withholds two title edits at 2 and 3 and
// a person's backlog at 4 of a running root from the native issue worker, which then reads the root
// where Dispatch already shows the backlog: a reload at 4, the title edit at 3, or a reload with no
// revision. The worker's read of the log for the stops it missed starts at the record's cursor, and
// each later such read in the same reconcile starts where the one before it ended, never again at the
// cursor: after 1 and then after 3 for the reload at 4, after 1 and then after 2 for the title edit
// at 3, and once after 1 for the reload with no revision, whose first read takes the backlog. The
// worker takes the backlog at its own event, with the person as its actor.
func TestANativeStopTakenFromAReadResumesTheReadOfMissedStops(t *testing.T) {
	t.Parallel()
	const root = "LEGION-375"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	event := func(seq int64, status, changed string) json.RawMessage {
		return issueEvent(root, seq, "issue.updated", person, map[string]any{"key": root, "title": root, "status": status, "rank": "U",
			"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{changed}})
	}
	for _, tc := range []struct {
		name   string
		read   intake.IssueHint
		starts []int64
	}{
		{name: "a reload at the revision", read: intake.IssueHint{Issue: root, Revision: 4, Reload: true}, starts: []int64{1, 3}},
		{name: "the title edit at 3", read: intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3}, starts: []int64{1, 2}},
		{name: "a reload with no revision", read: intake.IssueHint{Issue: root, Reload: true}, starts: []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			log := []json.RawMessage{event(1, "in_progress", "title"), event(2, "in_progress", "title"), event(3, "in_progress", "title"),
				event(4, "backlog", "status")}
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 4}
			board := &logReadsBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
				nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: log[1], 1003: log[2], 1004: log[3]}},
				log:             map[string][]json.RawMessage{root: log},
				snapshot:        &snapshot,
			}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

			if err := queue.reconcile(t.Context(), tc.read); err != nil {
				t.Fatalf("the worker's read of %s: %v", tc.name, err)
			}
			if got := readIssue(t, pool, root); got.StoppedBy != root || record.InWorkflow(*got) {
				t.Fatalf("%s after the read stands at %s/%s, stopped by %q; want it out of the workflow, stopped by itself",
					root, got.Phase, got.Status, got.StoppedBy)
			}
			if got := backlogStopActor(t, pool, root); got != "user:smoke" {
				t.Fatalf("the stop of %s taken at its own event keeps the actor %q, want user:smoke, who made the backlog at 4", root, got)
			}
			board.mu.Lock()
			reads := slices.Clone(board.reads)
			board.mu.Unlock()
			var starts []int64
			for _, read := range reads {
				if read.reader == "intake.ReadTaskMissedStops" {
					starts = append(starts, read.after)
				}
			}
			if !slices.Equal(starts, tc.starts) {
				t.Fatalf("the worker read the log of %s for missed stops after %v (all reads %+v); want after %v",
					root, starts, reads, tc.starts)
			}
		})
	}
}

// TestANativeStopTakenFromAReadReadsAgainAStopThatLeftTheRecordAsItWas closes a running root at 2,
// removes its legion label at 3 while it is closed, reopens it to todo at 4 without the label, and
// lets only the title edit at 5 reach the native issue worker. The worker's read of the log before 5
// takes the label removal at 3 as a stop, but at a closed status that stop writes nothing, so the
// record is still as that read found it. The read at 5 shows an open issue without the label that the
// record holds labelled, a stop no delivered event applied. Its read of the log starts again at the
// record's cursor, as a new read of the missed stops does, not where the first read ended: it takes
// the label removal at 3 again, so the read's fact applies after that stop with no second stop
// (applyReadAfterMissedStops), and the root stays unheld at work. A read that went on from 4 would
// miss the stop at 3 and take a new stop from the current facts.
func TestANativeStopTakenFromAReadReadsAgainAStopThatLeftTheRecordAsItWas(t *testing.T) {
	t.Parallel()
	const root = "LEGION-376"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	move := func(seq int64, kind, status string, labels, changed []string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": labels,
			"resolved_repo": "acme/widgets", "changed": changed}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(root, seq, kind, person, payload)
	}
	labelled := []string{dispatch.LegionLabel}
	log := []json.RawMessage{
		move(1, "issue.updated", "in_progress", labelled, []string{"title"}, nil),
		move(2, "issue.closed", record.DoneStatus, labelled, []string{"status", "closed_at"}, map[string]any{"closed_at": closedAt,
			"close": map[string]any{"disposition": "ordinary", "request_id": nil}}),
		move(3, "issue.updated", record.DoneStatus, []string{}, []string{"labels"}, map[string]any{"closed_at": closedAt, "legion_label_change": "removed"}),
		move(4, "issue.updated", "todo", []string{}, []string{"status", "closed_at"}, map[string]any{"closed_at": nil}),
		move(5, "issue.updated", "todo", []string{}, []string{"title"}, nil),
	}
	stored := make(map[int64]json.RawMessage, len(log))
	for i, raw := range log {
		stored[int64(1001+i)] = raw
	}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: false, Status: "todo", Revision: 5}
	board := &logReadsBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
		nativeStopBoard: &nativeStopBoard{events: stored},
		log:             map[string][]json.RawMessage{root: log},
		snapshot:        &snapshot,
	}}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1005, Revision: 5}); err != nil {
		t.Fatalf("the worker's read of the title edit at 5: %v", err)
	}
	if got := readIssue(t, pool, root); got.StoppedBy != "" || !record.InWorkflow(*got) {
		t.Errorf("%s after the read at 5 stands at %s/%s at %d, stopped by %q; want it unheld at work: the label removal at 3, at a closed status, is the stop the read takes, so the read's fact applies with no second stop",
			root, got.Phase, got.Status, got.LastDispatchSeq, got.StoppedBy)
	}
	board.mu.Lock()
	reads := slices.Clone(board.reads)
	board.mu.Unlock()
	var starts []int64
	for _, read := range reads {
		if read.reader == "intake.ReadTaskMissedStops" {
			starts = append(starts, read.after)
		}
	}
	if want := []int64{1, 1}; !slices.Equal(starts, want) {
		t.Errorf("the worker read the log of %s for missed stops after %v (all reads %+v); want after %v: the read for the stop the read at 5 shows starts again at the cursor, since the read before it took a stop",
			root, starts, reads, want)
	}
}

type reopenBeforeTheReadAfterAMissedEvent struct {
	record.Store
	key    string
	reopen func()
	fired  atomic.Bool
}

func (s *reopenBeforeTheReadAfterAMissedEvent) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if key == s.key && s.reopen != nil && readAfterAMissedEvent() && s.fired.CompareAndSwap(false, true) {
		s.reopen()
	}
	return s.Store.Issue(ctx, tx, key)
}

func readAfterAMissedEvent() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "recoverMissedTaskStop.func") {
			return true
		}
		if !more {
			return false
		}
	}
}

// TestANativeStopNoticeLeftUnspentOnAClosedChildStopsTheRunItsReopenStarts gives a child its verified
// close at 2, a failed check at 3, a person's reopen at 4, and its ancestor's stop notice at 5.
// Only the reload at 6 reaches the worker. The notice first reaches a closed generation and
// remains unspent. Whether the worker or a listing recovers the reopen, the next generation must
// commit with that notice's hold, even when the latest edit only changes the child's title.
func TestANativeStopNoticeLeftUnspentOnAClosedChildStopsTheRunItsReopenStarts(t *testing.T) {
	t.Parallel()
	const root, child, bySeq = "LEGION-380", "LEGION-381", 9
	const result, head = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	labelled := []string{dispatch.LegionLabel}
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	move := func(seq int64, kind, status string, labels, changed []string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": child, "title": child, "status": status, "rank": "V", "labels": labels, "parent": root,
			"resolved_repo": "acme/widgets", "changed": changed}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(child, seq, kind, person, payload)
	}
	log := []json.RawMessage{
		move(1, "issue.updated", "in_progress", labelled, []string{"title"}, nil),
		move(2, "issue.closed", record.DoneStatus, labelled, []string{"status", "closed_at"}, map[string]any{"closed_at": closedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}),
		issueEvent(child, 3, "result.recorded", person, map[string]any{"issue": child, "check_issue": child, "result_id": result,
			"check_block_id": "verify-doc", "verdict": "fail", "commit_sha": head}),
		move(4, "issue.updated", "todo", labelled, []string{"status", "closed_at"}, map[string]any{"closed_at": nil}),
		issueEvent(child, 5, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": bySeq, "cause": "backlog"}),
	}
	var reopened struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(log[3], &reopened); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name                string
		listing             bool
		labeled             bool
		spent               bool
		unresolvedArchitect bool
	}{
		{name: "the worker's own reopen after its read"},
		{name: "a listing pass's reopen between the notice and the worker's next read of the child", listing: true},
		{name: "the worker's own reopen followed by a title edit", labeled: true},
		{name: "a listing pass's reopen followed by a title edit", listing: true, labeled: true},
		{name: "a notice already consumed before the reload", labeled: true, spent: true},
		{name: "an unresolved architect start before the verified close", labeled: true, unresolvedArchitect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			last := move(6, "issue.updated", "todo", []string{}, []string{"labels"}, map[string]any{"legion_label_change": "removed"})
			if tc.labeled {
				last = move(6, "issue.updated", "todo", labelled, []string{"title"}, map[string]any{"title": "Retitled child"})
			}
			log := append(slices.Clone(log), last)
			stored := make(map[int64]json.RawMessage, len(log))
			for i, raw := range log {
				stored[int64(1001+i)] = raw
			}
			ctx := t.Context()
			pool, bare := isolatedOutboxPool(t), record.NewStore()
			records := &reopenBeforeTheReadAfterAMissedEvent{Store: bare, key: child}
			under := root
			putOutboxIssue(t, pool, bare, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			holdSlot(t, pool, root)
			openTree(t, pool, "LEGION", root)
			putOutboxIssue(t, pool, bare, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &under, Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt})
			notice := intake.DispatchEventID(1005)
			if tc.spent {
				fact := intake.StopReached{Issue: child, By: root, Seq: 5, BySeq: bySeq, Cause: record.StopBacklog}
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", notice, fact); err != nil {
					t.Fatalf("record the spent notice at 5: %v", err)
				}
			}
			applied := func() bool {
				t.Helper()
				taken, err := intake.Applied(ctx, pool, "dispatch", []string{notice})
				if err != nil {
					t.Fatalf("read whether the notice at 5 is applied: %v", err)
				}
				return taken[notice]
			}
			receipt := func() int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+child, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return bare.StopsSeen(ctx, tx, child)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[root].BySeq
			}
			if got := readIssue(t, pool, child); got.Phase != phase.Done || got.Status != record.DoneStatus || got.LastDispatchSeq != 2 ||
				got.Generation != 1 || got.StoppedBy != "" || applied() != tc.spent {
				t.Fatalf("premise: %s stands at %s/%s at %d, generation %d, stopped by %q, the notice at 5 applied: %t; want it closed at 2, generation 1, unheld, applied: %t",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.StoppedBy, applied(), tc.spent)
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: tc.labeled, Status: "todo", Revision: 6,
				Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: 6,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1004, Sequence: 4, At: reopened.CreatedAt, Actor: person}}}}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: log}, snapshot: &snapshot}
			engine := workflow.New(bare, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			var settlements int
			var settleNow bool
			refused := errors.New("the launcher has not confirmed the prior architect's end")
			if tc.unresolvedArchitect {
				runtimeRecords := projectRecords{Store: bare, project: "LEGION", starts: &queue.work.architectStarts}
				records.Store = runtimeRecords
				queue.lifecycleHandlers = []intake.Handler{
					workflow.New(runtimeRecords, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core),
				}
				if _, err := pool.Exec(ctx, `update issues set phase = 'admitted', status = 'in_progress',
					dispatch_status = 'in_progress', last_dispatch_seq = 1, closed_on_checks_at = null where key = $1`, child); err != nil {
					t.Fatal(err)
				}
				finishStart, err := queue.work.orderArchitectStart(ctx, child, nil)
				if err != nil {
					t.Fatalf("order the child architect start: %v", err)
				}
				architect := exec.CommandContext(ctx, "sleep", "120")
				if err := architect.Start(); err != nil {
					finishStart(nil)
					t.Fatalf("start the scripted child architect: %v", err)
				}
				stopArchitect := func() {
					if architect.ProcessState == nil {
						_ = architect.Process.Kill()
						_ = architect.Wait()
					}
				}
				t.Cleanup(stopArchitect)
				if err := architect.Process.Signal(syscall.Signal(0)); err != nil {
					t.Fatalf("the ordered child architect did not start: %v", err)
				}
				t.Logf("started the scripted architect of %s at PID %d", child, architect.Process.Pid)
				finishStart(func(settleCtx context.Context) error {
					settlements++
					if pg.CommitScoped(settleCtx) {
						return errors.New("the child architect's start was settled before the transaction rolled back")
					}
					if !settleNow {
						return refused
					}
					stopArchitect()
					return nil
				})
				if _, err := pool.Exec(ctx, `update issues set phase = 'done', status = 'done',
					dispatch_status = 'done', last_dispatch_seq = 2, closed_on_checks_at = $2 where key = $1`, child, closedAt); err != nil {
					t.Fatal(err)
				}
				local, err := queue.readTaskIssue(ctx, "read the child with an unresolved architect", child)
				if err != nil || local == nil || local.Phase != phase.Done || local.LastDispatchSeq != 2 || local.ClosedOnChecksAt == nil {
					t.Fatalf("the project records must see the verified-closed child whose architect is unresolved: %+v (%v)", local, err)
				}
			}
			recordChildTodoStopBoundaries(t, pool, child)
			if tc.listing {
				records.reopen = func() {
					if got := readIssue(t, pool, child); got.Phase != phase.Done || got.Generation != 1 || applied() {
						t.Errorf("premise: before the listing's reopen %s stands at %s/%s, generation %d, the notice at 5 applied: %t; want it closed, generation 1, the notice left unspent",
							child, got.Phase, got.Status, got.Generation, applied())
					}
					if _, err := queue.recoverTaskChildTodo(ctx, snapshot, queue.reconcileEventReader().read); err != nil {
						t.Errorf("the listing's reopen of %s: %v", child, err)
					}
					if got := readIssue(t, pool, child); got.Generation != 2 {
						t.Errorf("premise: after the listing's reopen %s stands at %s/%s at %d, generation %d; want generation 2",
							child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation)
					}
				}
			}

			reload := intake.IssueHint{Issue: child, Revision: 6, Reload: true}
			if tc.unresolvedArchitect {
				first := queue.reconcile(ctx, reload)
				if !errors.Is(first, refused) || settlements != 1 {
					t.Errorf("first reload returned %v after %d settlement calls, want the launcher's refusal after one call", first, settlements)
				}
				todo := intake.DispatchEventID(1004)
				if taken, err := intake.Applied(ctx, pool, "dispatch", []string{todo, notice}); err != nil || taken[todo] || taken[notice] {
					t.Fatalf("unsettled architect spent Todo or Stop before rollback: %v (%v)", taken, err)
				}
				if got := readIssue(t, pool, child); got.Generation != 1 || got.StoppedBy != "" || receipt() != 0 {
					t.Fatalf("the unresolved architect left a reopened or held child after the transaction rolled back: %+v", got)
				}
				settleNow = true
			}
			if err := queue.reconcile(ctx, reload); err != nil {
				t.Fatalf("the worker's reload of %s at 6 after %d architect settlements: %v", child, settlements, err)
			}
			if tc.unresolvedArchitect {
				if _, outstanding := queue.work.architectStarts.Load(child); outstanding || settlements != 2 {
					t.Fatalf("the retry left architect start outstanding: %t after %d settlements", outstanding, settlements)
				}
			}
			if tc.listing && !records.fired.Load() {
				t.Fatalf("premise: the listing's reopen of %s did not run between the notice at 5 and the worker's next read of the child", child)
			}
			got := readIssue(t, pool, child)
			if tc.spent {
				if got.Generation != 1 || got.Phase != phase.Done || got.StoppedBy != "" || receipt() != 0 || !applied() {
					t.Fatalf("%s after a consumed notice stands at %s/%s, generation %d, stopped by %q with receipt %d and notice applied: %t",
						child, got.Phase, got.Status, got.Generation, got.StoppedBy, receipt(), applied())
				}
				return
			}
			if got.Generation != 2 {
				t.Fatalf("premise: %s after the reload stands at %s/%s at %d, generation %d; want generation 2, re-entered on the reopen at 4 that its failed check at 3 proves",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation)
			}
			if got.StoppedBy != root || receipt() != bySeq || !applied() {
				t.Fatalf("%s after the reload stands at %s/%s, stopped by %q, receipt %d of %s's stop, the notice at 5 applied: %t; want it stopped by %s with receipt %d: the notice at 5 came after the reopen at 4 that began its run",
					child, got.Phase, got.Status, got.StoppedBy, receipt(), root, applied(), root, bySeq)
			}
			boundaries := readChildTodoStopBoundaries(t, pool, 0)
			if len(boundaries) == 0 || childTodoResumesAt(boundaries, 4, 2) != 0 {
				t.Fatalf("%s must commit generation 2 with the Stop already applied: %+v", child, boundaries)
			}
			if err := queue.reconcile(ctx, reload); err != nil {
				t.Fatalf("duplicate reload of %s at 6: %v", child, err)
			}
			if got := readIssue(t, pool, child); got.Generation != 2 || got.StoppedBy != root || receipt() != bySeq || !applied() {
				t.Fatalf("%s lost its generation or Stop receipt after duplicate reload: %+v", child, got)
			}
		})
	}
}

type delayedChildReopenBoard struct {
	*nativeRecoveryBoard
	todoReads int
}

func (b *delayedChildReopenBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if id == 1004 {
		b.todoReads++
		if b.todoReads == 1 {
			return nil, false, &dispatch.TransientError{Err: errors.New("the first exact read of the child Todo failed")}
		}
	}
	return b.nativeRecoveryBoard.IssueEvent(ctx, key, id)
}

func TestARetriedChildReopenCarriesItsMissedFailureAndCommitsWithItsLaterStop(t *testing.T) {
	t.Parallel()
	const root, child, sourceStop = "LEGION-380", "LEGION-381", 9
	const result, head, check = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea", "verify-doc"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	move := func(seq int64, status string, changed []string) json.RawMessage {
		return nativeStatusMove(child, seq, person, status, map[string]any{"parent": root, "changed": changed})
	}
	events := []json.RawMessage{
		move(1, "in_progress", []string{"title"}),
		issueEvent(child, 2, "issue.closed", person, map[string]any{
			"key": child, "parent": root, "status": record.DoneStatus, "closed_at": closedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
		}),
		issueEvent(child, 3, "result.recorded", person, map[string]any{
			"issue": child, "check_issue": child, "result_id": result, "check_block_id": check, "verdict": "fail", "commit_sha": head,
		}),
		move(4, "todo", []string{"status", "closed_at"}),
		issueEvent(child, 5, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": sourceStop, "cause": "backlog"}),
		move(6, "in_progress", []string{"status"}),
	}
	todo := nativeLifecycleHint(child, 4)
	stop := intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5}
	for _, tc := range []struct {
		name  string
		hints [2]intake.IssueHint
	}{
		{name: "Todo retry before Stop delivery", hints: [2]intake.IssueHint{todo, stop}},
		{name: "Stop delivery before Todo retry", hints: [2]intake.IssueHint{stop, todo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			under := root
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			holdSlot(t, pool, root)
			openTree(t, pool, "LEGION", root)
			putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &under, Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt})
			recordChildTodoStopBoundaries(t, pool, child)

			snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 4,
				Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: 4,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1004, Sequence: 4, At: closedAt.Add(2 * time.Second), Actor: person}}}}
			stored := map[int64]json.RawMessage{1001: events[0], 1002: events[1], 1003: events[2], 1004: events[3]}
			board := &delayedChildReopenBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
				nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: events[:4]}, snapshot: &snapshot,
			}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

			var transient *dispatch.TransientError
			if err := queue.reconcile(ctx, todo); !errors.As(err, &transient) || board.todoReads != 1 {
				t.Fatalf("first delivery must fail on the exact read of Todo 4: reads=%d, err=%v", board.todoReads, err)
			}
			todoID, stopID := intake.DispatchEventID(todo.Event), intake.DispatchEventID(stop.Event)
			failureID := intake.DispatchEventID(1003)
			applied, err := intake.Applied(ctx, pool, "dispatch", []string{failureID, todoID, stopID})
			if err != nil {
				t.Fatal(err)
			}
			before := readIssue(t, pool, child)
			if before.Generation != 1 || before.Phase != phase.Done || before.LastDispatchSeq != 2 || before.StoppedBy != "" ||
				applied[failureID] || applied[todoID] || applied[stopID] || len(readChildTodoStopBoundaries(t, pool, 0)) != 0 {
				t.Fatalf("first delivery must leave the child closed with the check and Todo still missed: issue=%+v, applied=%v", before, applied)
			}

			stored[1005], stored[1006] = events[4], events[5]
			board.log[child] = events
			snapshot.Status, snapshot.Revision = "in_progress", 6
			snapshot.People.Status = dispatch.WorkflowStatus{Value: "in_progress", IssueRevision: 6,
				Changed: &dispatch.WorkflowPeopleSource{EventID: 1006, Sequence: 6, At: closedAt.Add(4 * time.Second), Actor: person}}

			readDefects := func() []record.Defect {
				t.Helper()
				defects, err := store.ReadOnly(ctx, pool, "read the closed child's carried failure", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
					return records.OpenDefects(ctx, tx, child)
				})
				if err != nil {
					t.Fatal(err)
				}
				return defects
			}
			boundaries := func() []childTodoStopBoundary { return readChildTodoStopBoundaries(t, pool, 0) }
			for _, hint := range tc.hints {
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("deliver event at %d while the workflow is at 6: %v", hint.Revision, err)
				}
				defects := readDefects()
				hasFailure := slices.ContainsFunc(defects, func(d record.Defect) bool {
					return d.Kind == record.DefectKindCheck && d.Result == result && d.Check == check && d.Head == head &&
						d.Generation == 1 && d.CarriedBy == 2 && d.ReportedAt.Equal(closedAt.Add(time.Second))
				})
				t.Logf("after delivering %d: committed child states=%+v, carried failed check 3=%t", hint.Revision, boundaries(), hasFailure)
				if hint == todo && !hasFailure {
					t.Errorf("MISS_CHECK_CARRY: the retried Todo must carry failed check 3 into generation 2: defects=%+v", defects)
				}
			}

			commits := boundaries()
			first := slices.IndexFunc(commits, func(c childTodoStopBoundary) bool { return c.Generation == 2 })
			if first < 0 || commits[first].Readmitted != 4 {
				t.Errorf("expected generation 2 at Todo 4: %+v", commits)
			} else if commits[first].HeldBy != root || commits[first].Stop != 5 {
				t.Errorf("UNHELD_REOPEN_COMMIT: generation 2 must commit with the ancestor's Stop 5: %+v", commits)
			}
			seen, err := store.ReadOnly(ctx, pool, "read the receipt of the later stop on the reopened child", func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
				return records.StopsSeen(ctx, tx, child)
			})
			if err != nil {
				t.Fatal(err)
			}
			got := readIssue(t, pool, child)
			if got.Generation != 2 || got.ReadmittedSeq != 4 || got.StoppedBy != root || seen[root].BySeq != sourceStop {
				t.Errorf("after both deliveries, want generation 2 held by %s with receipt %d: issue=%+v, receipts=%+v", root, sourceStop, got, seen)
			}
		})
	}
}

func TestARetriedChildReopenAcrossLaterStatuses(t *testing.T) {
	t.Parallel()
	const root, child, sourceStop = "LEGION-380", "LEGION-381", 9
	const result, head, check = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea", "verify-doc"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	move := func(seq int64, status string, changed []string) json.RawMessage {
		return nativeStatusMove(child, seq, person, status, map[string]any{"parent": root, "changed": changed})
	}
	baseLog := []json.RawMessage{
		move(1, "in_progress", []string{"title"}),
		issueEvent(child, 2, "issue.closed", person, map[string]any{
			"key": child, "parent": root, "status": record.DoneStatus, "closed_at": closedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
		}),
		issueEvent(child, 3, "result.recorded", person, map[string]any{
			"issue": child, "check_issue": child, "result_id": result, "check_block_id": check, "verdict": "fail", "commit_sha": head,
		}),
		move(4, "todo", []string{"status", "closed_at"}),
		issueEvent(child, 5, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": sourceStop, "cause": "backlog"}),
		move(6, "in_progress", []string{"status"}),
	}
	todo := nativeLifecycleHint(child, 4)
	for _, tc := range []struct {
		name, latest                                string
		reopen, newerTodo, ordinary, parkedThenTodo bool
	}{
		{name: "needs_review", latest: "needs_review", reopen: true},
		{name: "backlog", latest: "backlog"},
		{name: "backlog_then_Todo_8", latest: "backlog", parkedThenTodo: true},
		{name: "done_by_person", latest: record.DoneStatus},
		{name: "a_new_ordinary_Todo", latest: "todo", reopen: true, newerTodo: true},
		{name: "ordinary_Todo_of_a_never_closed_child", latest: "in_progress", ordinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := slices.Clone(baseLog)
			events[5] = move(6, tc.latest, []string{"status"})
			if tc.newerTodo {
				events[5] = move(6, "in_progress", []string{"status"})
				events = append(events, move(7, "todo", []string{"status"}))
			}
			if tc.latest == record.DoneStatus {
				events[5] = issueEvent(child, 6, "issue.closed", person, map[string]any{
					"key": child, "parent": root, "status": record.DoneStatus, "closed_at": closedAt.Add(4 * time.Second),
					"labels": []string{dispatch.LegionLabel}, "changed": []string{"status", "closed_at"},
				})
			}
			if tc.ordinary {
				events[1] = move(2, "in_progress", []string{"title"})
				events[2] = issueEvent(child, 3, "comment.created", person, map[string]any{"key": child})
				events[3] = move(4, "todo", []string{"status"})
				events[4] = move(5, "todo", []string{"title"})
			}
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			under := root
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			holdSlot(t, pool, root)
			openTree(t, pool, "LEGION", root)
			seed := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &under, Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt}
			if tc.ordinary {
				seed.Phase, seed.Status, seed.DispatchStatus, seed.ClosedOnChecksAt = phase.Implementing, "in_progress", "in_progress", nil
			}
			putOutboxIssue(t, pool, records, seed)
			recordChildTodoStopBoundaries(t, pool, child)
			{
				for _, sql := range []string{
					`create table child_replay_writes (id bigint generated always as identity, xid bigint, kind text,
					 position bigint, generation bigint, readmitted bigint, held text, status text, mirror text, cursor bigint)`,
					`create function capture_child_replay_write() returns trigger language plpgsql as $$
					begin
					  if TG_TABLE_NAME = 'issues' then
					    insert into child_replay_writes (xid, kind, position, generation, readmitted, held, status, mirror, cursor)
					      values (txid_current(), 'child', new.stop_seq, new.generation, new.readmitted_seq, new.stopped_by,
					        new.status, new.dispatch_status, new.last_dispatch_seq);
					  else
					    insert into child_replay_writes (xid, kind, position) values (txid_current(), 'receipt', new.by_seq);
					  end if;
					  return null;
					end $$`,
					fmt.Sprintf(`create trigger capture_child_replay_write after update on issues for each row when (new.key = '%s')
					  execute function capture_child_replay_write()`, child),
					fmt.Sprintf(`create trigger capture_child_replay_receipt after insert or update on issue_stops_seen for each row
					  when (new.issue = '%s' and new.by_key = '%s') execute function capture_child_replay_write()`, child, root),
					`create table child_fold_facts (id bigint generated always as identity, xid bigint, event text)`,
					`create function capture_child_fold_fact() returns trigger language plpgsql as $$
					  begin
					    insert into child_fold_facts (xid, event) values (txid_current(), new.event_id);
					    return null;
					  end $$`,
					`create trigger capture_child_fold_fact after insert on processed_events for each row
					  when (new.source = 'dispatch') execute function capture_child_fold_fact()`,
				} {
					if _, err := pool.Exec(ctx, sql); err != nil {
						t.Fatal(err)
					}
				}
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 4,
				Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: 4,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1004, Sequence: 4, At: closedAt.Add(2 * time.Second), Actor: person}}}}
			stored := map[int64]json.RawMessage{1001: events[0], 1002: events[1], 1003: events[2], 1004: events[3]}
			board := &delayedChildReopenBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
				nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: events[:4]}, snapshot: &snapshot,
			}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

			var transient *dispatch.TransientError
			if err := queue.reconcile(ctx, todo); !errors.As(err, &transient) || board.todoReads != 1 {
				t.Fatalf("first delivery must fail on the exact read of Todo 4: reads=%d, err=%v", board.todoReads, err)
			}
			todoID, stopID := intake.DispatchEventID(todo.Event), intake.DispatchEventID(1005)
			failureID := intake.DispatchEventID(1003)
			applied, err := intake.Applied(ctx, pool, "dispatch", []string{failureID, todoID, stopID})
			if err != nil {
				t.Fatal(err)
			}
			before := readIssue(t, pool, child)
			if before.Generation != 1 || before.Phase != seed.Phase || before.LastDispatchSeq != 2 || before.StoppedBy != "" ||
				applied[failureID] || applied[todoID] || applied[stopID] || len(readChildTodoStopBoundaries(t, pool, 0)) != 0 {
				t.Fatalf("first delivery must leave the child closed with the check and Todo still missed: issue=%+v, applied=%v", before, applied)
			}

			for i, event := range events[4:] {
				stored[int64(1005+i)] = event
			}
			board.log[child] = events
			revision := int64(len(events))
			snapshot.Status, snapshot.Revision, snapshot.Open = tc.latest, revision, tc.latest != record.DoneStatus
			snapshot.People.Status = dispatch.WorkflowStatus{Value: tc.latest, IssueRevision: revision,
				Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + revision, Sequence: revision,
					At: closedAt.Add(time.Duration(revision-2) * time.Second), Actor: person}}

			readDefects := func() []record.Defect {
				t.Helper()
				defects, err := store.ReadOnly(ctx, pool, "read the closed child's carried failure", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
					return records.OpenDefects(ctx, tx, child)
				})
				if err != nil {
					t.Fatal(err)
				}
				return defects
			}
			boundaries := func() []childTodoStopBoundary { return readChildTodoStopBoundaries(t, pool, 0) }
			for _, hint := range []intake.IssueHint{todo} {
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("deliver event at %d while the workflow is at 6: %v", hint.Revision, err)
				}
				defects := readDefects()
				finalGeneration := readIssue(t, pool, child).Generation
				hasFailure := slices.ContainsFunc(defects, func(d record.Defect) bool {
					return d.Kind == record.DefectKindCheck && d.Result == result && d.Check == check && d.Head == head &&
						d.Generation == 1 && d.CarriedBy == finalGeneration && d.ReportedAt.Equal(closedAt.Add(time.Second))
				})
				t.Logf("after delivering %d: committed child states=%+v, carried failed check 3=%t", hint.Revision, boundaries(), hasFailure)
				if tc.reopen && !hasFailure {
					t.Errorf("MISS_CHECK_CARRY: the exact failed check 3 must be carried into the final generation: defects=%+v", defects)
				}
			}

			commits := boundaries()
			rows, err := pool.Query(ctx, `select format('%s %s %s %s %s %s %s %s %s',
			  xid, kind, position, generation, readmitted, held, status, mirror, cursor)
			  from child_replay_writes order by id`)
			if err != nil {
				t.Fatal(err)
			}
			writes, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("ORDERED_WRITES %q", writes)
			first := slices.IndexFunc(commits, func(c childTodoStopBoundary) bool { return c.Generation == 2 })
			if tc.newerTodo {
				var unsafe int
				if err := pool.QueryRow(ctx, `select count(*) from child_todo_boundaries b
				  where b.generation >= 2 and b.readmitted_seq < 7 and b.held_by = ''
				  and not exists (select 1 from child_replay_writes w where w.xid = b.xid and w.kind = 'receipt' and w.position = $1)`, sourceStop).Scan(&unsafe); err != nil {
					t.Fatal(err)
				}
				if unsafe != 0 {
					t.Errorf("UNHELD_REOPEN_COMMIT: %d committed rows admitted early with no Stop receipt: %+v", unsafe, commits)
				}
				got := readIssue(t, pool, child)
				if len(commits) == 0 || got.Generation != 2 || got.ReadmittedSeq != 7 || got.StoppedBy != "" {
					t.Errorf("LATER_TODO_NOT_TAKEN: exactly one new generation must end unheld at Todo 7: %+v; commits=%+v", got, commits)
				}
				if slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool {
					return c.Generation > 1 && (c.Generation != 2 || c.Readmitted != 7 || c.HeldBy != "")
				}) {
					t.Errorf("INTERMEDIATE_GENERATION: the earlier Todo must not commit: %+v", commits)
				}
			} else if tc.reopen {
				if first < 0 || commits[first].Readmitted != 4 || commits[first].HeldBy != root || commits[first].Stop != 5 {
					t.Errorf("UNHELD_REOPEN_COMMIT: Todo 4 must commit generation 2 with the ancestor Stop 5: %+v", commits)
				}
			} else if tc.ordinary {
				if len(commits) == 0 || slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool { return c.HeldBy != "" || c.Stop != 0 }) {
					t.Errorf("ordinary Todo should apply without any stop: %+v", commits)
				}
			} else if first >= 0 {
				t.Errorf("a retry after a newer park or close must leave the child in its old generation: %+v", commits)
			}

			assertReceipts := func(seqs ...int64) {
				t.Helper()
				ids := make([]string, 0, len(seqs))
				for _, seq := range seqs {
					ids = append(ids, intake.DispatchEventID(1000+seq))
				}
				applied, err := intake.Applied(ctx, pool, "dispatch", ids)
				if err != nil {
					t.Fatal(err)
				}
				if len(ids) != len(applied) {
					t.Errorf("MISSING_FOLD_FACT_RECEIPTS: have %v, want %v", applied, ids)
				}
				var markerTransactions int
				var sharesBoundary bool
				if err := pool.QueryRow(ctx, `with markers as (
				    select distinct on (m.event) m.xid from child_fold_facts m
				    join processed_events e on e.source = 'dispatch' and e.event_id = m.event
				    where m.event = any($1) order by m.event, m.id desc
				  ) select count(distinct xid), exists (select 1 from markers m
				    join child_todo_boundaries b on b.xid = m.xid where b.generation > 1) from markers`, ids).
					Scan(&markerTransactions, &sharesBoundary); err != nil {
					t.Fatal(err)
				}
				if markerTransactions != 1 || !sharesBoundary {
					t.Errorf("NONATOMIC_FOLD_RECEIPTS: receipts used %d transactions, shared new-generation transaction=%t", markerTransactions, sharesBoundary)
				}
			}
			if tc.reopen {
				if tc.newerTodo {
					assertReceipts(3, 7)
				} else {
					assertReceipts(3, 4, 5)
				}
			} else if !tc.ordinary {
				ids := []string{intake.DispatchEventID(1003), intake.DispatchEventID(1004)}
				if applied, err := intake.Applied(ctx, pool, "dispatch", ids); err != nil || len(applied) != 0 {
					t.Errorf("terminal fold must leave its unwritten check and Todo available: applied=%v err=%v", applied, err)
				}
			}
			if tc.parkedThenTodo {
				events = append(events, move(7, "backlog", []string{"title"}), move(8, "todo", []string{"status"}))
				stored[1007], stored[1008] = events[6], events[7]
				board.log[child] = events
				snapshot.Status, snapshot.Revision = "todo", 8
				snapshot.People.Status = dispatch.WorkflowStatus{Value: "todo", IssueRevision: 8,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1008, Sequence: 8, At: closedAt.Add(6 * time.Second), Actor: person}}
				if err := queue.reconcile(ctx, nativeLifecycleHint(child, 8)); err != nil {
					t.Fatal(err)
				}
				if got := readIssue(t, pool, child); got.Generation != 2 || got.ReadmittedSeq != 8 || got.StoppedBy != "" {
					t.Errorf("LATER_TODO_NOT_TAKEN: one generation must start at Todo 8 after the park: %+v", got)
				}
				assertReceipts(3, 8)
				defects := readDefects()
				if !slices.ContainsFunc(defects, func(d record.Defect) bool {
					return d.Kind == record.DefectKindCheck && d.Result == result && d.Check == check && d.Head == head &&
						d.Generation == 1 && d.CarriedBy == 2 && d.ReportedAt.Equal(closedAt.Add(time.Second))
				}) {
					t.Errorf("MISS_CHECK_CARRY: Todo 8 must carry check 3 across the park: %+v", defects)
				}
				before := readIssue(t, pool, child)
				for _, hint := range []intake.IssueHint{todo, {Issue: child, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5}, nativeLifecycleHint(child, 8)} {
					if err := queue.reconcile(ctx, hint); err != nil {
						t.Fatal(err)
					}
				}
				if got := readIssue(t, pool, child); got.Generation != before.Generation || got.ReadmittedSeq != before.ReadmittedSeq || got.StoppedBy != before.StoppedBy {
					t.Errorf("DUPLICATE_FOLD_WRITE: before=%+v after=%+v", before, got)
				}
			}
		})
	}
}

func TestAnOlderHoldDoesNotLoseTheVerifiedClosedChildsFailure(t *testing.T) {
	t.Parallel()
	testOlderHoldDoesNotLoseTheVerifiedClosedChildsFailure(t, false)
}

func TestAFoldProvesThePositionOfAnOlderHoldWithoutASequence(t *testing.T) {
	t.Parallel()
	testOlderHoldDoesNotLoseTheVerifiedClosedChildsFailure(t, true)
}

func testOlderHoldDoesNotLoseTheVerifiedClosedChildsFailure(t *testing.T, unknown bool) {
	t.Helper()
	const root, child = "LEGION-380", "LEGION-381"
	const result, head, check = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea", "verify-doc"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	closedAt := time.Date(2026, 10, 23, 17, 0, 3, 0, time.UTC)
	move := func(seq int64, status string, changed []string) json.RawMessage {
		return nativeStatusMove(child, seq, person, status, map[string]any{"parent": root, "changed": changed})
	}
	events := []json.RawMessage{
		move(1, "in_progress", []string{"title"}),
		issueEvent(child, 2, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": 9, "cause": "backlog"}),
		issueEvent(child, 3, "issue.closed", person, map[string]any{
			"key": child, "parent": root, "status": record.DoneStatus, "closed_at": closedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
		}),
		issueEvent(child, 4, "result.recorded", person, map[string]any{
			"issue": child, "check_issue": child, "result_id": result, "check_block_id": check, "verdict": "fail", "commit_sha": head,
		}),
		move(5, "todo", []string{"status", "closed_at"}),
		move(6, "in_progress", []string{"status"}),
	}
	stored := make(map[int64]json.RawMessage, len(events))
	for i, event := range events {
		stored[int64(1001+i)] = event
	}
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	holdSlot(t, pool, root)
	openTree(t, pool, "LEGION", root)
	under := root
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &under, Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true})
	snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2,
		Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: events}, snapshot: &snapshot}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Event: 1002, Revision: 2, Kind: intake.StopReachedEventType}); err != nil {
		t.Fatal(err)
	}
	if held := readIssue(t, pool, child); held.StoppedBy != root || held.StopSeq != 2 {
		t.Fatalf("the real Stop notice must first hold the child at 2: %+v", held)
	}
	snapshot.Open, snapshot.Status, snapshot.Revision = false, record.DoneStatus, 3
	snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: record.DoneStatus, IssueRevision: 3,
		Changed: &dispatch.WorkflowPeopleSource{EventID: 1003, Sequence: 3, At: closedAt, Actor: person}}}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Event: 1003, Revision: 3, Kind: "issue.closed"}); err != nil {
		t.Fatal(err)
	}
	if closed := readIssue(t, pool, child); closed.StoppedBy != root || closed.StopSeq != 2 || closed.Generation != 1 ||
		closed.Status != record.DoneStatus || closed.Phase != phase.Done || closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(closedAt) {
		t.Fatalf("the real verified Close must retain the older hold before delayed Todo: %+v", closed)
	}
	if unknown {
		if _, err := pool.Exec(ctx, `update issues set stop_seq = 0 where key = $1`, child); err != nil {
			t.Fatal(err)
		}
	}
	snapshot.Open, snapshot.Status, snapshot.Revision = true, "in_progress", 6
	snapshot.People.Status = dispatch.WorkflowStatus{Value: "in_progress", IssueRevision: 6,
		Changed: &dispatch.WorkflowPeopleSource{EventID: 1006, Sequence: 6, At: closedAt.Add(3 * time.Second), Actor: person}}
	if err := queue.reconcile(ctx, nativeLifecycleHint(child, 5)); err != nil {
		t.Fatal(err)
	}
	if reopened := readIssue(t, pool, child); reopened.Generation != 2 || reopened.StoppedBy != "" || reopened.ReadmittedSeq != 5 {
		t.Fatalf("the authorized Todo must clear the older hold and reenter once: %+v", reopened)
	}
	defects, err := store.ReadOnly(ctx, pool, "read the failure carried across the older hold", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return records.OpenDefects(ctx, tx, child)
	})
	if err != nil || !slices.ContainsFunc(defects, func(d record.Defect) bool {
		return d.Kind == record.DefectKindCheck && d.Result == result && d.Head == head && d.Check == check && d.Generation == 1 &&
			d.CarriedBy == 2 && d.ReportedAt.Equal(closedAt.Add(time.Second))
	}) {
		t.Fatalf("MISS_CHECK_CARRY: the held child's reopen must carry the exact verified failure: %+v (%v)", defects, err)
	}
}

func TestALaterStopByTheSameHolderProtectsTheVerifiedClosedChild(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-380", "LEGION-381"
	const result, head, check = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea", "verify-doc"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	closedAt := time.Date(2026, 10, 23, 17, 0, 3, 0, time.UTC)
	move := func(seq int64, status string, changed []string) json.RawMessage {
		return nativeStatusMove(child, seq, person, status, map[string]any{"parent": root, "changed": changed})
	}
	events := []json.RawMessage{
		move(1, "in_progress", []string{"title"}),
		issueEvent(child, 2, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": 9, "cause": "backlog"}),
		issueEvent(child, 3, "issue.closed", person, map[string]any{
			"key": child, "parent": root, "status": record.DoneStatus, "closed_at": closedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
		}),
		issueEvent(child, 4, "result.recorded", person, map[string]any{
			"issue": child, "check_issue": child, "result_id": result, "check_block_id": check, "verdict": "fail", "commit_sha": head,
		}),
		move(5, "todo", []string{"status", "closed_at"}),
		issueEvent(child, 6, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": 10, "cause": "backlog"}),
		move(7, "in_progress", []string{"status"}),
	}
	stored := make(map[int64]json.RawMessage, len(events))
	for i, event := range events {
		stored[int64(1001+i)] = event
	}
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	holdSlot(t, pool, root)
	openTree(t, pool, "LEGION", root)
	under := root
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &under, Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true})
	snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2,
		Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: events}, snapshot: &snapshot}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Event: 1002, Revision: 2, Kind: intake.StopReachedEventType}); err != nil {
		t.Fatal(err)
	}
	if held := readIssue(t, pool, child); held.StoppedBy != root || held.StopSeq != 2 {
		t.Fatalf("the real Stop notice must first hold the child at 2: %+v", held)
	}
	snapshot.Open, snapshot.Status, snapshot.Revision = false, record.DoneStatus, 3
	snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: record.DoneStatus, IssueRevision: 3,
		Changed: &dispatch.WorkflowPeopleSource{EventID: 1003, Sequence: 3, At: closedAt, Actor: person}}}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Event: 1003, Revision: 3, Kind: "issue.closed"}); err != nil {
		t.Fatal(err)
	}
	if closed := readIssue(t, pool, child); closed.StoppedBy != root || closed.StopSeq != 2 || closed.Generation != 1 ||
		closed.Status != record.DoneStatus || closed.Phase != phase.Done || closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(closedAt) {
		t.Fatalf("the real verified Close must retain the older hold before delayed Todo: %+v", closed)
	}
	snapshot.Open, snapshot.Status, snapshot.Revision = true, "in_progress", 7
	snapshot.People.Status = dispatch.WorkflowStatus{Value: "in_progress", IssueRevision: 7,
		Changed: &dispatch.WorkflowPeopleSource{EventID: 1007, Sequence: 7, At: closedAt.Add(4 * time.Second), Actor: person}}
	recordChildTodoStopBoundaries(t, pool, child)
	stop := intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}
	for _, hint := range []intake.IssueHint{stop, nativeLifecycleHint(child, 5), stop} {
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		if got := readIssue(t, pool, child); got.StopSeq != 6 || got.StoppedBy != root || got.Generation != 1 || got.ReadmittedSeq != 0 {
			t.Errorf("LATER_SAME_HOLDER_STOP_LOST: after event %d, want generation 1 held by the later Stop 6: %+v", hint.Revision, got)
		}
	}
	if commits := readChildTodoStopBoundaries(t, pool, 0); len(commits) == 0 || slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool {
		return c.HeldBy != root || c.Generation != 1 || c.Readmitted != 0
	}) {
		t.Errorf("LATER_SAME_HOLDER_STOP_LOST: an earlier Todo affected custody: %+v", commits)
	}
}

// Keep the stop-order table accountable for the lifecycle and notice fields used by intake.
func TestTheChildFoldClassifiesEveryLifecycleAndStopField(t *testing.T) {
	t.Parallel()
	want := map[reflect.Type][]string{
		reflect.TypeFor[intake.TaskIssueLifecycle](): {
			"Actor", "OwnTodo", "ParentChanged", "ParentParked", "Parked", "RemovedLabel", "Reopened", "Resumed", "SessionResume",
		},
		reflect.TypeFor[intake.TaskMissedEvent](): {"Lifecycle", "Notice"},
	}
	for typ, fields := range want {
		var got []string
		for _, field := range reflect.VisibleFields(typ) {
			got = append(got, field.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, fields) {
			t.Errorf("%s changed: review the child fold's Stop and resume orders, fields=%v want=%v", typ, got, fields)
		}
	}
}

const (
	foldEffectsRoot   = "LEGION-380"
	foldEffectsChild  = "LEGION-381"
	foldEffectsResult = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
	foldEffectsHead   = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	foldEffectsCheck  = "verify-doc"
)

type foldEffectsRig struct {
	pool     *store.Pool
	records  *record.Postgres
	queue    *taskIssueQueue
	snapshot *dispatch.WorkflowSnapshot
}

func foldEffectsPerson() dispatch.Actor { return dispatch.Actor{Kind: "user", ID: "smoke"} }

func foldEffectsMove(seq int64, status string, fields map[string]any) json.RawMessage {
	payload := map[string]any{"parent": foldEffectsRoot}
	for key, value := range fields {
		payload[key] = value
	}
	return nativeStatusMove(foldEffectsChild, seq, foldEffectsPerson(), status, payload)
}

func foldEffectsResultEvent(seq int64, kind string) json.RawMessage {
	return issueEvent(foldEffectsChild, seq, kind, foldEffectsPerson(), map[string]any{
		"issue": foldEffectsChild, "check_issue": foldEffectsChild, "result_id": foldEffectsResult,
		"check_block_id": foldEffectsCheck, "verdict": "fail", "commit_sha": foldEffectsHead,
	})
}

func newFoldEffectsRig(t *testing.T, through int64, status string, labeled bool, suffix ...json.RawMessage) foldEffectsRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	events := []json.RawMessage{
		foldEffectsMove(1, "in_progress", map[string]any{"changed": []string{"title"}}),
		issueEvent(foldEffectsChild, 2, "issue.closed", foldEffectsPerson(), map[string]any{
			"key": foldEffectsChild, "parent": foldEffectsRoot, "status": record.DoneStatus, "closed_at": closedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
		}),
		foldEffectsResultEvent(3, "result.recorded"),
		foldEffectsMove(4, "todo", map[string]any{"changed": []string{"status", "closed_at"}}),
	}
	events = append(events, suffix...)
	stored := make(map[int64]json.RawMessage, len(events))
	for i, event := range events {
		stored[int64(1001+i)] = event
	}
	root := foldEffectsRoot
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	holdSlot(t, pool, root)
	openTree(t, pool, "LEGION", root)
	putOutboxIssue(t, pool, records, record.Issue{Key: foldEffectsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: foldEffectsChild, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
		DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt})
	snapshot := &dispatch.WorkflowSnapshot{Issue: foldEffectsChild, Project: "LEGION", Open: status != record.DoneStatus,
		Labeled: labeled, Status: status, Revision: through, Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{foldEffectsChild: events}, snapshot: snapshot}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.work.engine = engine
	queue.client = nativeRecoverySnapshots{snapshot: snapshot}
	recordChildTodoStopBoundaries(t, pool, foldEffectsChild)
	return foldEffectsRig{pool: pool, records: records, queue: queue, snapshot: snapshot}
}

func (r foldEffectsRig) deliver(t *testing.T, hint intake.IssueHint) {
	t.Helper()
	if err := r.queue.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("deliver %s at %d: %v", hint.Kind, hint.Revision, err)
	}
}

func (r foldEffectsRig) applied(t *testing.T, seq int64) bool {
	t.Helper()
	id := intake.DispatchEventID(1000 + seq)
	got, err := intake.Applied(t.Context(), r.pool, "dispatch", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return got[id]
}

func (r foldEffectsRig) openChecks(t *testing.T) []record.Defect {
	t.Helper()
	defects, err := store.ReadOnly(t.Context(), r.pool, "read the child's carried checks", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return r.records.OpenDefects(ctx, tx, foldEffectsChild)
	})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(defects, func(d record.Defect) bool { return d.Kind != record.DefectKindCheck })
}

func TestAChildFoldAccountsForStopsAfterTheLastTodo(t *testing.T) {
	t.Parallel()
	inProgress := foldEffectsMove(5, "in_progress", nil)
	remove := foldEffectsMove(6, "in_progress", map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"})
	add := foldEffectsMove(7, "in_progress", map[string]any{"changed": []string{"labels"}, "legion_label_change": "added"})
	park := foldEffectsMove(6, "backlog", nil)
	managerPark := nativeStatusMove(foldEffectsChild, 6, dispatch.Actor{Kind: "session", ID: "ses-parent"}, "backlog",
		map[string]any{"parent": foldEffectsRoot, "status_role": "managing_parent"})
	resumeDisplay := foldEffectsMove(7, "in_progress", nil)
	unverifiedClose := issueEvent(foldEffectsChild, 6, "issue.closed", foldEffectsPerson(), map[string]any{
		"key": foldEffectsChild, "parent": foldEffectsRoot, "status": record.DoneStatus,
		"closed_at": time.Date(2026, 10, 23, 17, 0, 6, 0, time.UTC),
	})
	for _, tc := range []struct {
		name, status    string
		labeled, missed bool
		history         []json.RawMessage
		todo            int64
		heldBy          string
		parent          string
		unhandled       bool
	}{
		{name: "label removed after Todo, exact event", status: "in_progress", history: []json.RawMessage{inProgress, remove}},
		{name: "label removed after Todo, missed event", status: "in_progress", missed: true, history: []json.RawMessage{inProgress, remove}},
		{name: "label restored, exact event", status: "in_progress", labeled: true, history: []json.RawMessage{inProgress, remove, add}, todo: 4, heldBy: foldEffectsChild},
		{name: "label restored, missed event", status: "in_progress", labeled: true, missed: true, history: []json.RawMessage{inProgress, remove, add}, todo: 4, heldBy: foldEffectsChild},
		{name: "label removed before the last Todo", status: "todo", history: []json.RawMessage{inProgress, remove,
			foldEffectsMove(7, "todo", map[string]any{"labels": []string{}})}, todo: 7},
		{name: "label removed before the last Todo, missed event", status: "todo", missed: true, history: []json.RawMessage{inProgress, remove,
			foldEffectsMove(7, "todo", map[string]any{"labels": []string{}})}, todo: 7},
		{name: "park followed by In Progress", status: "in_progress", labeled: true, history: []json.RawMessage{inProgress, park, resumeDisplay}},
		{name: "parent park followed by In Progress", status: "in_progress", labeled: true, history: []json.RawMessage{inProgress, managerPark, resumeDisplay}},
		{name: "unverified close", status: record.DoneStatus, labeled: true, history: []json.RawMessage{inProgress, unverifiedClose}},
		{name: "unverified close followed by In Progress", status: "in_progress", labeled: true,
			history: []json.RawMessage{inProgress, unverifiedClose, resumeDisplay}},
		{name: "parent changed", status: "in_progress", labeled: true, parent: "LEGION-382", history: []json.RawMessage{inProgress,
			foldEffectsMove(6, "in_progress", map[string]any{"parent": "LEGION-382", "changed": []string{"parent"}})}},
		{name: "ancestor Stop", status: "in_progress", labeled: true, history: []json.RawMessage{inProgress,
			issueEvent(foldEffectsChild, 6, intake.StopReachedEventType, foldEffectsPerson(), map[string]any{"by": foldEffectsRoot, "by_seq": 12, "cause": "backlog"})},
			todo: 4, heldBy: foldEffectsRoot},
		{name: "unhandled event", status: "in_progress", labeled: true, history: []json.RawMessage{inProgress,
			issueEvent(foldEffectsChild, 6, "comment.created", foldEffectsPerson(), map[string]any{"key": foldEffectsChild})},
			todo: 4, unhandled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			through := 4 + int64(len(tc.history))
			r := newFoldEffectsRig(t, through, tc.status, tc.labeled, tc.history...)
			if tc.parent != "" {
				r.snapshot.Parent.Issue = tc.parent
			}
			hint := nativeLifecycleHint(foldEffectsChild, 4)
			if tc.missed {
				hint = intake.IssueHint{Issue: foldEffectsChild, Revision: through, Reload: true}
			}
			r.deliver(t, hint)
			commits := readChildTodoStopBoundaries(t, r.pool, 0)
			t.Logf("child commits=%+v event 6 applied=%t", commits, r.applied(t, 6))
			if tc.todo == 0 {
				if slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool {
					return c.Generation > 1 && (c.HeldBy != foldEffectsChild || c.Stop != 6)
				}) {
					t.Errorf("UNHELD_AFTER_STORED_STOP: %+v", commits)
				}
				if slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool { return c.Generation > 1 }) && !r.applied(t, 6) {
					t.Error("the own Stop must be applied when the fold admits the child")
				}
				if tc.parent != "" || tc.status == record.DoneStatus {
					if r.applied(t, 6) {
						t.Error("MARKED_UNWRITTEN_EFFECT: parent change or unverified close has not been delivered")
					}
				}
				return
			}
			got := readIssue(t, r.pool, foldEffectsChild)
			if got.Generation != 2 || got.ReadmittedSeq != tc.todo || got.StoppedBy != tc.heldBy ||
				slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool {
					return c.Generation > 1 && (c.Generation != 2 || c.Readmitted != tc.todo || c.HeldBy != tc.heldBy)
				}) {
				t.Errorf("expected one generation on Todo %d held by %q: issue=%+v commits=%+v", tc.todo, tc.heldBy, got, commits)
			}
			if tc.heldBy != "" && (!r.applied(t, 6) || got.StopSeq != 6) {
				t.Errorf("Stop 6 must take effect with the new generation: %+v", got)
			}
			if tc.unhandled && r.applied(t, 6) {
				t.Error("MARKED_UNWRITTEN_EFFECT: the fold consumed an event outside its effects")
			}
			r.deliver(t, hint)
			if again := readIssue(t, r.pool, foldEffectsChild); again.Generation != 2 || again.ReadmittedSeq != tc.todo || again.StoppedBy != tc.heldBy {
				t.Errorf("repeated delivery changed the folded admission: %+v", again)
			}
		})
	}
}

func TestAParkedChildFoldLeavesResultDeliveryAvailable(t *testing.T) {
	t.Parallel()
	for _, retract := range []bool{false, true} {
		name := "fresh failure"
		if retract {
			name = "retraction of an open failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			event5 := foldEffectsMove(5, "in_progress", nil)
			if retract {
				event5 = foldEffectsResultEvent(5, "result.retracted")
			}
			park := foldEffectsMove(6, "backlog", nil)
			todo := foldEffectsMove(7, "todo", nil)
			r := newFoldEffectsRig(t, 6, "backlog", true, event5, park, todo)
			if retract {
				if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := r.records.PutDefect(ctx, tx, record.Defect{
						Issue: foldEffectsChild, Generation: 1, Kind: record.DefectKindCheck, Text: "verified check failure",
						Check: foldEffectsCheck, Head: foldEffectsHead, Result: foldEffectsResult,
						ReportedAt: time.Date(2026, 10, 23, 17, 0, 3, 0, time.UTC),
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			r.deliver(t, nativeLifecycleHint(foldEffectsChild, 4))
			if got := readIssue(t, r.pool, foldEffectsChild); got.Generation != 1 {
				t.Fatalf("the parked child still stands in generation 1: %+v", got)
			}
			if retract {
				retraction := intake.IssueHint{Issue: foldEffectsChild, Kind: "result.retracted", Event: 1005, Revision: 5}
				r.deliver(t, retraction)
				r.deliver(t, retraction)
				if checks := r.openChecks(t); len(checks) != 0 || !r.applied(t, 5) {
					t.Errorf("RETRACTION_SWALLOWED: delivering the exact retraction twice leaves %v, applied=%t", checks, r.applied(t, 5))
				}
				return
			}
			if r.applied(t, 3) && len(r.openChecks(t)) == 0 {
				t.Error("MARKED_UNWRITTEN_EFFECT: the terminal fold consumed an unwritten failure")
			}
			t.Logf("park at 6 left the failed check available: result marker=%t open checks=%v", r.applied(t, 3), r.openChecks(t))
			r.snapshot.Revision, r.snapshot.Status = 7, "todo"
			r.deliver(t, nativeLifecycleHint(foldEffectsChild, 7))
			r.deliver(t, nativeLifecycleHint(foldEffectsChild, 7))
			checks := r.openChecks(t)
			t.Logf("later Todo 7 carried checks=%+v", checks)
			if len(checks) != 1 || checks[0].Result != foldEffectsResult || checks[0].CarriedBy != 2 {
				t.Errorf("the later Todo must carry the exact failure once: %+v", checks)
			}
		})
	}
}

func TestTheChildFoldStopsTheOlderTeamBeforeRecoveringTheLatestTodo(t *testing.T) {
	t.Parallel()
	const child, root = foldEffectsChild, foldEffectsRoot
	const ancestorRevision = 9
	stop := intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5}
	oldTodo, newTodo := nativeLifecycleHint(child, 4), nativeLifecycleHint(child, 7)
	for _, tc := range []struct {
		name  string
		first intake.IssueHint
	}{
		{"Todo retry arrives first", oldTodo},
		{"Stop arrives first", stop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newFoldEffectsRig(t, 7, "todo", true,
				issueEvent(child, 5, intake.StopReachedEventType, foldEffectsPerson(),
					map[string]any{"by": root, "by_seq": ancestorRevision, "cause": "backlog"}),
				foldEffectsMove(6, "in_progress", nil),
				foldEffectsMove(7, "todo", nil))
			if _, err := r.pool.Exec(ctx, `update issues set phase = 'implementing', status = 'in_progress',
				dispatch_status = 'in_progress', last_dispatch_seq = 1, closed_on_checks_at = null where key = $1`, child); err != nil {
				t.Fatal(err)
			}
			seedClaim := func(role claim.Role, generation int) {
				t.Helper()
				token := mustClaimToken(t, child, role)
				if _, err := r.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $3, $4, $5, $6, $7, 'idle', 0, 0, 0, 0)`,
					string(token), root, child, string(role), generation, "ses-"+string(role), "/sessions/"+string(role)+".jsonl"); err != nil {
					t.Fatal(err)
				}
			}
			seedClaim(claim.RoleImplementer, 1)
			seedClaim(claim.RoleTester, 1)
			seed := readChildTodoStopBoundaries(t, r.pool, 0)
			if len(seed) != 1 || seed[0].Generation != 1 || seed[0].Cursor != 1 {
				t.Fatalf("premise: the child still records the team that preceded the verified Close: %+v", seed)
			}
			ends := func(generation string) []string {
				t.Helper()
				rows, err := r.pool.Query(ctx, `select payload->>'role' from outbox where issue = $1 and kind = 'supervise'
					and payload->>'generation' = $2 and payload->>'op' = 'end_session' order by payload->>'role'`, child, generation)
				if err != nil {
					t.Fatal(err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			r.deliver(t, tc.first)
			wantEnds := []string{"architect", "implementer", "merger", "planner", "reviewer", "tester"}
			if got := ends("1"); !slices.Equal(got, wantEnds) {
				t.Errorf("OLDER_TEAM_NOT_ENDED: generation 1 end requests = %q, want %q", got, wantEnds)
			}
			commits := readChildTodoStopBoundaries(t, r.pool, seed[0].ID)
			firstNew := slices.IndexFunc(commits, func(c childTodoStopBoundary) bool { return c.Generation > 1 })
			if firstNew < 0 || slices.ContainsFunc(commits[firstNew:], func(c childTodoStopBoundary) bool {
				return c.Generation != 2 || c.Readmitted != 7 || c.HeldBy != ""
			}) {
				t.Fatalf("the only new generation must belong to Todo 7: %+v", commits)
			}
			seen := func() int64 {
				t.Helper()
				got, err := store.ReadOnly(ctx, r.pool, "read the older team's Stop receipt", func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return r.records.StopsSeen(ctx, tx, child)
				})
				if err != nil {
					t.Fatal(err)
				}
				return got[root].BySeq
			}
			if !r.applied(t, 5) || seen() != ancestorRevision {
				t.Errorf("OLDER_STOP_UNRECEIPTED: older live team has event applied=%t, ancestor receipt=%d", r.applied(t, 5), seen())
			}
			seedClaim(claim.RolePlanner, 2)
			for _, hint := range []intake.IssueHint{stop, oldTodo, newTodo, stop} {
				r.deliver(t, hint)
			}
			if got := ends("2"); len(got) != 0 {
				t.Errorf("late Stop 5 queued an end of the team authorized by Todo 7: %q", got)
			}
			if got := ends("1"); !slices.Equal(got, wantEnds) {
				t.Errorf("redelivery changed generation 1 end requests: %q", got)
			}
			if after := readChildTodoStopBoundaries(t, r.pool, commits[len(commits)-1].ID); len(after) != 0 {
				t.Errorf("redelivery changed the committed child: %+v", after)
			}
			if checks := r.openChecks(t); len(checks) != 1 || checks[0].Result != foldEffectsResult || checks[0].CarriedBy != 2 {
				t.Errorf("the earlier failure must be carried into the new generation once: %+v", checks)
			}
			var starts int
			if err := r.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start'`, child).Scan(&starts); err != nil || starts != 0 {
				t.Errorf("recovery and replay queued %d starts: %v", starts, err)
			}
			t.Logf("older team ends=%q, ancestor Stop receipt=%d, replacement ends=%q, committed child=%+v",
				ends("1"), seen(), ends("2"), commits)
		})
	}
}

func TestAChildReopensOnTheTodoAfterReturningToItsParent(t *testing.T) {
	t.Parallel()
	history := []json.RawMessage{
		foldEffectsMove(5, "in_progress", nil),
		foldEffectsMove(6, "in_progress", map[string]any{"parent": "LEGION-382", "changed": []string{"parent"}}),
		foldEffectsMove(7, "in_progress", map[string]any{"changed": []string{"parent"}}),
		foldEffectsMove(8, "todo", nil),
		foldEffectsMove(9, "in_progress", nil),
	}
	for _, tc := range []struct {
		name     string
		notice   int64
		listed   int64
		withFact bool
		held     bool
	}{
		{name: "the Todo notice", notice: 8},
		{name: "the listing after the Todo", listed: 9},
		{name: "the Todo listing reads a later workflow", listed: 8},
		{name: "returning to the parent alone leaves the earlier Todo superseded", notice: 4},
		{name: "the Todo notice with ranges unavailable", notice: 8, withFact: true},
		{name: "the listing after the Todo with ranges unavailable", listed: 9, withFact: true},
		{name: "the Todo listing reads a later workflow with ranges unavailable", listed: 8, withFact: true},
		{name: "the earlier Todo is superseded with ranges unavailable", notice: 4, withFact: true},
		{name: "the earlier Todo leaves its hold when the snapshot names that resume", notice: 4, withFact: true, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			through := int64(9)
			if tc.notice == 4 {
				through = 7
			}
			r := newFoldEffectsRig(t, through, "in_progress", true, history...)
			if tc.withFact {
				board := r.queue.work.dispatch.(*nativeRecoveryBoard)
				board.pageErr = errors.New("issue event ranges unavailable")
				todoSeq := int64(8)
				if through == 7 {
					todoSeq = 4
				}
				r.snapshot.Lifecycle = &report.TaskLifecycle{CloseSeq: 2, Readmission: &report.TaskReadmission{
					Close: &report.TaskLifecycleEventRef{ID: 1002, Seq: 2}, CloseClear: &report.TaskLifecycleEventRef{ID: 1004, Seq: 4},
					Todo: &report.TaskLifecycleEventRef{ID: 1000 + todoSeq, Seq: todoSeq}, ParentChangeSeq: 7,
					Failures: []report.TaskLifecycleEventRef{{ID: 1003, Seq: 3}},
				}}
			}
			if tc.held {
				if _, err := r.pool.Exec(t.Context(), `update issues set stopped_by = key, stop_seq = 1 where key = $1`, foldEffectsChild); err != nil {
					t.Fatal(err)
				}
				actor := report.TaskLifecycleActor{Kind: foldEffectsPerson().Kind, ID: foldEffectsPerson().ID}
				board := r.queue.work.dispatch.(*nativeRecoveryBoard)
				park := foldEffectsMove(1, "backlog", nil)
				board.events[1001], board.log[foldEffectsChild][0] = park, park
				r.snapshot.Lifecycle.Last = &report.TaskLifecycleEvent{ID: 1001, Seq: 1, By: foldEffectsChild, BySeq: 1,
					Status: "backlog", Cause: "backlog", Parent: foldEffectsRoot, Labeled: true, Actor: actor}
				r.snapshot.Lifecycle.Resumed = &report.TaskLifecycleEvent{ID: 1004, Seq: 4, By: foldEffectsChild, BySeq: 1,
					Status: "todo", Parent: foldEffectsRoot, Labeled: true, Actor: actor, ClearsSeq: 1}
			}
			if tc.listed != 0 {
				w := r.queue.work
				w.taskIssues = r.queue
				w.admission = admit.New(r.records, w.engine, 2, "LEGION", quietLogger())
				root, status := foldEffectsRoot, "in_progress"
				if tc.listed == 8 {
					status = "todo"
				}
				listed := []dispatch.IssueSummary{{Key: foldEffectsChild, Title: foldEffectsChild, Parent: &root,
					Rank: "A", HandedOver: true, Status: status, LastSeq: tc.listed, ResolvedRepo: "acme/widgets"}}
				if err := w.reconcileTaskAdmission(t.Context(), listed, false); err != nil {
					t.Fatal(err)
				}
			} else {
				r.deliver(t, nativeLifecycleHint(foldEffectsChild, tc.notice))
			}
			got := readIssue(t, r.pool, foldEffectsChild)
			commits := readChildTodoStopBoundaries(t, r.pool, 0)
			if tc.notice == 4 {
				if got.Generation != 1 || got.ReadmittedSeq != 0 || childTodoResumesAt(commits, 4, 2) != 0 {
					t.Fatalf("returning to the parent makes no new run before an authorized Todo: issue=%+v commits=%+v", got, commits)
				}
				if tc.held && (got.StoppedBy != foldEffectsChild || got.StopSeq != 1 || got.LastDispatchSeq != 2 || r.applied(t, 4)) {
					t.Fatalf("the earlier Todo changed the closed child's hold or cursor: %+v", got)
				}
				return
			}
			admissions := slices.CompactFunc(slices.Clone(commits), func(a, b childTodoStopBoundary) bool {
				return a.Generation == b.Generation
			})
			if got.Generation != 2 || got.ReadmittedSeq != 8 || got.StoppedBy != "" ||
				got.Parent == nil || *got.Parent != foldEffectsRoot || childTodoResumesAt(admissions, 8, 2) != 1 ||
				slices.ContainsFunc(commits, func(c childTodoStopBoundary) bool {
					return c.Generation > 1 && (c.Generation != 2 || c.Readmitted != 8)
				}) {
				t.Fatalf("want exactly one admission on Todo 8 under the restored parent: issue=%+v commits=%+v", got, commits)
			}
			if !r.applied(t, 8) || r.applied(t, 3) {
				t.Fatal("only the new Todo may be settled across the change of parent")
			}
			r.deliver(t, nativeLifecycleHint(foldEffectsChild, 8))
			if again := readIssue(t, r.pool, foldEffectsChild); again.Generation != 2 || again.ReadmittedSeq != 8 {
				t.Fatalf("repeating Todo 8 changed the admission: %+v", again)
			}
		})
	}
}
