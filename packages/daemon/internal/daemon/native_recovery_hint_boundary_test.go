package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type servedEventsBoard struct {
	*nativeStopBoard
	issue  string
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
			stops.rows = rows
			board := &servedEventsBoard{nativeStopBoard: stops, issue: nativeParkChild, served: map[int64]int{}}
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

// TestANativeParentOnlyMoveOutOfALiveTreeMakesTheMemberATreeOfItsOwn drives a person's edit of the
// running member nativeParkChild through the native issue worker, while its root is live. A
// parent-only event carries no lifecycle, and before this the worker read it only to wake queued
// roots. A move to no parent, or under a member of another live tree, makes the member a tree of its
// own at generation 2, and the live root's close then waits neither on its work nor on it as an open
// child. So does one patch that moves the parent and the status together, a parent-only move while
// the record holds a status of the daemon's own that Dispatch does not show yet, and a title edit
// whose ancestors show the parent the daemon already recorded outside the tree. A move under its
// sibling, a hidden parent whose visible ancestors hold its root, a parent change a later event moved
// back, and a parent whose ancestor Dispatch shows back under the root since the event, though the
// event's ancestors do not hold it, keep it in its tree at generation 1: the worker reads Dispatch's
// current chain before it moves a member out. A listing at todo that recorded the event's null
// parent and sequence before the event leaves the event's move to the event; a hidden parent so
// listed, a listing that recorded a later move back under its root before the event was read, or one
// at a later sequence that recorded the legion label taken away, keeps it, and the event does not
// put the label back. Where Dispatch's current row of the member is at a later sequence than the
// event and the workflow snapshot, with the same parent, a row without the legion label or a done
// row keeps it in its tree, and a labelled row in progress, the control, lets it leave. The sibling,
// which never moved, is the control that the root's close can see a member in both its work and its
// open children.
func TestANativeParentOnlyMoveOutOfALiveTreeMakesTheMemberATreeOfItsOwn(t *testing.T) {
	t.Parallel()
	const elsewhere, elsewhereChild = "LEGION-300", "LEGION-301"
	person := dispatch.Actor{Kind: "user", ID: "reviewer"}
	move := func(seq int64, parent any, ancestors []string) json.RawMessage {
		return nativeStatusMove(nativeParkChild, seq, person, "in_progress",
			map[string]any{"parent": parent, "changed": []string{"parent"}, "ancestors": ancestors})
	}
	todo := func(seq int64, parent any, ancestors []string) json.RawMessage {
		return nativeStatusMove(nativeParkChild, seq, person, "todo",
			map[string]any{"parent": parent, "changed": []string{"parent"}, "ancestors": ancestors})
	}
	for _, tc := range []struct {
		name         string
		events       map[int64]json.RawMessage
		revision     int64
		leaves       bool
		ordinary     bool
		combined     bool
		drift        bool
		listed       int64
		listedParent string
		removedLabel bool
		movedBack    map[string]string
		current      func(*dispatch.Issue)
	}{
		{name: "a title edit after its parent left", events: map[int64]json.RawMessage{1002: nativeStatusMove(nativeParkChild, 2, person, "in_progress",
			map[string]any{"parent": elsewhereChild, "changed": []string{"title"}, "ancestors": []string{elsewhereChild, elsewhere}})}, revision: 2, leaves: true, ordinary: true},
		{name: "a parent move in one patch with in review", events: map[int64]json.RawMessage{1002: nativeStatusMove(nativeParkChild, 2, person, "needs_review",
			map[string]any{"parent": elsewhereChild, "changed": []string{"parent", "status"}, "ancestors": []string{elsewhereChild, elsewhere}})}, revision: 2, leaves: true, combined: true},
		{name: "no parent while the record holds a status Dispatch does not show yet", events: map[int64]json.RawMessage{1002: move(2, nil, []string{})}, revision: 2, leaves: true, drift: true},
		{name: "no parent", events: map[int64]json.RawMessage{1002: move(2, nil, []string{})}, revision: 2, leaves: true},
		{name: "a parent in another live tree", events: map[int64]json.RawMessage{1002: move(2, elsewhereChild, []string{elsewhereChild, elsewhere})},
			revision: 2, leaves: true},
		{name: "a parent in another live tree whose ancestor Dispatch shows back under its root since the event",
			events: map[int64]json.RawMessage{1002: move(2, elsewhereChild, []string{elsewhereChild, elsewhere})}, revision: 2,
			movedBack: map[string]string{elsewhereChild: nativeParkRoot, nativeParkRoot: ""}},
		{name: "a parent in another live tree, where Dispatch's current row at a later sequence carries the legion label in progress",
			events: map[int64]json.RawMessage{1002: move(2, elsewhereChild, []string{elsewhereChild, elsewhere})}, revision: 2, leaves: true,
			current: func(row *dispatch.Issue) { row.LastSeq = 3 }},
		{name: "a parent in another live tree, where Dispatch's current row at a later sequence has no legion label",
			events: map[int64]json.RawMessage{1002: move(2, elsewhereChild, []string{elsewhereChild, elsewhere})}, revision: 2,
			current: func(row *dispatch.Issue) { row.LastSeq, row.HandedOver = 3, false }},
		{name: "a parent in another live tree, where Dispatch's current row at a later sequence is done",
			events: map[int64]json.RawMessage{1002: move(2, elsewhereChild, []string{elsewhereChild, elsewhere})}, revision: 2,
			current: func(row *dispatch.Issue) { row.LastSeq, row.Status = 3, record.DoneStatus }},
		{name: "a parent beside it in its own tree", events: map[int64]json.RawMessage{1002: move(2, nativeParkSibling, []string{nativeParkSibling, nativeParkRoot})},
			revision: 2},
		{name: "a hidden parent beneath its own root", events: map[int64]json.RawMessage{1002: move(2, nil, []string{nativeParkRoot})}, revision: 2},
		{name: "a later move back under its root", events: map[int64]json.RawMessage{1002: move(2, nil, []string{}),
			1003: move(3, nativeParkRoot, []string{nativeParkRoot})}, revision: 3},
		{name: "no parent, at todo, after a listing recorded the null parent at the event's sequence", events: map[int64]json.RawMessage{1002: todo(2, nil, []string{})},
			revision: 2, leaves: true, listed: 2},
		{name: "a hidden parent beneath its own root, at todo, after a listing recorded the null parent at the event's sequence",
			events: map[int64]json.RawMessage{1002: todo(2, nil, []string{nativeParkRoot})}, revision: 2, listed: 2},
		{name: "no parent, at todo, after a listing recorded a later move back under its root before the event was read",
			events: map[int64]json.RawMessage{1002: todo(2, nil, []string{})}, revision: 2, listed: 3, listedParent: nativeParkRoot},
		{name: "no parent, at todo, after a listing at a later sequence recorded the null parent",
			events: map[int64]json.RawMessage{1002: todo(2, nil, []string{})}, revision: 2, leaves: true, listed: 3},
		{name: "a parent in another live tree, at todo, after a listing at a later sequence recorded the legion label taken away",
			events: map[int64]json.RawMessage{1002: todo(2, elsewhereChild, []string{elsewhereChild, elsewhere})}, revision: 2, listed: 3, listedParent: elsewhereChild,
			removedLabel: true},
		{name: "a parent in another live tree, at todo, after a listing at a later sequence recorded it still labelled",
			events: map[int64]json.RawMessage{1002: todo(2, elsewhereChild, []string{elsewhereChild, elsewhere})}, revision: 2, leaves: true, listed: 3,
			listedParent: elsewhereChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seedNativeParkTree(t, pool, records)
			under := func(key string) *string { return &key }
			putOutboxIssue(t, pool, records, record.Issue{Key: elsewhere, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: elsewhere, Title: elsewhere, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "M",
				LastDispatchSeq: 1, HandedOver: true})
			putOutboxIssue(t, pool, records, record.Issue{Key: elsewhereChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: elsewhere, Parent: under(elsewhere), Title: elsewhereChild, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "N", LastDispatchSeq: 1})
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				for _, key := range []string{nativeParkChild, nativeParkSibling} {
					if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: 1,
						Status: record.Carry("in_progress"), Parent: record.Carry(nativeParkRoot), Blockers: record.Carry[[]string](nil)}); err != nil {
						return err
					}
				}
				token, err := claim.ProjectToken("LEGION")
				if err != nil {
					return err
				}
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				for _, root := range []string{nativeParkRoot, elsewhere} {
					if _, err := records.OpenTreeLifecycle(ctx, tx, token, root, treelifecycle.AuthorityWorkflow); err != nil {
						return err
					}
				}
				return nil
			})
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 3, "LEGION", quietLogger())
			board := nativeParkBoard(tc.events)
			board.rows = nativeShownChain(t, nativeParkChild, tc.events, tc.movedBack)
			if tc.current != nil {
				row := board.rows[nativeParkChild]
				tc.current(&row)
				board.rows[nativeParkChild] = row
			}
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.work.engine, queue.work.admission = engine, admission
			snapshot := dispatch.WorkflowSnapshot{Issue: nativeParkChild, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: tc.revision}
			if tc.ordinary || tc.combined {
				snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: elsewhereChild, TaskKey: "default/child"}
			}
			if tc.combined {
				snapshot.Status = "needs_review"
			}
			if tc.drift {
				if _, err := pool.Exec(ctx, `update issues set status = 'testing' where key = $1`, nativeParkChild); err != nil {
					t.Fatal(err)
				}
			}
			if tc.ordinary {
				if _, err := pool.Exec(ctx, `update issues set parent = $1 where key = $2`, elsewhereChild, nativeParkChild); err != nil {
					t.Fatal(err)
				}
			}
			queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
			if tc.listed > 0 {
				snapshot.Status = "todo"
				if _, err := pool.Exec(ctx, `update issues set status = 'todo', dispatch_status = 'todo', handed_over = true where key = $1`, nativeParkChild); err != nil {
					t.Fatal(err)
				}
				listing := intake.DispatchIssue{Key: nativeParkChild, Seq: tc.listed, Title: nativeParkChild, Status: "todo", Parent: tc.listedParent, Rank: "V",
					HandedOver: !tc.removedLabel, ResolvedRepo: "acme/widgets"}
				seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
					_, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{listing}, intake.NoBarrier(), intake.DispatchConsumerPosition{})
					return err
				})
				if listed := readIssue(t, pool, nativeParkChild); listed == nil || listed.Tree != nativeParkRoot || listed.LastDispatchSeq != tc.listed ||
					intake.ParentKey(listed.Parent) != tc.listedParent || listed.HandedOver == tc.removedLabel {
					t.Fatalf("premise: %s after the listing at %d = %+v, want it in %s with parent %q at cursor %d, labelled %v", nativeParkChild, tc.listed, listed, nativeParkRoot,
						tc.listedParent, tc.listed, !tc.removedLabel)
				}
			}
			if before := readIssue(t, pool, nativeParkChild); before == nil || before.Tree != nativeParkRoot || before.Generation != 1 {
				t.Fatalf("premise: %s before the event = %+v, want it in %s at generation 1", nativeParkChild, before, nativeParkRoot)
			}

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: nativeParkChild, Kind: "issue.updated", Revision: 2, Event: 1002, ParentChanged: !tc.ordinary}); err != nil {
				t.Fatalf("reconcile the event of %s: %v", nativeParkChild, err)
			}

			moved := readIssue(t, pool, nativeParkChild)
			if tc.leaves && (moved.Tree != nativeParkChild || moved.Generation != 2) {
				t.Fatalf("%s after its parent-only move to %s = tree %s, generation %d, cursor %d; want its own tree at generation 2",
					nativeParkChild, tc.name, moved.Tree, moved.Generation, moved.LastDispatchSeq)
			}
			if tc.leaves && tc.listed > 0 && moved.LastDispatchSeq != tc.listed {
				t.Fatalf("%s after it left on its event at 2 = cursor %d; want the listing's %d, which the record took first", nativeParkChild, moved.LastDispatchSeq, tc.listed)
			}
			if !tc.leaves && (moved.Tree != nativeParkRoot || moved.Generation != 1) {
				t.Fatalf("%s after its parent-only move to %s = tree %s, generation %d; want it kept in %s at generation 1",
					nativeParkChild, tc.name, moved.Tree, moved.Generation, nativeParkRoot)
			}
			if tc.removedLabel && moved.HandedOver {
				t.Fatalf("%s after its parent event at 2 behind the listing at 3 that took the legion label away = labelled; want the listing's removal kept", nativeParkChild)
			}
			var beneath, open []string
			var live bool
			var root *record.Issue
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				var err error
				if root, err = records.Issue(ctx, tx, nativeParkRoot); err != nil || root == nil {
					return fmt.Errorf("read %s: %+v, %w", nativeParkRoot, root, err)
				}
				if live, err = record.TreeLive(ctx, records, tx, *root, nil); err != nil {
					return err
				}
				members, err := records.TreeIssues(ctx, tx, nativeParkRoot)
				if err != nil {
					return err
				}
				beneath = record.WorkBeneath(*root, members)
				children, err := engine.ChildrenOpen(ctx, tx, *root)
				for _, child := range children {
					open = append(open, child.Key)
				}
				return err
			})
			if !live || root.Status != "in_progress" {
				t.Fatalf("the root %s after the parent-only event of %s = live %v, status %s, phase %s, linger until %v; want it live and in_progress",
					nativeParkRoot, nativeParkChild, live, root.Status, root.Phase, root.LingerUntil)
			}
			if !slices.Contains(beneath, nativeParkSibling) || !slices.Contains(open, nativeParkSibling) {
				t.Fatalf("the close of %s waits on the work beneath %v and the open children %v; want the sibling %s in both", nativeParkRoot, beneath, open, nativeParkSibling)
			}
			if slices.Contains(beneath, nativeParkChild) == tc.leaves {
				t.Fatalf("the close of %s after the move to %s waits on the work beneath %v; want %s in it %v", nativeParkRoot, tc.name, beneath, nativeParkChild, !tc.leaves)
			}
			if tc.leaves && slices.Contains(open, nativeParkChild) {
				t.Fatalf("the close of %s waits on the open children %v; want no %s, which left", nativeParkRoot, open, nativeParkChild)
			}
		})
	}
}

