package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	importedEndsID   = "7d3f0c52-91a4-4b6e-8c27-3e5a1f9b0d64"
	importedEndsPlan = "2a6c9e14-58b3-4d70-9f1e-6b4d8a2c7e35"
	importedEndsTeam = "c41e7b90-3d25-4a8f-b6e2-9f0a5d1c8e73"
	importedEndsRun  = "e8b2d4f6-1a3c-4e5b-9d7f-0c2a4e6b8d13"
)

type importedEndsBoard struct {
	issue   record.Issue
	skew    time.Duration
	mu      sync.Mutex
	view    *dispatch.WorkflowSnapshot
	imports int
	unknown []string
}

func (b *importedEndsBoard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	revision := b.issue.LastDispatchSeq
	if b.view != nil {
		revision = b.view.Revision
	}
	if serveQuietHistory(w, r, b.issue.Key, revision) {
		return
	}
	switch r.Method + " " + r.URL.Path {
	case http.MethodPut + " /api/v2/issues/" + b.issue.Key + "/workflow/import":
		var input dispatch.TaskWorkflowImport
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Plan == nil {
			b.unknown = append(b.unknown, fmt.Sprintf("an import with no plan or that does not decode: %v", err))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.imports++
		view := importedEndsView(b.issue, input, time.Now().UTC().Add(b.skew))
		b.view = &view
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
	case http.MethodGet + " /api/v2/issues/" + b.issue.Key + "/workflow":
		if b.view == nil {
			b.unknown = append(b.unknown, "a read of the workflow before any import")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(b.view)
	default:
		b.unknown = append(b.unknown, r.Method+" "+r.URL.Path)
		http.NotFound(w, r)
	}
}

func importedEndsView(issue record.Issue, input dispatch.TaskWorkflowImport, at time.Time) dispatch.WorkflowSnapshot {
	plan := input.Plan.WorkflowPlan
	plan.Tasks = nil
	view := dispatch.WorkflowSnapshot{Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true,
		Revision: issue.LastDispatchSeq + 1, Plan: &plan}
	for _, task := range input.Plan.Tasks {
		plan.Tasks = append(plan.Tasks, task.WorkflowTask)
		slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: task.ID + "-block", Role: task.Role, Authored: true, TeamRun: input.TeamRun}
		if slices.Contains(input.Stopped, task.ID) {
			slot.ClosedAt, slot.ReleaseID = &at, uuid.NewString()
		}
		if slices.Contains(input.CompletedWithoutCommit, task.ID) {
			slot.ClosedAt, slot.CompletedWithoutCommit, slot.State = &at, true, "done"
		}
		for _, attempt := range input.Attempts {
			if attempt.Task != task.ID || !attempt.Result {
				continue
			}
			started := at
			if attempt.StartedAt != nil {
				started = *attempt.StartedAt
			}
			slot.LastMovedAt, slot.State = &started, "done"
			view.Attempts = append(view.Attempts, dispatch.WorkflowAttempt{ID: attempt.ID, Task: task.ID, TaskKey: slot.Key,
				TeamRun: attempt.TeamRun, PlanID: plan.ID, Definition: task.WorkflowTask, StartedAt: &started,
				Report: attempt.Report, Decision: attempt.Decision, PassStands: true})
		}
		view.Tasks = append(view.Tasks, slot)
	}
	return view
}

func importedEndsInput(issue string, legacy time.Time) dispatch.TaskWorkflowImport {
	return dispatch.TaskWorkflowImport{
		TeamRun: importedEndsTeam, ID: importedEndsID,
		Plan: &dispatch.TaskImportPlan{
			WorkflowPlan: dispatch.WorkflowPlan{ID: importedEndsPlan, Generation: 1, Source: "default", Version: new(2)},
			Tasks: []dispatch.TaskImportPlanTask{
				{WorkflowTask: dispatch.WorkflowTask{ID: "work", Role: "tester"}},
				{WorkflowTask: dispatch.WorkflowTask{ID: "check", Role: "reviewer", Attests: []string{"work"}}},
				{WorkflowTask: dispatch.WorkflowTask{ID: "docs", Role: "implementer"}},
				{WorkflowTask: dispatch.WorkflowTask{ID: "later", Role: "tester"}},
			},
		},
		Attempts: []dispatch.TaskImportAttempt{{
			ID: importedEndsRun, Task: "work", TeamRun: importedEndsTeam, Result: true, StartedAt: &legacy, Decision: "pass",
			Report: &report.Receipt{ID: uuid.NewString(), Issue: issue, Run: importedEndsRun, Session: "legacy-tester",
				Status: report.Applied, Facts: report.Facts{Summary: "The work passed its test.", Verdict: "pass", Body: "{}"}},
		}},
		Stopped:                []string{"check"},
		CompletedWithoutCommit: []string{"docs"},
	}
}

type importedEndsRig struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	issue    record.Issue
	logs     *syncBuffer
	board    *importedEndsBoard
	client   *dispatch.HTTPClient
	toldFrom time.Time
}

