package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type servedEventsBoard struct {
	*nativeStopBoard
	issue  string
	rows   map[string]dispatch.Issue
	mu     sync.Mutex
	served map[int64]int
}

func (b *servedEventsBoard) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	page, err := b.nativeStopBoard.EventsPage(ctx, issue, after)
	if err != nil || issue != b.issue {
		return page, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, raw := range page.Events {
		var head struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return dispatch.EventPage{}, err
		}
		b.served[head.Seq]++
	}
	return page, nil
}

func (b *servedEventsBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	row, ok := b.rows[key]
	if !ok {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board has no row of " + key}
	}
	return row, nil
}

func (b *servedEventsBoard) servedTimes(seq int64) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.served[seq]
}

type oneIssueSnapshots struct{ nativeRecoverySnapshots }

func (c oneIssueSnapshots) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != c.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board shows only " + c.snapshot.Issue}
	}
	return c.nativeRecoverySnapshots.WorkflowSnapshot(ctx, issue)
}

func (oneIssueSnapshots) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, errors.New("the test board takes no task plan")
}

// TestNativeRecoveryResumesOnTheAuthorizedTodoAcrossTheHintBoundary gives an unheld ordinary child,
// with no verified close and no selected task custody left to release, another project's stop
// notice at its own 2 and a person's todo at 4, both off the bus. Only the title edit at 3 reaches
// the live issue worker, after Dispatch already shows the todo, so the worker reads the log through 2
// before the hint and through 4 after it. The two reads must act as one read of the same events: the
// stop at 2 is taken, the todo at 4 resumes it, and the admission read the snapshot then owes
// re-admits the child at generation 2 on its move at 4; no event of the log is fetched twice. A
// revisionless reload of the same history is the control that one read does all of it; a move to
// todo by a session with no authority at 4 is the control that the hold stays.
func TestNativeRecoveryResumesOnTheAuthorizedTodoAcrossTheHintBoundary(t *testing.T) {
	t.Parallel()
	const source, bySeq = "OTHER-1", 14
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	fields := func(changed ...string) map[string]any {
		return map[string]any{"parent": nativeParkRoot, "rank": "V", "labels": []string{}, "changed": changed}
	}
	running := nativeStatusMove(nativeParkChild, 1, person, "in_progress", fields("title"))
	notice := issueEvent(nativeParkChild, 2, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	title := nativeStatusMove(nativeParkChild, 3, person, "in_progress", fields("title"))
	under := nativeParkRoot
	rows := map[string]dispatch.Issue{
		nativeParkRoot: {Key: nativeParkRoot, Project: "LEGION", Title: "root", Status: "in_progress", Rank: "U", HandedOver: true,
			LastSeq: 1, ResolvedRepo: "acme/widgets"},
		nativeParkChild: {Key: nativeParkChild, Project: "LEGION", Title: nativeParkChild, Status: "todo", Parent: &under, Rank: "V",
			LastSeq: 4, ResolvedRepo: "acme/widgets"},
	}
	for _, tc := range []struct {
		name    string
		todo    json.RawMessage
		hint    intake.IssueHint
		resumes bool
	}{
		{name: "the title edit at 3 splits the read", todo: nativeParkMove(4, person, "todo", ""), resumes: true,
			hint: intake.IssueHint{Issue: nativeParkChild, Kind: "issue.updated", Event: 1003, Revision: 3}},
		{name: "control: a revisionless reload reads it at once", todo: nativeParkMove(4, person, "todo", ""), resumes: true,
			hint: intake.IssueHint{Issue: nativeParkChild, Reload: true}},
		{name: "control: a session's todo with no authority leaves the hold",
			todo: nativeParkMove(4, dispatch.Actor{Kind: "session", ID: "ses-other"}, "todo", ""),
			hint: intake.IssueHint{Issue: nativeParkChild, Kind: "issue.updated", Event: 1003, Revision: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool, records := st.Pool(), record.NewStore()
			seedNativeParkTree(t, pool, records)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: nativeParkRoot, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
					return err
				}
				return openTreeTx(ctx, tx, "LEGION", nativeParkRoot)
			})
			worker := mustClaimToken(t, nativeParkChild, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $3, $4, 1, 'ses-child', '/sessions/child.jsonl', 'idle', 0, 0, 0, 0)`,
				string(worker), nativeParkRoot, nativeParkChild, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", nativeParkChild, err)
			}
			ends := func() (rows int64) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'end_session'`, nativeParkChild).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			receipt := func() int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+nativeParkChild, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, nativeParkChild)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[source].BySeq
			}
			before := ends()
			if got := readIssue(t, pool, nativeParkChild); got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 1 {
				t.Fatalf("premise: %s stands at %s/%s, generation %d, stopped by %q; want it running and unheld",
					nativeParkChild, got.Phase, got.Status, got.Generation, got.StoppedBy)
			}

			snapshot := nativeParkSnapshot("todo", 4)
			stops := nativeParkBoard(map[int64]json.RawMessage{1001: running, 1002: notice, 1003: title, 1004: tc.todo})
			board := &servedEventsBoard{nativeStopBoard: stops, issue: nativeParkChild, rows: rows, served: map[int64]int{}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
				quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			repos := newRepositories("LEGION", ghrepo.Renames{})
			repos.fill(ghrepo.MustParse("acme/widgets"))
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
			client := oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
			w := &workflowRuntime{bootStore: st, pool: pool, records: records, engine: engine, admission: admission,
				handlers: []intake.Handler{engine, admission}, repositories: repos, defaultBranches: branches, dispatch: board,
				dispatchProject: "LEGION", projectID: "legion", log: quietLogger(), now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
			w.consumers = bootClaimConsumers(t, pool)
			queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				return w.applyTaskSnapshot(ctx, snapshot, client, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			life, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			queue.life, queue.lifecycleHandlers = life, admit.Handlers(records, "LEGION", engine, admission)
			w.taskIssues, w.life = queue, life
			done := make(chan error, 1)
			if !queue.offer(ctx, tc.hint, func(err error) { done <- err }) {
				t.Fatalf("the queue refused the read of %s", nativeParkChild)
			}
			if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the worker's read of "+nativeParkChild,
				"the live worker must apply the read the hint asks for", done); err != nil {
				t.Fatalf("the worker's read of %s: %v", nativeParkChild, err)
			}
			w.reconcileOwed(ctx)
			if _, err := w.applyOwedAdmissionPass(ctx, "split-scan-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
				t.Fatalf("the admission pass after the owed read of %s: %v", nativeParkChild, err)
			}

			if served := board.servedTimes(2); served != 1 {
				t.Errorf("the reads of %s's log fetched the notice at 2 %d times; want once: a later read of the same reconcile starts where the earlier one ended",
					nativeParkChild, served)
			}
			got := readIssue(t, pool, nativeParkChild)
			if receipt() != bySeq || ends() == before {
				t.Fatalf("%s after the read of its log, whose notice of %s is at 2, holds receipt %d and %d end rows (were %d); want the stop taken at %d and its session ended",
					nativeParkChild, source, receipt(), ends(), before, bySeq)
			}
			if !tc.resumes {
				if got.StoppedBy != source || got.Generation != 1 {
					t.Fatalf("control: %s after a todo with no authority at 4 and the owed admission read stands at %s/%s, generation %d, stopped by %q; want it held by %s at generation 1",
						nativeParkChild, got.Phase, got.Status, got.Generation, got.StoppedBy, source)
				}
				return
			}
			if got.StoppedBy != "" || got.Generation != 2 || got.ReadmittedSeq != 4 {
				t.Fatalf("%s after the person's todo at 4, which follows the notice of %s at 2, and the owed admission read stands at %s/%s, generation %d, re-admitted at %d, stopped by %q; want it re-admitted at generation 2 on its move at 4, unheld",
					nativeParkChild, source, got.Phase, got.Status, got.Generation, got.ReadmittedSeq, got.StoppedBy)
			}
		})
	}
}