// nativeShownChain is the board's current rows as the event of member with the highest sequence
// leaves them: member under that event's parent and each of its ancestors under the next, the last
// under none. movedBack names the parent Dispatch shows now, or "" for none, for an issue that moved
// since that event.
func nativeShownChain(t *testing.T, member string, events map[int64]json.RawMessage, movedBack map[string]string) map[string]dispatch.Issue {
	t.Helper()
	type shown struct {
		Seq     int64 `json:"seq"`
		Payload struct {
			Parent    *string  `json:"parent"`
			Ancestors []string `json:"ancestors"`
		} `json:"payload"`
	}
	var latest shown
	for _, raw := range events {
		var event shown
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("read the event of %s: %v", member, err)
		}
		if event.Seq > latest.Seq {
			latest = event
		}
	}
	row := func(key string, parent *string) dispatch.Issue {
		return dispatch.Issue{Key: key, Project: "LEGION", Title: key, Status: "in_progress", Parent: parent, HandedOver: true, ResolvedRepo: "acme/widgets"}
	}
	rows := map[string]dispatch.Issue{member: row(member, latest.Payload.Parent)}
	for i, ancestor := range latest.Payload.Ancestors {
		var parent *string
		if i+1 < len(latest.Payload.Ancestors) {
			parent = &latest.Payload.Ancestors[i+1]
		}
		rows[ancestor] = row(ancestor, parent)
	}
	for key, parent := range movedBack {
		var under *string
		if parent != "" {
			under = &parent
		}
		rows[key] = row(key, under)
	}
	return rows
}

