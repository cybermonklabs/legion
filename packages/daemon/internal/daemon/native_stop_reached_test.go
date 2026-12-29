package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestANativeIssueStoppedNotificationAppliesTheStopOnceThroughTheIssueWorker publishes the
// issue.stopped event Dispatch queues on a recipient of another project's stop, in the envelope
// Envoy publishes, to the consumer the native lifecycle runs (HandoffIssue to the issue worker).
// The worker must apply it as the regular route's StopReached: the recipient is marked with the
// source of the stop, its working claim is released with the release row fencing older starts, and
// the (recipient, source, sequence) fence holds the source's sequence. A redelivery of the same
// event and a replay of the same source sequence under another event, after a resume, change
// nothing; a newer stop of the same source, the control, stops the recipient again.
func TestANativeIssueStoppedNotificationAppliesTheStopOnceThroughTheIssueWorker(t *testing.T) {
	t.Parallel()
	const source = "OTHER-1"
	r := newBusRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	worker := mustProjectClaimToken(t, r.project, key, claim.RoleImplementer)
	r.seed("the implementer claim of "+key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $3, $4, 1, 'ses-worker', '/sessions/worker.jsonl', 'idle', 0, 0, 0, 0)`,
			string(worker), r.project, key, string(claim.RoleImplementer))
		return err
	})
	var revision atomic.Int64
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, key) {
			writeCutoverSnapshot(t, w, r.cfg.Project, key, revision.Load())
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, records: r.records, engine: engine,
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = []intake.Handler{engine}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()

	stop := func(seq, bySeq int64) busEvent {
		event := r.event(key, intake.StopReachedEventType, seq, busPerson, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
		r.store(event)
		revision.Store(seq)
		return event
	}
	deliver := func(event busEvent) {
		t.Helper()
		r.handled(r.publish(event))
	}
	fence := func() int64 {
		t.Helper()
		var seen map[string]record.StopSeen
		r.seed("a read of the stops seen of "+key, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			seen, err = record.NewStore().StopsSeen(ctx, tx, key)
			return err
		})
		return seen[source].BySeq
	}

	first := stop(2, 14)
	deliver(first)
	if got := r.recorded(key).StoppedBy; got != source {
		t.Fatalf("the native issue worker took %s's stop of %s and left it stopped by %q, want %s", source, key, got, source)
	}
	releases := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer)
	if len(releases) != 1 || releases[0].fence != releases[0].row {
		t.Fatalf("the implementer releases of %s after the stop = %+v, want one release row whose id the claim fences its older starts at", key, releases)
	}
	if got := fence(); got != 14 {
		t.Fatalf("the stop fence of %s for %s holds sequence %d, want 14, the source's sequence of its stop", key, source, got)
	}
	if !r.processed(first.ID) {
		t.Fatalf("the stop event %d of %s is not recorded as applied", first.ID, key)
	}

	deliver(first)
	if again := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer); len(again) != len(releases) {
		t.Fatalf("a redelivery of the same stop event queued releases %+v, want only %+v", again, releases)
	}

	// The recipient's person resumed it and it runs again: only the stop fence can now tell a replay
	// of the stop already applied from a stop not yet seen.
	r.seed("the resume of "+key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set stopped_by = '', status = 'in_progress', phase = $2 where key = $1`, key, string(phase.Implementing))
		return err
	})
	before := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer)
	deliver(stop(4, 14))
	if got := r.recorded(key).StoppedBy; got != "" {
		t.Fatalf("a replay of %s's stop at sequence 14 under another event stopped the resumed %s again (by %q), want the fence to refuse it", source, key, got)
	}
	if after := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer); len(after) != len(before) {
		t.Fatalf("a replay of the applied stop queued releases %+v, want only %+v", after, before)
	}
	if got := fence(); got != 14 {
		t.Fatalf("the stop fence of %s for %s holds sequence %d after the replay, want 14", key, source, got)
	}

	deliver(stop(5, 15))
	if got := r.recorded(key).StoppedBy; got != source {
		t.Fatalf("control: a newer stop of %s at sequence 15 left the resumed %s stopped by %q, want %s", source, key, got, source)
	}
	if got := fence(); got != 15 {
		t.Fatalf("control: the stop fence of %s for %s holds sequence %d, want 15", key, source, got)
	}
}