type countedIssueEventBoard struct {
	dispatch.Client
	event       intake.IssueHint
	reads       int
	secondError error
}

func (b *countedIssueEventBoard) IssueEvent(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	if issue == b.event.Issue && id == b.event.Event {
		b.reads++
		if b.reads == 2 && b.secondError != nil {
			return nil, false, b.secondError
		}
	}
	return b.Client.IssueEvent(ctx, issue, id)
}

func seedQueuedRootBelow(t *testing.T, pool *store.Pool, records record.Store, key, parent string) {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Admitted, Status: "todo",
		Generation: 1, Rank: "AA", LastDispatchSeq: 1, HandedOver: true, Parent: record.ParentOf(parent),
		Ancestry: []string{parent, nativeParkRoot}})
}

func requireQueuedRootWake(t *testing.T, q *taskIssueQueue, key string) {
	t.Helper()
	q.mu.Lock()
	wake := q.issues[key]
	q.mu.Unlock()
	if wake == nil {
		t.Fatalf("the parent edit did not queue a reread of root %s", key)
	}
}

func TestNativeChildRestoringItsParentReadsTheTodoEventOnce(t *testing.T) {
	t.Parallel()
	const queued = "LEGION-214"
	const restore = 3
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	away := issueEvent(nativeParkChild, 2, "issue.closed", person, map[string]any{
		"key": nativeParkChild, "parent": nativeParkSibling, "status": record.DoneStatus,
		"changed": []string{"parent", "status", "closed_at"},
	})
	todo := nativeStatusMove(nativeParkChild, restore, person, "todo", map[string]any{
		"parent": nativeParkRoot, "rank": "V", "labels": []string{}, "closed_at": nil, "priority": 1, "resolved_priority": 1,
		"changed": []string{"parent", "status", "closed_at", "priority", "resolved_priority"},
	})
	var stored struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(todo, &stored); err != nil {
		t.Fatal(err)
	}
	hint := nativeLifecycleHint(nativeParkChild, restore)
	hint.ParentChanged, hint.Priority = true, true

	for _, tc := range []struct {
		name        string
		secondError error
		wrongSource bool
		stopHint    bool
		wantError   string
	}{
		{name: "read the restoring edit once"},
		{name: "a failed second fetch cannot interrupt the pass", secondError: errors.New("the second read of the restoring edit failed")},
		{name: "a wrong snapshot source fails provenance", wrongSource: true, wantError: "does not match the current workflow"},
		{name: "a stop hint cannot name a todo event", stopHint: true, wantError: "does not match the notification"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seedNativeParkTree(t, pool, records)
			seedQueuedRootBelow(t, pool, records, queued, nativeParkChild)

			board := &countedIssueEventBoard{Client: nativeParkBoard(map[int64]json.RawMessage{1002: away, hint.Event: todo}),
				event: hint, secondError: tc.secondError}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
				quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.work.engine, queue.work.admission = engine, admission
			snapshot := nativeParkSnapshot("todo", restore)
			snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: restore,
				Changed: &dispatch.WorkflowPeopleSource{EventID: hint.Event, Sequence: restore, At: stored.CreatedAt, Actor: person}}}
			if tc.wrongSource {
				snapshot.People.Status.Changed.At = stored.CreatedAt.Add(time.Second)
			}
			queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}

			delivered := hint
			if tc.stopHint {
				delivered = intake.IssueHint{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision, Kind: intake.StopReachedEventType}
			}
			err := queue.reconcile(ctx, delivered)
			if board.reads != 1 {
				t.Errorf("lookups by ID of the restoring edit = %d, want 1", board.reads)
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("reconcile the restoring edit: got %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("reconcile the restoring edit: %v", err)
			}
			got := readIssue(t, pool, nativeParkChild)
			if got == nil || got.Priority != record.P1 || !got.Resolved.Known || got.Resolved.Priority != record.P1 {
				t.Fatalf("child after reconciling the restoring edit = %+v, want own and resolved priority P1", got)
			}
			if got.PrioritySeq != hint.Revision {
				t.Errorf("%s holds the priority of revision %d, want %d", nativeParkChild, got.PrioritySeq, hint.Revision)
			}
			requireQueuedRootWake(t, queue, queued)
		})
	}
}