// TestANativeCloseCarriesTheCommitsItsWorkflowShowsDelivered: the issue worker applies a root's done
// with the commits the workflow snapshot it read shows delivered, the reported commit of each delivered
// attempt and the head of each merged pull request on a protected base, once each. An undelivered
// attempt, a delivered attempt with no report, a merged pull request on an unprotected base and an
// open one add none.
func TestANativeCloseCarriesTheCommitsItsWorkflowShowsDelivered(t *testing.T) {
	t.Parallel()
	const key = "LEGION-216"
	commit := func(c string) string { return strings.Repeat(c, 40) }
	closed := issueEvent(key, 3, "issue.closed", dispatch.Actor{Kind: "session", ID: "ses-architect"}, map[string]any{"key": key, "title": key,
		"status": record.DoneStatus, "rank": "A", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets",
		"changed": []string{"status", "closed_at"}, "closed_at": time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)})
	board := &nativeStopBoard{events: map[int64]json.RawMessage{1003: closed}}
	var applied intake.DispatchIssue
	capture := taskLifecycleFactWrite(func(_ context.Context, _ pgx.Tx, fact intake.Fact) error {
		applied, _ = fact.(intake.DispatchIssue)
		return nil
	})
	pool, records := isolatedOutboxPool(t), record.NewStore()
	queue := nativeStopQueue(t, pool, records, board, capture)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Status: record.DoneStatus, Revision: 3,
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "delivered", Delivered: true, Report: &report.Receipt{Facts: report.Facts{Commit: commit("a")}}},
			{ID: "undelivered", Report: &report.Receipt{Facts: report.Facts{Commit: commit("b")}}},
			{ID: "unreported", Delivered: true},
		},
		PullRequests: []dispatch.WorkflowPull{
			{Repository: "acme/widgets", Number: 1, Head: commit("c"), State: "merged", Protected: true},
			{Repository: "acme/widgets", Number: 2, Head: commit("d"), State: "merged"},
			{Repository: "acme/widgets", Number: 3, Head: commit("e"), State: "open", Protected: true},
			{Repository: "acme/widgets", Number: 4, Head: commit("a"), State: "merged", Protected: true},
		}}

	if err := queue.applyTaskCloseObservation(t.Context(), intake.IssueHint{Issue: key, Kind: "issue.closed", Revision: 3, Event: 1003}, snapshot, board.IssueEvent); err != nil {
		t.Fatalf("apply the done of %s: %v", key, err)
	}
	if want := []string{commit("a"), commit("c")}; applied.Key != key || applied.Type != "issue.closed" || !slices.Equal(applied.DeliveredCommits, want) {
		t.Fatalf("the applied done of %s = %q %s with delivered commits %v; want %v", key, applied.Key, applied.Type, applied.DeliveredCommits, want)
	}
}

