package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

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
	row := dispatch.Issue{Key: s.Issue, Project: s.Project, Title: s.Issue, Status: s.Status, HandedOver: s.Labeled, LastSeq: s.Revision}
	if s.Parent != nil {
		row.Parent = &s.Parent.Issue
	}
	return row, nil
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
// controller's backlog of a labelled running root, or a person's removal of a running root's legion
// label) from the native issue worker, which then reads only the later title edit at 3. Dispatch's
// event log proves the stop at 2. The worker must take that stop at its own event (R36): the root is
// marked by itself with its receipt at 2, and the stop keeps the actor of that event, which decides
// who may clear it. The open child the stop reaches is marked, and the child that took the stop at 2
// from its own notice and runs again since keeps its run, with no new end row. A move to in_progress
// at 4, with no authorized todo between, leaves the root held. The same holds where the worker first
// reads the issue after Dispatch already shows it back at work with its label (a direct move to
// in_progress at 3, or a relabel at 3, then a title edit at 4): the stop is judged at its own event,
// not against the later snapshot. Dispatch decides who may park an issue, so each park it accepted
// stops work, a session's too (R36), and a session's park leaves no receipt. The control: the root
// architect's move of the root to needs_review at 2, a status in the Legion lifecycle that is no
// park, is no stop, and the root and its open child keep running. On a labelled root that runs
// Dispatch tasks, as this native root does, Dispatch lets only the root architect's proven session
// make that move (authorizeRootDisplayStatus), and the event names that session.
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
		lost    json.RawMessage
		back    json.RawMessage
		status  string
		labels  []string
		by      string
		actor   string
		stopSeq int64
		receipt int64
	}{
		{name: "a controller's backlog of a labelled root", status: "backlog", labels: labelled, by: root, actor: "controller", stopSeq: 2, receipt: 2,
			lost: event(2, dispatch.Actor{Kind: "session", ID: "ses-controller"}, "backlog", labelled, []string{"status"},
				map[string]any{"status_role": string(claim.RoleController)}),
			back: event(3, person, "in_progress", labelled, []string{"status"}, nil)},
		{name: "a person's removal of a running root's label", status: "in_progress", labels: []string{}, by: root, actor: "user:smoke", stopSeq: 2, receipt: 2,
			lost: event(2, person, "in_progress", []string{}, []string{"labels"}, map[string]any{"legion_label_change": "removed"}),
			back: event(3, person, "in_progress", labelled, []string{"labels"}, map[string]any{"legion_label_change": "added"})},
		{name: "a session's backlog of a labelled root", status: "backlog", labels: labelled, by: root, actor: "session:ses-other", stopSeq: 2,
			lost: event(2, dispatch.Actor{Kind: "session", ID: "ses-other"}, "backlog", labelled, []string{"status"}, nil),
			back: event(3, person, "in_progress", labelled, []string{"status"}, nil)},
		{name: "control: the root architect's move of the root to needs_review, which is no park", status: "needs_review", labels: labelled,
			lost: event(2, dispatch.Actor{Kind: "session", ID: "ses-root-architect"}, "needs_review", labelled, []string{"status"}, nil),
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
				if tc.by != "" {
					seed("the receipt of the stop at 2 that "+resumed+" took from its own notice",
						`insert into issue_stops_seen (issue, by_key, by_seq, seen_at) values ($1, $2, 2, now())`, resumed, root)
				}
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
				stands := func(after int64) {
					t.Helper()
					got, actor, seen := readIssue(t, pool, root), backlogStopActor(t, pool, root), receipt(root)
					if got.StoppedBy != tc.by || got.StopSeq != tc.stopSeq || actor != tc.actor || seen != tc.receipt || record.InWorkflow(*got) != (tc.by == "") {
						t.Fatalf("%s after the read at %d stands at %s/%s, stopped by %q (actor %q) at %d, receipt %d; want stopped by %q (actor %q) at %d, receipt %d, and in the workflow only with no stop",
							root, after, got.Phase, got.Status, got.StoppedBy, actor, got.StopSeq, seen, tc.by, tc.actor, tc.stopSeq, tc.receipt)
					}
				}

				edit := event(3, person, tc.status, tc.labels, []string{"title"}, nil)
				moved := event(4, person, "in_progress", tc.labels, []string{"status"}, nil)
				snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: len(tc.labels) != 0, Status: tc.status, Revision: 3}
				log := []json.RawMessage{event(1, person, "in_progress", labelled, []string{"title"}, nil), tc.lost, edit}
				stored := map[int64]json.RawMessage{1002: tc.lost, 1003: edit, 1004: moved}
				read := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3}
				if late {
					edit = event(4, person, "in_progress", labelled, []string{"title"}, nil)
					snapshot = dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 4}
					log = []json.RawMessage{log[0], tc.lost, tc.back, edit}
					stored = map[int64]json.RawMessage{1002: tc.lost, 1003: tc.back, 1004: edit}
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
				stands(read.Revision)
				if got := readIssue(t, pool, open).StoppedBy; got != tc.by {
					t.Fatalf("the open child %s is stopped by %q after the read of %s at %d, want %q", open, got, root, read.Revision, tc.by)
				}
				if actor := backlogStopActor(t, pool, open); actor != tc.actor {
					t.Errorf("the open child %s keeps actor %q, want %q", open, actor, tc.actor)
				}
				wantReceipt := int64(0)
				if tc.by != "" {
					wantReceipt = 2
				}
				if got := receipt(open); got != wantReceipt {
					t.Errorf("the open child %s keeps receipt %d, want %d", open, got, wantReceipt)
				}
				if got := readIssue(t, pool, resumed); got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 {
					t.Fatalf("the running child %s stands at %s/%s, generation %d, stopped by %q; want its run kept",
						resumed, got.Phase, got.Status, got.Generation, got.StoppedBy)
				}
				var ended bool
				if err := pool.QueryRow(ctx, `select ended_at is not null from flow_runs where id = $1`, flow).Scan(&ended); err != nil || ended {
					t.Errorf("the flow run of %s's new run ended: %t (%v), want it open", resumed, ended, err)
				}
				if got := ends(); got != before {
					t.Errorf("end rows of %s after the read of %s at %d = %d, want %d: its run goes on", resumed, root, read.Revision, got, before)
				}
				if got := receipt(resumed); got != wantReceipt {
					t.Errorf("the resumed child %s keeps receipt %d, want %d", resumed, got, wantReceipt)
				}
				var session, state string
				if err := pool.QueryRow(ctx, `select session, state from claims where token = $1`, string(worker)).Scan(&session, &state); err != nil {
					t.Fatal(err)
				}
				if session != "ses-resumed" || state != "idle" {
					t.Errorf("the resumed child's claim changed: session=%q state=%q, want ses-resumed/idle", session, state)
				}
				if late {
					return
				}

				board.log[root] = append(board.log[root], moved)
				snapshot.Status, snapshot.Revision = "in_progress", 4
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4}); err != nil {
					t.Fatalf("the worker's read of the move to in_progress at 4: %v", err)
				}
				stands(4)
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