func TestNativeParentOnlyEditWakesQueuedRootWithoutReadingTheEventByID(t *testing.T) {
	t.Parallel()
	const queued, revision = "LEGION-214", 2
	pool, records := isolatedOutboxPool(t), record.NewStore()
	seedNativeParkTree(t, pool, records)
	seedQueuedRootBelow(t, pool, records, queued, nativeParkChild)

	hint := intake.IssueHint{Issue: nativeParkChild, Event: 1002, Revision: revision, Kind: "issue.updated", ParentChanged: true}
	edit := nativeStatusMove(nativeParkChild, revision, dispatch.Actor{Kind: "user", ID: "smoke"}, "in_progress",
		map[string]any{"parent": nativeParkRoot, "changed": []string{"parent"}})
	board := &countedIssueEventBoard{Client: nativeParkBoard(map[int64]json.RawMessage{hint.Event: edit}), event: hint}
	queue := nativeStopQueue(t, pool, records, board)
	snapshot := nativeParkSnapshot("in_progress", revision)
	queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}

	if err := queue.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("reconcile the parent-only edit: %v", err)
	}
	requireQueuedRootWake(t, queue, queued)
	if board.reads != 0 {
		t.Errorf("lookups by ID for the parent-only edit = %d, want 0", board.reads)
	}
}