// TestANativeAgentDoneOfAVerifyingRootEndsTheRunOnceDispatchShowsItsCarriedHeadDelivered drives an
// agent's done of a root in verifying whose change carries an unmerged head through the native issue
// worker. Legion runs the issue as a tree of its own, so its done takes the root route whether or not
// Dispatch still binds it to a task of a parent: where the workflow read at the done shows the head
// merged on a protected base, the run ends there and the head is proved. Where the merge comes after
// the done, the done is kept in verifying, and the read a pull_request.finalized asks for, which shows
// the merge, judges that done again and ends the run. A merge of another head judges it again too and
// keeps it in verifying, with the carried head unproved. A member whose parent event Dispatch's done
// row kept in its old tree, bound on a positional plan to a parent task of another tree, takes the
// same close, and its run ends there too.
func TestANativeAgentDoneOfAVerifyingRootEndsTheRunOnceDispatchShowsItsCarriedHeadDelivered(t *testing.T) {
	t.Parallel()
	const key, parent, oldRoot = "LEGION-217", "LEGION-300", "LEGION-310"
	head, other := strings.Repeat("9", 40), strings.Repeat("1", 40)
	mergedHead := func(commit string) []dispatch.WorkflowPull {
		return []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 7, Head: commit, State: "merged", Protected: true}}
	}
	architect := dispatch.Actor{Kind: "session", ID: "ses-architect"}
	person := dispatch.Actor{Kind: "user", ID: "reviewer"}
	for _, tc := range []struct {
		name      string
		bound     bool
		kept      bool
		movedLink bool
		atDone    []dispatch.WorkflowPull
		after     []dispatch.WorkflowPull
		ends      bool
	}{
		{name: "a parentless root whose head is merged at the done", atDone: mergedHead(head), ends: true},
		{name: "a root still bound to a Dispatch parent task whose head is merged at the done", bound: true, atDone: mergedHead(head), ends: true},
		{name: "a parentless root whose head merges after the done", after: mergedHead(head), ends: true},
		{name: "a held close whose historical link has moved by the time its head merges", movedLink: true, after: mergedHead(head), ends: true},
		{name: "a root still bound to a Dispatch parent task whose head merges after the done", bound: true, after: mergedHead(head), ends: true},
		{name: "a parentless root of which another head merges after the done", after: mergedHead(other)},
		{name: "a member a done row kept in its old tree, bound on a positional plan to a parent task of another tree, whose head is merged at the done",
			bound: true, kept: true, atDone: mergedHead(head), ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			root := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
				Title: key, Phase: phase.Verifying, Generation: 2, Status: "testing", DispatchStatus: "testing", Rank: "U", LastDispatchSeq: 2, HandedOver: true}
			payload := map[string]any{"key": key, "title": key, "status": record.DoneStatus, "rank": "U", "labels": []string{dispatch.LegionLabel},
				"resolved_repo": "acme/widgets", "changed": []string{"status", "closed_at"}, "closed_at": time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)}
			const linkOwner = "LEGION-311"
			if tc.movedLink {
				payload["external_links"] = []dispatch.IssueLink{{URL: aloneLinkURL}}
				putOutboxIssue(t, pool, records, record.Issue{Key: linkOwner, Tree: linkOwner, Title: linkOwner, Project: "LEGION",
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1,
					Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 6, HandedOver: true})
			}
			var bound *dispatch.WorkflowTaskReference
			if tc.bound {
				root.Parent, payload["parent"] = new(parent), parent
				bound = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/child"}
			}
			trees := []string{key}
			if tc.kept {
				root.Tree, root.Parent, root.Generation, root.LastDispatchSeq = oldRoot, new(oldRoot), 1, 1
				trees = []string{oldRoot, parent}
				for _, top := range trees {
					putOutboxIssue(t, pool, records, record.Issue{Key: top, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
						Tree: top, Title: top, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "M",
						LastDispatchSeq: 1, HandedOver: true})
				}
			}
			putOutboxIssue(t, pool, records, root)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				token, err := claim.ProjectToken("LEGION")
				if err != nil {
					return err
				}
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				for _, tree := range trees {
					if _, err := records.OpenTreeLifecycle(ctx, tx, token, tree, treelifecycle.AuthorityWorkflow); err != nil {
						return err
					}
				}
				_, err = tx.Exec(ctx, `insert into defects (issue, generation, kind, text, head, reported_at, carried_by, merged_at)
					values ($1, $5, 'unmerged_head', $2, $3, $4, $5, $4)`, key, "task t passed at "+head, head, time.Date(2026, 12, 31, 5, 0, 0, 0, time.UTC),
					int64(root.Generation))
				return err
			})
			finalized := issueEvent(key, 4, "pull_request.finalized", dispatch.Actor{Kind: "system", ID: "pull-request-finalized"},
				map[string]any{"repository": "acme/widgets", "number": 7, "state": "merged", "base": "main", "protected": true})
			board := &nativeStopBoard{events: map[int64]json.RawMessage{1003: issueEvent(key, 3, "issue.closed", architect, payload), 1004: finalized}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 3, "LEGION", quietLogger())
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.work.engine, queue.work.admission = engine, admission
			if tc.movedLink {
				queue.work.taskIssues = queue
				engine.UseNativeLinks(workflow.NativeLinks{Owns: queue.work.nativeLinkIssue, Owed: queue.work.wakeLinkDebt})
			}
			if tc.kept {
				board.events[1002] = nativeStatusMove(key, 2, person, "testing", map[string]any{"parent": parent, "changed": []string{"parent"}, "ancestors": []string{}})
				board.rows = map[string]dispatch.Issue{
					key:    {Key: key, Project: "LEGION", Title: key, Status: record.DoneStatus, Parent: new(parent), HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 3},
					parent: {Key: parent, Project: "LEGION", Title: parent, Status: "in_progress", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 1},
				}
				open := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "testing", Revision: 2, Parent: bound}
				queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &open}}
				if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: key, Kind: "issue.updated", Revision: 2, Event: 1002, ParentChanged: true}); err != nil {
					t.Fatalf("reconcile the parent event of %s: %v", key, err)
				}
				if kept := readIssue(t, pool, key); kept.Tree != oldRoot || kept.Generation != 1 {
					t.Fatalf("premise: %s after its parent event under %s, with Dispatch's row of it done since = tree %s, generation %d; want it kept in %s at generation 1",
						key, parent, kept.Tree, kept.Generation, oldRoot)
				}
			}
			read := func(hint intake.IssueHint, pulls []dispatch.WorkflowPull) *record.Issue {
				t.Helper()
				snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Status: record.DoneStatus, Labeled: true, Revision: hint.Revision,
					Parent: bound, PullRequests: pulls, People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: record.DoneStatus,
						IssueRevision: hint.Revision, Changed: &dispatch.WorkflowPeopleSource{EventID: 1003, Sequence: 3,
							At: time.Date(2026, 10, 23, 17, 0, 3, 0, time.UTC), Actor: architect}}}}
				if tc.kept {
					snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "child"}}}
				}
				queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
				if err := queue.reconcile(t.Context(), hint); err != nil {
					t.Fatalf("reconcile the %s of %s at %d: %v", hint.Kind, key, hint.Revision, err)
				}
				return readIssue(t, pool, key)
			}
			ended := func(issue *record.Issue) bool {
				return issue.Status == record.DoneStatus && issue.Phase != phase.Verifying
			}

			got := read(intake.IssueHint{Issue: key, Kind: "issue.closed", Revision: 3, Event: 1003}, tc.atDone)
			if tc.atDone != nil && !ended(got) {
				t.Fatalf("%s after the agent's done that Dispatch shows with its carried head merged = %s/%s, Dispatch's %s; want it done, out of verifying",
					key, got.Phase, got.Status, got.DispatchStatus)
			}
			if tc.atDone == nil && (got.Phase != phase.Verifying || got.Status != "testing") {
				t.Fatalf("%s after the agent's done that Dispatch shows with no merge = %s/%s; want it kept in verifying at testing", key, got.Phase, got.Status)
			}
			if tc.movedLink {
				if got.LinksSeq != 0 || got.LinksOwedSeq != 3 {
					t.Fatalf("the first close left links sequence %d and debt %d, want sequence 0 and debt 3", got.LinksSeq, got.LinksOwedSeq)
				}
				seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
					return recordtest.SeedPullRequestLinks(ctx, tx, linkOwner, record.PullRequestLink{Repo: "acme/widgets", Number: 8})
				})
			}
			if tc.after != nil {
				got = read(intake.IssueHint{Issue: key, Kind: "pull_request.finalized", Revision: 4, Event: 1004, Reload: true}, tc.after)
			}
			if tc.movedLink {
				var owner string
				if err := pool.QueryRow(t.Context(), `select issue from pull_request_links where repo = 'acme/widgets' and number = 8`).Scan(&owner); err != nil {
					t.Fatal(err)
				}
				if owner != linkOwner || got.LinksSeq != 0 || got.LinksOwedSeq != 3 {
					t.Errorf("rejudging the held close left owner %s, links sequence %d and debt %d, want %s, 0 and 3",
						owner, got.LinksSeq, got.LinksOwedSeq, linkOwner)
				}
			}
			if tc.ends && !ended(got) {
				t.Fatalf("%s after the read of its merge = %s/%s, Dispatch's %s; want its kept done judged again and the run ended", key, got.Phase, got.Status, got.DispatchStatus)
			}
			if !tc.ends && (got.Phase != phase.Verifying || got.Status != "testing") {
				t.Fatalf("%s after the read of a merge of another head = %s/%s; want it kept in verifying at testing", key, got.Phase, got.Status)
			}
			var proved bool
			if err := pool.QueryRow(t.Context(), `select unmerged_head_proved_at is not null from defects where issue = $1 and head = $2`, key, head).Scan(&proved); err != nil {
				t.Fatal(err)
			}
			if proved != tc.ends {
				t.Fatalf("the carried head of %s is proved delivered = %v, want %v", key, proved, tc.ends)
			}
		})
	}
}
