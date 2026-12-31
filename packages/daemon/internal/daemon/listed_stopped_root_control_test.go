package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// S is a root a person moved to backlog at 2, which stopped it (stopped_by S, stop_seq 2). The
// person moved S back to todo at 3, and in one case retitled it at 4. The issue reconcile lists S
// at todo before the issue worker takes the todo's own event; then the issue worker applies the
// person's todo at 3 (applyLifecycle) and the owed admission pass runs.
//
// Spec INFRA-3570 v193 R36 (line 307): "A stopped root resumes only on a person's `todo` move."
const listedStopKey = "LEGION-420"

var listedStopPerson = dispatch.Actor{Kind: "user", ID: "alice"}

func listedStopLog(retitled bool) []json.RawMessage {
	log := []json.RawMessage{
		nativeStatusMove(listedStopKey, 2, listedStopPerson, "backlog", nil),
		nativeStatusMove(listedStopKey, 3, listedStopPerson, "todo", nil),
	}
	if retitled {
		log = append(log, nativeStatusMove(listedStopKey, 4, listedStopPerson, "todo", map[string]any{"title": "Retitled", "changed": []string{"title"}}))
	}
	return log
}

func newListedStopRig(t *testing.T, log []json.RawMessage) *nativeReadmitRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: listedStopKey, Tree: listedStopKey, Project: "LEGION", Title: listedStopKey,
		Phase: phase.Done, Generation: 1, OwnState: record.IssueDone, Status: "backlog", DispatchStatus: "backlog", Rank: "A", HandedOver: true,
		LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.ConfirmNeverMerged(ctx, tx, listedStopKey); err != nil {
			return err
		}
		if _, err := records.MarkStoppedBy(ctx, tx, []string{listedStopKey}, listedStopKey, "user:alice"); err != nil {
			return err
		}
		_, err := records.HoldStopSeq(ctx, tx, listedStopKey, listedStopKey, 2)
		return err
	})
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	handlers := admit.Handlers(records, "LEGION", engine, admission)
	client := &eventLogDispatch{logs: map[string][]json.RawMessage{listedStopKey: log}, logErrs: map[string]error{}}
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	w := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine, handlers: handlers, repositories: repos,
		defaultBranches: branches, dispatch: client, dispatchProject: "LEGION", projectID: "legion", bootID: "listed-stop",
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, nil, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), handlers
	w.taskIssues, w.life = queue, life
	return &nativeReadmitRig{t: t, w: w, client: client, queue: queue}
}

func (r *nativeReadmitRig) listedStop() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, listedStopKey)
	if got == nil {
		r.t.Fatalf("%s has no record", listedStopKey)
	}
	return *got
}

func (r *nativeReadmitRig) owedPass() {
	r.t.Helper()
	r.passes++
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), fmt.Sprintf("listed-stop-%d", r.passes), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the owed admission pass: %v", err)
	}
}

// TestAPersonsTodoResumesAStoppedRootThatAListingRecordedFirst runs the daemon's own entry points:
// the issue reconcile's listing (reconcileTaskAdmission and the owed pass that applies a retained
// listing), then the issue worker's apply of the person's todo (taskIssueQueue.applyLifecycle).
func TestAPersonsTodoResumesAStoppedRootThatAListingRecordedFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		listed   int64
		retitled bool
		relisted bool
	}{
		{name: "control: no listing, the person's todo alone"},
		{name: "a listing at the todo's own sequence", listed: 3},
		{name: "a listing at a later retitle's sequence", listed: 4, retitled: true},
		{name: "a listing at the todo's own sequence, then the issue reconcile's next listing", listed: 3, relisted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newListedStopRig(t, listedStopLog(tc.retitled))
			stopped := r.listedStop()
			if stopped.StoppedBy != listedStopKey || stopped.StopSeq != 2 || stopped.Phase != phase.Done || stopped.Generation != 1 || stopped.LastDispatchSeq != 2 {
				t.Fatalf("premise: %s stands at %s generation %d, stopped by %q at %d, Dispatch's %d; want its own stop at 2 on generation 1",
					listedStopKey, stopped.Phase, stopped.Generation, stopped.StoppedBy, stopped.StopSeq, stopped.LastDispatchSeq)
			}
			revision := int64(3)
			if tc.retitled {
				revision = 4
			}
			title := listedStopKey
			if tc.retitled {
				title = "Retitled"
			}
			summary := dispatch.IssueSummary{Key: listedStopKey, Title: title, Status: "todo", Rank: "A", HandedOver: true,
				ResolvedRepo: "acme/widgets", LastSeq: tc.listed}
			if tc.listed > 0 {
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the listing of %s at %d: %v", listedStopKey, tc.listed, err)
				}
				r.owedPass()
				listed := r.listedStop()
				t.Logf("after the listing at %d: %s generation %d, stopped by %q at %d, %s with Dispatch's %s at %d, in the workflow %t",
					tc.listed, listed.Phase, listed.Generation, listed.StoppedBy, listed.StopSeq, listed.Status, listed.DispatchStatus,
					listed.LastDispatchSeq, record.InWorkflow(listed))
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: listedStopKey, Project: "LEGION", Revision: revision, Open: true, Labeled: true,
				Status: "todo", Admission: dispatch.WorkflowAdmission{Eligible: true}}
			if _, err := r.queue.applyLifecycle(t.Context(), snapshot, nativeLifecycleHint(listedStopKey, 3), r.queue.work.dispatch.IssueEvent); err != nil {
				t.Fatalf("the issue worker's apply of the person's todo of %s at 3: %v", listedStopKey, err)
			}
			r.owedPass()
			if tc.relisted {
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the next listing of %s at %d: %v", listedStopKey, tc.listed, err)
				}
				r.owedPass()
			}
			got := r.listedStop()
			t.Logf("after the person's todo: %s generation %d, stopped by %q at %d, %s with Dispatch's %s at %d, in the workflow %t",
				got.Phase, got.Generation, got.StoppedBy, got.StopSeq, got.Status, got.DispatchStatus, got.LastDispatchSeq, record.InWorkflow(got))
			if got.StoppedBy != "" || got.Generation != 2 || !record.InWorkflow(got) {
				t.Fatalf("%s after the person's todo at 3 stands at %s generation %d, stopped by %q, in the workflow %t; "+
					"want it resumed at generation 2 (spec v193 R36: a stopped root resumes on a person's todo move)",
					listedStopKey, got.Phase, got.Generation, got.StoppedBy, record.InWorkflow(got))
			}
		})
	}
}