func newImportedEndsRig(t *testing.T, skew time.Duration) *importedEndsRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordTaskEndsToldFrom(ctx, tx, issue.Project, time.Now().UTC())
	}); err != nil {
		t.Fatalf("record that this release tells the task ends of %s: %v", issue.Project, err)
	}
	r := &importedEndsRig{t: t, pool: pool, records: records, issue: issue, logs: &syncBuffer{},
		board: &importedEndsBoard{issue: issue, skew: skew}}
	if err := pool.QueryRow(t.Context(), `select processed_at from processed_events where source = $1 and event_id = $2`,
		taskEndsToldFromSource, issue.Project).Scan(&r.toldFrom); err != nil {
		t.Fatalf("read when this release took over the task ends of %s: %v", issue.Project, err)
	}
	server := httptest.NewServer(r.board)
	t.Cleanup(server.Close)
	r.client = dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	return r
}

func (r *importedEndsRig) stage(input dispatch.TaskWorkflowImport, importedAt *time.Time) {
	r.t.Helper()
	payload, err := json.Marshal(input)
	if err != nil {
		r.t.Fatal(err)
	}
	var receipt any
	if importedAt != nil {
		answer, err := json.Marshal(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
		if err != nil {
			r.t.Fatal(err)
		}
		receipt = string(answer)
	}
	if _, err := r.pool.Exec(r.t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
		values ($1, $2, $3::uuid, 1, '[]', '{}', $4::jsonb, $5::jsonb, $6::timestamptz)`,
		r.issue.Key, r.issue.Project, input.ID, string(payload), receipt, importedAt); err != nil {
		r.t.Fatalf("stage the import of %s: %v", r.issue.Key, err)
	}
}

func (r *importedEndsRig) imports() int {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	return r.board.imports
}

func (r *importedEndsRig) reconcile() {
	r.t.Helper()
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatch: r.client, dispatchProject: r.issue.Project,
		log: slog.New(slog.NewJSONHandler(r.logs, nil)), now: time.Now}
	queue, err := newTaskIssueQueue(w, r.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		r.t.Fatal(err)
	}
	queue.prepare = w.prepareTaskWorkflow
	if err := queue.reconcile(r.t.Context(), intake.IssueHint{Issue: r.issue.Key, Reload: true}); err != nil {
		r.t.Fatalf("reconcile %s: %v", r.issue.Key, err)
	}
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	if len(r.board.unknown) != 0 {
		r.t.Fatalf("the daemon asked Dispatch for what the test does not serve: %q", r.board.unknown)
	}
}

func (r *importedEndsRig) told() []string {
	r.t.Helper()
	var ends []string
	for _, notice := range writtenNotices(r.t, r.pool, r.issue.Key, taskFinishedKind) {
		if notice.TaskFinished == nil {
			r.t.Fatalf("a task-finished notice carries no end: %+v", notice)
		}
		ends = append(ends, notice.TaskFinished.Task+" "+notice.TaskFinished.Ended)
	}
	return ends
}

func (r *importedEndsRig) silenced() []string {
	r.t.Helper()
	var counts []string
	for _, line := range linesOf(r.t, r.logs, taskEndsBeforeTakeOverLine) {
		counts = append(counts, fmt.Sprint(line["ends"]))
	}
	return counts
}

func (r *importedEndsRig) importedAt() *time.Time {
	r.t.Helper()
	var at *time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select imported_at from task_workflow_imports where issue = $1`, r.issue.Key).Scan(&at); err != nil {
		r.t.Fatalf("read when %s was imported: %v", r.issue.Key, err)
	}
	return at
}

func (r *importedEndsRig) slot(id string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	for _, slot := range r.board.view.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	r.t.Fatalf("Dispatch shows no slot of %s", id)
	return dispatch.WorkflowTaskSlot{}
}

// TestAFirstImportTellsTheArchitectNoneOfTheTaskEndsItCarried boots a release, then has it make
// the first import of an issue's tasks into Dispatch: a task the release before stopped, a task it
// completed without a commit, and a task that passed two days before and that the stopped task
// attests. Dispatch closes the two slots at the time of the import, on its own clock, and that
// close also dates the attested task's end, so all three ends carry a time after the take-over.
// None of them is new, so the architect is told none, and one line counts the three. This holds
// whether Dispatch's clock agrees with the daemon's database, runs an hour ahead of it or an hour
// behind it, and a second read of the same workflow tells nothing either.
func TestAFirstImportTellsTheArchitectNoneOfTheTaskEndsItCarried(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{
		{name: "the clocks agree"},
		{name: "Dispatch's clock runs an hour ahead", skew: time.Hour},
		{name: "Dispatch's clock runs an hour behind", skew: -time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newImportedEndsRig(t, tc.skew)
			r.stage(importedEndsInput(r.issue.Key, r.toldFrom.Add(-48*time.Hour)), nil)
			r.reconcile()
			importedAt := r.importedAt()
			if imports := r.imports(); imports != 1 || importedAt == nil || importedAt.Before(r.toldFrom) {
				t.Fatalf("the reconcile sent %d imports and recorded the import at %v, want one import recorded at or after the take-over at %s",
					imports, importedAt, r.toldFrom)
			}
			if stopped := r.slot("check"); tc.skew >= 0 && (stopped.ClosedAt == nil || !stopped.ClosedAt.After(r.toldFrom)) {
				t.Fatalf("Dispatch closed the stopped slot at %v, want after the take-over at %s: the test shows nothing otherwise",
					stopped.ClosedAt, r.toldFrom)
			}
			if told, silenced := r.told(), r.silenced(); len(told) != 0 || !slices.Equal(silenced, []string{"3"}) {
				t.Fatalf("the first read after the import told the architect %q and counted %q silenced ends, want nothing told and one line of 3 ends",
					told, silenced)
			}
			r.reconcile()
			if told, silenced := r.told(), r.silenced(); len(told) != 0 || len(silenced) != 1 {
				t.Fatalf("a second read told the architect %q and logged %d lines of silenced ends, want nothing told and the one line", told, len(silenced))
			}
		})
	}
}