// TestANativeStopWithNoSourceAndTheIssuesOwnBacklogEachHoldUntilALaterTodo reads, through the native
// issue worker, an issue.stopped notice that names no source and the recipient's own backlog. Both
// stand under the recipient's own key in its fence, each at its own sequence of the recipient's log,
// so the fence must let neither take the other's place. In each order of the two on that log, and in
// each order in which the worker reads them, the issue is held under its own key at the newest of
// the two events it read, its run ends once, and what lies beneath it is held by the backlog alone.
// The issue's own later todo ends the hold and starts one new run, also where it stands between the
// two, and no stop read again from before that todo ends the new run.
func TestANativeStopWithNoSourceAndTheIssuesOwnBacklogEachHoldUntilALaterTodo(t *testing.T) {
	t.Parallel()
	const root, key, beneath = "LEGION-400", "LEGION-401", "LEGION-402"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	type read struct {
		seq, shown int64
		held       int64
		below      string
		ends       int
	}
	const notice, backlog, todo = intake.StopReachedEventType, "backlog", "todo"
	for _, tc := range []struct {
		name  string
		log   []string
		reads []read
		runs  uint64
	}{
		{name: "the notice alone, read twice", log: []string{notice, todo}, runs: 2,
			reads: []read{{seq: 2, shown: 2, held: 2, ends: 1}, {seq: 2, shown: 2, held: 2, ends: 1}, {seq: 3, shown: 3, ends: 1}, {seq: 2, shown: 3, ends: 1}}},
		{name: "the backlog, then the notice", log: []string{backlog, notice, todo}, runs: 2,
			reads: []read{{seq: 2, shown: 2, held: 2, below: key, ends: 1}, {seq: 3, shown: 3, held: 3, below: key, ends: 1},
				{seq: 4, shown: 4, below: key, ends: 1}, {seq: 2, shown: 4, below: key, ends: 1}, {seq: 3, shown: 4, below: key, ends: 1}}},
		{name: "the backlog, then the notice, which arrives first", log: []string{backlog, notice, todo}, runs: 2,
			reads: []read{{seq: 3, shown: 3, held: 3, below: key, ends: 1}, {seq: 2, shown: 3, held: 3, below: key, ends: 1}, {seq: 4, shown: 4, below: key, ends: 1}}},
		{name: "the notice, then the backlog", log: []string{notice, backlog, todo}, runs: 2,
			reads: []read{{seq: 2, shown: 2, held: 2, ends: 1}, {seq: 3, shown: 3, held: 3, below: key, ends: 1},
				{seq: 4, shown: 4, below: key, ends: 1}, {seq: 2, shown: 4, below: key, ends: 1}, {seq: 3, shown: 4, below: key, ends: 1}}},
		{name: "the notice, then the backlog, which arrives first", log: []string{notice, backlog, todo}, runs: 2,
			reads: []read{{seq: 3, shown: 3, held: 3, below: key, ends: 1}, {seq: 2, shown: 3, held: 3, below: key, ends: 1}, {seq: 4, shown: 4, below: key, ends: 1}}},
		{name: "the backlog, a todo, then the notice", log: []string{backlog, todo, notice, todo}, runs: 3,
			reads: []read{{seq: 2, shown: 2, held: 2, below: key, ends: 1}, {seq: 3, shown: 3, below: key, ends: 1},
				{seq: 4, shown: 4, held: 4, below: key, ends: 2}, {seq: 5, shown: 5, below: key, ends: 2}}},
		{name: "the notice, a todo, then the backlog", log: []string{notice, todo, backlog, todo}, runs: 3,
			reads: []read{{seq: 2, shown: 2, held: 2, ends: 1}, {seq: 3, shown: 3, ends: 1},
				{seq: 4, shown: 4, held: 4, below: key, ends: 2}, {seq: 5, shown: 5, below: key, ends: 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			under, between := root, key
			for _, issue := range []record.Issue{
				{Key: root, HandedOver: true, Rank: "U"}, {Key: key, Parent: &under, Rank: "V"}, {Key: beneath, Parent: &between, Rank: "W"},
			} {
				issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Project = "acme/widgets", "main", "acme/widgets", "LEGION"
				issue.Tree, issue.Title, issue.Phase, issue.Generation = root, issue.Key, phase.Implementing, 1
				issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = "in_progress", "in_progress", 1
				putOutboxIssue(t, pool, records, issue)
			}
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $3, $4, 1, 'ses-worker', '/sessions/worker.jsonl', 'idle', 0, 0, 0, 0)`,
					string(mustClaimToken(t, key, claim.RoleImplementer)), root, key, string(claim.RoleImplementer)); err != nil {
					return err
				}
				return openTreeTx(ctx, tx, "LEGION", root)
			})
			events, shown := map[int64]json.RawMessage{}, map[int64]string{1: "in_progress"}
			for i, what := range tc.log {
				seq := int64(i) + 2
				if what == notice {
					events[1000+seq] = issueEvent(key, seq, notice, person, map[string]any{"cause": "backlog"})
					shown[seq] = shown[seq-1]
					continue
				}
				events[1000+seq] = nativeStatusMove(key, seq, person, what, map[string]any{"parent": root, "rank": "V", "labels": []string{}})
				shown[seq] = what
			}
			board := &perIssueBoard{nativeStopBoard: &nativeStopBoard{events: events, children: map[string][]dispatch.IssueSummary{
				root: {{Key: key, Status: "in_progress", Parent: &under}}, key: {{Key: beneath, Status: "in_progress", Parent: &between}}}},
				snapshots: map[string]*dispatch.WorkflowSnapshot{}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board,
				admit.Handlers(records, "LEGION", engine, admit.New(records, engine, 2, "LEGION", quietLogger()))...)
			queue.client = perIssueSnapshots{board: board}

			for i, read := range tc.reads {
				board.snapshots[key] = &dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: shown[read.shown], Revision: read.shown,
					Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/" + key}}
				hint := nativeLifecycleHint(key, read.seq)
				if tc.log[read.seq-2] == notice {
					hint = intake.IssueHint{Issue: key, Kind: notice, Event: 1000 + read.seq, Revision: read.seq}
				}
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("read %d, the %s at %d: %v", i+1, hint.Kind, read.seq, err)
				}
				got := readIssue(t, pool, key)
				by := ""
				if read.held != 0 {
					by = key
				}
				if got.StoppedBy != by || got.StopSeq != read.held || record.InWorkflow(*got) != (read.held == 0) {
					t.Fatalf("%s after read %d, the %s at %d, stands at %s/%s, stopped by %q at its own %d; want it stopped by %q at its own %d",
						key, i+1, hint.Kind, read.seq, got.Phase, got.Status, got.StoppedBy, got.StopSeq, by, read.held)
				}
				if ends := len(releasesOf(t, pool, key, claim.RoleImplementer)); ends != read.ends {
					t.Fatalf("%s after read %d, the %s at %d, has %d session ends, want %d", key, i+1, hint.Kind, read.seq, ends, read.ends)
				}
				if below := readIssue(t, pool, beneath).StoppedBy; below != read.below {
					t.Fatalf("%s beneath %s after read %d, the %s at %d, is stopped by %q, want %q", beneath, key, i+1, hint.Kind, read.seq, below, read.below)
				}
			}
			if got := readIssue(t, pool, key); got.Generation != tc.runs {
				t.Fatalf("%s after its last todo runs its generation %d, want %d: one run for each todo", key, got.Generation, tc.runs)
			}
		})
	}
}

// TestANativeStopWithNoSourceFromBeforeAReadmissionStopsNothing: the recipient's current run began on
// its own move to todo at 5. A notice with no source written on it at 4 is older than that run and
// stops nothing; one written at 6, the control, holds the run under the recipient's own key.
func TestANativeStopWithNoSourceFromBeforeAReadmissionStopsNothing(t *testing.T) {
	t.Parallel()
	const key = "LEGION-410"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	for _, tc := range []struct {
		name string
		seq  int64
		by   string
	}{
		{name: "a notice from before the readmission", seq: 4},
		{name: "control: a notice from after it", seq: 6, by: key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 2, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 5, HandedOver: true, ReadmittedGeneration: 2, ReadmittedSeq: 5})
			board := &perIssueBoard{
				nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
					1000 + tc.seq: issueEvent(key, tc.seq, intake.StopReachedEventType, person, map[string]any{"cause": "backlog"})}},
				snapshots: map[string]*dispatch.WorkflowSnapshot{
					key: {Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: max(5, tc.seq)}},
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = perIssueSnapshots{board: board}
			hint := intake.IssueHint{Issue: key, Kind: intake.StopReachedEventType, Event: 1000 + tc.seq, Revision: tc.seq}
			if err := queue.reconcile(t.Context(), hint); err != nil {
				t.Fatalf("the worker's read of the notice at %d: %v", tc.seq, err)
			}
			got := readIssue(t, pool, key)
			if got.StoppedBy != tc.by || record.InWorkflow(*got) != (tc.by == "") || got.Generation != 2 {
				t.Fatalf("%s, whose run began at 5, after the notice at %d stands at %s/%s, generation %d, stopped by %q; want it stopped by %q",
					key, tc.seq, got.Phase, got.Status, got.Generation, got.StoppedBy, tc.by)
			}
		})
	}
}

func mustProjectClaimToken(t *testing.T, project, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}
