package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
}

func (b *nativeRecoveryBoard) IssueRow(context.Context, string) (dispatch.Issue, error) {
	s := b.snapshot
	return dispatch.Issue{Key: s.Issue, Project: s.Project, Title: s.Issue, Status: s.Status, HandedOver: s.Labeled, LastSeq: s.Revision}, nil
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

// TestANativeStopNoticeLeftUnspentOnAClosedChildStopsTheRunItsReopenStarts gives a child of a root its
// verified close at 2, its own check's failed result at 3, a person's reopen to todo at 4, the root's
// stop notice at 5 and a person's removal of its legion label at 6, and lets only a reload at 6 reach
// the native issue worker. The worker's read of the log before that revision passes the todo and
// leaves the notice unspent, since the record still holds the child closed at 2. The reopen that the
// failed result proves then re-enters the child on its move at 4: the worker's own reopen after that
// read, or a listing pass's reopen that commits after the notice and before the worker reads the
// child again. Either way the record has changed since the read began, and the read for the stop the
// reload shows starts again at the record's new cursor, not where the earlier read ended. The notice
// at 5 came after the move that began the new run, so it stops that run: the child is held by the
// root, with the receipt of the root's stop, and the label removal at 6 leaves that stop. A read that
// went on from 5 would skip the notice, and the label removal would hold the child by itself.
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
		move(6, "issue.updated", "todo", []string{}, []string{"labels"}, map[string]any{"legion_label_change": "removed"}),
	}
	var reopened struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(log[3], &reopened); err != nil {
		t.Fatal(err)
	}
	stored := make(map[int64]json.RawMessage, len(log))
	for i, raw := range log {
		stored[int64(1001+i)] = raw
	}

	for _, tc := range []struct {
		name    string
		listing bool
	}{
		{name: "the worker's own reopen after its read"},
		{name: "a listing pass's reopen between the notice and the worker's next read of the child", listing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
				got.Generation != 1 || got.StoppedBy != "" || applied() {
				t.Fatalf("premise: %s stands at %s/%s at %d, generation %d, stopped by %q, the notice at 5 applied: %t; want it closed at 2, generation 1, unheld, the notice not applied",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.StoppedBy, applied())
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: false, Status: "todo", Revision: 6,
				Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: 6,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1004, Sequence: 4, At: reopened.CreatedAt, Actor: person}}}}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: log}, snapshot: &snapshot}
			engine := workflow.New(bare, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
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

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Revision: 6, Reload: true}); err != nil {
				t.Fatalf("the worker's reload of %s at 6: %v", child, err)
			}
			if tc.listing && !records.fired.Load() {
				t.Fatalf("premise: the listing's reopen of %s did not run between the notice at 5 and the worker's next read of the child", child)
			}
			got := readIssue(t, pool, child)
			if got.Generation != 2 {
				t.Fatalf("premise: %s after the reload stands at %s/%s at %d, generation %d; want generation 2, re-entered on the reopen at 4 that its failed check at 3 proves",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation)
			}
			if got.StoppedBy != root || receipt() != bySeq {
				t.Fatalf("%s after the reload stands at %s/%s, stopped by %q, receipt %d of %s's stop, the notice at 5 applied: %t; want it stopped by %s with receipt %d: the notice at 5 came after the reopen at 4 that began its run",
					child, got.Phase, got.Status, got.StoppedBy, receipt(), root, applied(), root, bySeq)
			}
		})
	}
}

func TestANativeStopNoticeLeftUnspentOnAClosedChildStopsTheRunItsReopenStartsWhenTheLaterEditOnlyChangesTheTitle(t *testing.T) {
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
		move(6, "issue.updated", "todo", labelled, []string{"title"}, nil),
	}
	var reopened struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(log[3], &reopened); err != nil {
		t.Fatal(err)
	}
	stored := make(map[int64]json.RawMessage, len(log))
	for i, raw := range log {
		stored[int64(1001+i)] = raw
	}

	for _, tc := range []struct {
		name    string
		listing bool
	}{
		{name: "the worker's own reopen after its read"},
		{name: "a listing pass's reopen between the notice and the worker's next read of the child", listing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
				got.Generation != 1 || got.StoppedBy != "" || applied() {
				t.Fatalf("premise: %s stands at %s/%s at %d, generation %d, stopped by %q, the notice at 5 applied: %t; want it closed at 2, generation 1, unheld, the notice not applied",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.StoppedBy, applied())
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 6,
				Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: 6,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1004, Sequence: 4, At: reopened.CreatedAt, Actor: person}}}}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{child: log}, snapshot: &snapshot}
			engine := workflow.New(bare, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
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

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Revision: 6, Reload: true}); err != nil {
				t.Fatalf("the worker's reload of %s at 6: %v", child, err)
			}
			if tc.listing && !records.fired.Load() {
				t.Fatalf("premise: the listing's reopen of %s did not run between the notice at 5 and the worker's next read of the child", child)
			}
			got := readIssue(t, pool, child)
			if got.Generation != 2 {
				t.Fatalf("premise: %s after the reload stands at %s/%s at %d, generation %d; want generation 2, re-entered on the reopen at 4 that its failed check at 3 proves",
					child, got.Phase, got.Status, got.LastDispatchSeq, got.Generation)
			}
			if got.StoppedBy != root || receipt() != bySeq {
				t.Fatalf("%s after the reload stands at %s/%s, stopped by %q, receipt %d of %s's stop, the notice at 5 applied: %t; want it stopped by %s with receipt %d: the notice at 5 came after the reopen at 4 that began its run",
					child, got.Phase, got.Status, got.StoppedBy, receipt(), root, applied(), root, bySeq)
			}
		})
	}
}