// TestATaskEndAfterTheFirstReadOfAnImportedIssueIsToldOnce has a release import an issue's tasks
// and read them once, then a person stops a task that was open at the import. That stop is new, so
// the architect is told it once, also after a second read, and none of the ends the import carried.
func TestATaskEndAfterTheFirstReadOfAnImportedIssueIsToldOnce(t *testing.T) {
	t.Parallel()
	r := newImportedEndsRig(t, 0)
	r.stage(importedEndsInput(r.issue.Key, r.toldFrom.Add(-48*time.Hour)), nil)
	r.reconcile()
	if told := r.told(); len(told) != 0 {
		t.Fatalf("the first read after the import told the architect %q, want nothing", told)
	}
	if later := r.slot("later"); later.ClosedAt != nil {
		t.Fatalf("Dispatch shows the later task's slot closed at %v after the import, want it open", later.ClosedAt)
	}
	r.board.mu.Lock()
	stopped := time.Now().UTC()
	for i := range r.board.view.Tasks {
		if r.board.view.Tasks[i].ID == "later" {
			r.board.view.Tasks[i].ClosedAt, r.board.view.Tasks[i].ReleaseID = &stopped, uuid.NewString()
		}
	}
	r.board.view.Revision++
	r.board.mu.Unlock()
	r.reconcile()
	r.reconcile()
	if told := r.told(); !slices.Equal(told, []string{"later stopped"}) {
		t.Fatalf("after a person stopped the later task the reads told the architect %q, want that stop once", told)
	}
}

// TestTheFirstReadOfAnIssueThisReleaseDidNotImportTellsTheEndsAfterTheTakeOver reads, for the first
// time after the take-over, an issue that an earlier release imported and an issue that had no
// import. Each shows a task stopped before the take-over and a task stopped after it. The architect
// is told the later stop alone, and one line counts the earlier one.
func TestTheFirstReadOfAnIssueThisReleaseDidNotImportTellsTheEndsAfterTheTakeOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		imported bool
	}{
		{name: "imported by an earlier release", imported: true},
		{name: "never imported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newImportedEndsRig(t, 0)
			before, after := r.toldFrom.Add(-time.Hour), r.toldFrom.Add(time.Minute)
			input := importedEndsInput(r.issue.Key, r.toldFrom.Add(-48*time.Hour))
			input.Stopped, input.CompletedWithoutCommit, input.Attempts = []string{"check"}, nil, nil
			view := importedEndsView(r.issue, input, before)
			for i := range view.Tasks {
				if view.Tasks[i].ID == "later" {
					view.Tasks[i].ClosedAt, view.Tasks[i].ReleaseID = &after, uuid.NewString()
				}
			}
			r.board.mu.Lock()
			r.board.view = &view
			r.board.mu.Unlock()
			if tc.imported {
				r.stage(input, &before)
			}
			r.reconcile()
			if imports := r.imports(); imports != 0 {
				t.Fatalf("the reconcile sent %d imports, want none", imports)
			}
			if told, silenced := r.told(), r.silenced(); !slices.Equal(told, []string{"later stopped"}) || !slices.Equal(silenced, []string{"1"}) {
				t.Fatalf("the first read told the architect %q and counted %q silenced ends, want the stop after the take-over told and one line of 1 end",
					told, silenced)
			}
		})
	}
}