type sharedEventBoard struct {
	*nativeStopBoard
	parked      []dispatch.IssueSummary
	parkedReads int
	artifacts   []dispatch.Artifact
	blocks      []dispatch.DocumentBlock
}

func (b *sharedEventBoard) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, issue, after)
	return page.Events, err
}

func (b *sharedEventBoard) ParkedLabelled(context.Context, string) ([]dispatch.IssueSummary, error) {
	b.parkedReads++
	return b.parked, nil
}

func (b *sharedEventBoard) Artifacts(context.Context, string) ([]dispatch.Artifact, error) {
	return b.artifacts, nil
}

func (b *sharedEventBoard) VersionBlocks(context.Context, string, int) ([]dispatch.DocumentBlock, error) {
	return b.blocks, nil
}

func TestNativeReconciliationSharesTheTriageLabelAndParentEvent(t *testing.T) {
	t.Parallel()
	const key, queued = "LEGION-214", "LEGION-215"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	hint := intake.IssueHint{Issue: key, Revision: 2, Event: 1002, Kind: "issue.updated", Labelled: true, ParentChanged: true, Priority: true}
	board := &countedIssueEventBoard{event: hint, Client: &sharedEventBoard{nativeStopBoard: &nativeStopBoard{
		events: map[int64]json.RawMessage{
			1001: issueEvent(key, 1, "issue.created", person, map[string]any{"key": key, "status": "triage", "parent": nativeParkRoot, "labels": []string{}}),
			1002: nativeStatusMove(key, 2, person, "triage", map[string]any{"parent": nil, "priority": 1, "resolved_priority": 1,
				"changed": []string{"labels", "parent", "priority", "resolved_priority"}}),
		},
	}}}

	pool, records := isolatedOutboxPool(t), record.NewStore()
	var applied intake.DispatchIssue
	recordRoot := taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
		applied, _ = fact.(intake.DispatchIssue)
		_, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "todo",
			Generation: 1, Rank: "A", LastDispatchSeq: 1, HandedOver: true}, phase.Admitted)
		return err
	})
	seedQueuedRootBelow(t, pool, records, queued, key)
	queue := nativeStopQueue(t, pool, records, board, recordRoot)
	queue.work.engine = workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: "triage", Labeled: true, Revision: 2}
	queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
	if err := queue.reconcile(t.Context(), hint); err != nil {
		t.Fatal(err)
	}
	if applied.Key != key || !applied.LabelledTriageRoot() || applied.LabelSetter != "user" {
		t.Errorf("applied issue = %+v, want the triage root with the person's label", applied)
	}
	requireQueuedRootWake(t, queue, queued)
	if got := readIssue(t, pool, key); got == nil || got.Priority != record.P1 || got.PrioritySeq != hint.Revision {
		t.Errorf("%s after the pass = %+v, want P1 of revision %d", key, got, hint.Revision)
	}
	if board.reads != 1 {
		t.Errorf("lookups by ID of the triage label and parent edit = %d, want 1", board.reads)
	}
}

func TestANoticeThatClaimsAParentChangeItsStoredEventLacksQueuesNoRoot(t *testing.T) {
	t.Parallel()
	const key, queued = "LEGION-214", "LEGION-215"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	hint := intake.IssueHint{Issue: key, Revision: 2, Event: 1002, Kind: "issue.updated", ParentChanged: true}
	board := &countedIssueEventBoard{event: hint, Client: &sharedEventBoard{nativeStopBoard: &nativeStopBoard{
		events: map[int64]json.RawMessage{
			1001: issueEvent(key, 1, "issue.created", person, map[string]any{"key": key, "status": "triage", "parent": nativeParkRoot, "labels": []string{}}),
			1002: nativeStatusMove(key, 2, person, "triage", map[string]any{"parent": nativeParkRoot, "labels": []string{}, "changed": []string{"title"}}),
		},
	}}}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	seedQueuedRootBelow(t, pool, records, queued, key)
	queue := nativeStopQueue(t, pool, records, board)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: "triage", Revision: 2}
	queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
	if err := queue.reconcile(t.Context(), hint); err != nil {
		t.Fatal(err)
	}
	if board.reads != 1 {
		t.Errorf("lookups by ID of the claimed parent edit = %d, want 1", board.reads)
	}
	queue.mu.Lock()
	wake := queue.issues[queued]
	queue.mu.Unlock()
	if wake != nil {
		t.Fatalf("a notice that claims a parent change Dispatch did not store queued a reread of root %s", queued)
	}
}

type heldIssueReads struct {
	dispatch.TaskIssueClient
	held    string
	release chan struct{}
	mu      sync.Mutex
	entered map[string]int
}

func (c *heldIssueReads) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	c.mu.Lock()
	c.entered[issue]++
	first := c.entered[issue] == 1
	c.mu.Unlock()
	if issue == c.held && first {
		select {
		case <-c.release:
		case <-ctx.Done():
			return dispatch.WorkflowSnapshot{}, ctx.Err()
		}
	}
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board shows no workflow of " + issue}
}

func (c *heldIssueReads) reads(issue string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entered[issue]
}

func TestAHeldReadOfOneIssueLeavesAnotherIssueFreeToRead(t *testing.T) {
	t.Parallel()
	const held, free = "LEGION-301", "LEGION-302"
	queue := nativeStopQueue(t, isolatedOutboxPool(t), record.NewStore(), nil)
	reads := &heldIssueReads{held: held, release: make(chan struct{}), entered: map[string]int{}}
	t.Cleanup(func() {
		select {
		case <-reads.release:
		default:
			close(reads.release)
		}
	})
	queue.client = reads
	queue.ready = nil
	settled := make(chan string, 3)
	offer := func(issue string, revision int64) {
		t.Helper()
		hint := intake.IssueHint{Issue: issue, Kind: "issue.updated", Event: 1000 + revision, Revision: revision}
		if !queue.offer(t.Context(), hint, func(error) { settled <- issue }) {
			t.Fatalf("the issue worker refused the notice of %s at %d", issue, revision)
		}
	}
	offer(held, 1)
	testwait.Eventually(t, "the first read of "+held+" to start", func() bool { return reads.reads(held) == 1 })
	offer(held, 2)
	offer(free, 1)
	if started := queue.engine.Series().Tasks; started != 2 {
		t.Fatalf("the issue worker started %d reads while the first read of %s was held, want 2: that read and the read of %s, with the second read of %s waiting",
			started, held, free, held)
	}
	select {
	case issue := <-settled:
		if issue != free {
			t.Fatalf("%s settled while its read was held", issue)
		}
	case <-testwait.Context(t).Done():
		t.Fatalf("the read of %s did not run while the read of %s was held", free, held)
	}
	if got := reads.reads(held); got != 1 {
		t.Fatalf("%s was read %d times while its first read was held, want its second read to wait", held, got)
	}
	close(reads.release)
	for range 2 {
		select {
		case issue := <-settled:
			if issue != held {
				t.Fatalf("%s settled again, want the two notices of %s", issue, held)
			}
		case <-testwait.Context(t).Done():
			t.Fatalf("the notices of %s did not settle once its read was released", held)
		}
	}
	if got := reads.reads(held); got != 2 {
		t.Fatalf("%s was read %d times, want 2", held, got)
	}
}

// TestNativeReconciliationSharesTheVerificationApprovalWithTheReviewFact reads a person's approval of
// a root's verification document once in a reconcile pass. The reconcile's verification branch notice
// and the review fact both take the approval from that one lookup. The review fact applies the approval
// once through the consumer handlers, prepared with the root's parked row. The approval is not of the
// root's primary spec, so it may not queue a handover.
func TestNativeReconciliationSharesTheVerificationApprovalWithTheReviewFact(t *testing.T) {
	t.Parallel()
	const key, artifact, spec = "LEGION-214", "verification", "spec"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	hint := intake.IssueHint{Issue: key, Revision: 1, Event: 1001, Kind: "artifact.approved"}
	dispatchBoard := &sharedEventBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
			hint.Event: issueEvent(key, 1, hint.Kind, person, map[string]any{"artifact_id": artifact, "version": 1, "kind": "person"}),
		}},
		parked: []dispatch.IssueSummary{{Key: key, Status: "backlog", LastSeq: 1, HandedOver: true,
			Labels: []string{dispatch.LegionLabel}, PrimaryArtifactID: spec}},
		artifacts: []dispatch.Artifact{{ID: artifact, Role: dispatch.ArtifactRoleVerification}},
		blocks: []dispatch.DocumentBlock{{ID: "check-main", Type: record.CheckBlockType,
			Attributes: map[string]string{"branches": taskbranch.Of(key, "source", 0)}}},
	}
	board := &countedIssueEventBoard{event: hint, Client: dispatchBoard}
	pool := isolatedOutboxPool(t)
	queue := nativeStopQueue(t, pool, record.NewStore(), board)
	var approvals []intake.DispatchArtifact
	queue.work.handlers = []intake.Handler{taskLifecycleFactWrite(func(_ context.Context, _ pgx.Tx, fact intake.Fact) error {
		if approval, ok := fact.(intake.DispatchArtifact); ok {
			approvals = append(approvals, approval)
		}
		return nil
	})}
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: "backlog", Labeled: true, Revision: 1,
		Plan:  &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "source", Role: "implementer", Merges: new(false)}}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "source", Key: "default/source", Role: "implementer"}}}
	queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
	if err := queue.reconcile(t.Context(), hint); err != nil {
		t.Fatal(err)
	}
	if dispatchBoard.parkedReads != 1 {
		t.Errorf("the review fact read the parked list %d times, want 1", dispatchBoard.parkedReads)
	}
	if len(approvals) != 1 {
		t.Errorf("the review fact applied %d approvals, want the verification approval once: %+v", len(approvals), approvals)
	} else if approval := approvals[0]; approval.Key != key || approval.ArtifactID != artifact || !approval.PersonApproval() ||
		approval.Issue == nil || approval.Issue.Key != key || approval.MayQueueHandover() {
		t.Errorf("the review fact applied %+v, want the person's approval of %s with the parked row of %s, which may not queue a handover",
			approval, artifact, key)
	}
	var notices int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		key, record.OutboxKindNotice, record.VerificationBranchEntryNotice).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Errorf("verification branch notices = %d, want 1", notices)
	}
	if board.reads != 1 {
		t.Errorf("lookups by ID of the verification approval = %d, want 1", board.reads)
	}
}

// On the issue, b needs and attests a, and only b merges, so a works on its own stable branch, the one
// its id gives, and its work reaches the base through b. A person approves Verification version 1,
// whose check c names that branch: the architect gets one notice that names c and a. Version 2 changes only check d, and
// its approval tells the architect nothing new. Neither approval queues any other outbox row.
func TestAVerificationBranchEntryIsToldToTheArchitectOnce(t *testing.T) {
	t.Parallel()
	const key, artifact = "LEGION-216", "verification"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	approved := func(seq int64) json.RawMessage {
		return issueEvent(key, seq, "artifact.approved", person, map[string]any{"artifact_id": artifact, "version": seq, "kind": "person"})
	}
	board := &sharedEventBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1001: approved(1), 1002: approved(2)}},
		artifacts:       []dispatch.Artifact{{ID: artifact, Role: dispatch.ArtifactRoleVerification}},
	}
	check := func(id string, attributes map[string]string) dispatch.DocumentBlock {
		return dispatch.DocumentBlock{ID: id, Type: record.CheckBlockType, Attributes: attributes}
	}
	pool := isolatedOutboxPool(t)
	queue := nativeStopQueue(t, pool, record.NewStore(), board)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true,
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{
			{ID: "a", Role: "implementer"},
			{ID: "b", Role: "implementer", Needs: []string{"a"}, Attests: []string{"a"}, Merges: new(true)},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "a", Key: "default/a", Role: "implementer"}, {ID: "b", Key: "default/b", Role: "implementer"}}}
	queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
	branch := taskbranch.Of(key, "a", snapshot.Plan.Generation)
	for index, words := range []string{"The first words of d.", "Changed words of d."} {
		seq := int64(index + 1)
		board.blocks = []dispatch.DocumentBlock{
			check("c", map[string]string{"branches": branch}),
			check("d", map[string]string{"run": words}),
		}
		snapshot.Revision = seq
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: key, Revision: seq, Event: 1000 + seq, Kind: "artifact.approved"}); err != nil {
			t.Fatalf("reconcile the approval of Verification version %d: %v", seq, err)
		}
	}
	type queued struct{ kind, notice, role, reason string }
	rows, err := pool.Query(t.Context(), `select kind, coalesce(payload->>'kind', ''), coalesce(payload->>'role', ''), coalesce(payload->>'reason', '')
		from outbox where issue = $1 order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queued, error) {
		var q queued
		return q, row.Scan(&q.kind, &q.notice, &q.role, &q.reason)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := queued{kind: string(record.OutboxKindNotice), notice: string(record.VerificationBranchEntryNotice), role: string(claim.RoleArchitect),
		reason: `A person approved Verification version 1 for LEGION-216. Check "c" names branch "` + branch + `". Task "a" uses that branch and does not merge separately.`}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("outbox rows of %s after both approvals = %+v, want only %+v", key, got, want)
	}
}
