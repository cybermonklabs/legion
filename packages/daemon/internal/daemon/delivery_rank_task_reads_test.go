package daemon

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	rankWaitProject = "RANKWAIT"
	rankWaitParent  = "RANKWAIT-1"
	rankWaitChild   = "RANKWAIT-2"
	rankWaitStarts  = "admission waits for what this issue waits on"
	rankWaitEnds    = "admission no longer waits for what this issue waited on"
)

func TestARankPassKeepsTheChildWaitOfAParentOnAPositionalPlan(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRankWaitParent(t, pool, records)

	engine := workflow.New(records, workflow.Config{Project: rankWaitProject, Repositories: testRepositories}, log, workflowtest.Core)
	a := admit.New(records, engine, 1, rankWaitProject, log)
	var reads atomic.Int64
	a.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		reads.Add(1)
		return dispatch.WorkflowSnapshot{Issue: key, Project: rankWaitProject, Revision: 1, Status: "in_progress", Open: true,
			Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
			Plan: &dispatch.WorkflowPlan{ID: "default-" + key, Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "default"}}},
		}, nil
	}, func(string) {})
	w := &workflowRuntime{pool: pool, records: records, admission: a, handlers: []intake.Handler{engine, a},
		dispatchProject: rankWaitProject, bootID: "test", log: log, taskIssues: &taskIssueQueue{}}

	read, err := w.readOwedTaskAdmission(ctx)
	if err != nil {
		t.Fatalf("read Dispatch's workflow answers: %v", err)
	}
	if reads.Load() == 0 {
		t.Fatal("the read asked Dispatch for no workflow answer")
	}
	if _, err := w.applyAdmissionFact(read, "test-rank-wait", "tick:1", intake.ControllerTick{}); err != nil {
		t.Fatalf("apply the tick with Dispatch's answers: %v", err)
	}
	started := rankWaitLines(t, logs, rankWaitStarts)
	if len(started) != 1 || !slices.Equal(started[0], []string{rankWaitChild}) {
		t.Fatalf("after the tick the log names %s waiting on %v, want one wait on its open child %s:\n%s",
			rankWaitParent, started, rankWaitChild, logs.String())
	}
	if holders := slotHolders(t, pool); len(holders) != 0 {
		t.Fatalf("after the tick slots are held by %v, want none: %s gave its slot back for its child", holders, rankWaitParent)
	}

	w.applyRankFact(ctx, "delivery-rank-expired:rank-wait:1", intake.RankExpired{At: time.Now()})

	if ended := rankWaitLines(t, logs, rankWaitEnds); len(ended) != 0 {
		t.Fatalf("the rank pass ended %s's wait on %v while %s is still open; want the wait kept:\n%s",
			rankWaitParent, ended, rankWaitChild, logs.String())
	}
	if holders := slotHolders(t, pool); len(holders) != 0 {
		t.Fatalf("after the rank pass slots are held by %v, want none while %s waits on %s", holders, rankWaitParent, rankWaitChild)
	}
	if ask, asked := a.TakeRankAsk(); asked && (slices.Contains(ask.Returned, rankWaitParent) || slices.Contains(ask.Waiting, rankWaitParent)) {
		t.Fatalf("the rank pass put %s back in the line while it waits on %s: ask %+v", rankWaitParent, rankWaitChild, ask)
	}
}

func seedRankWaitParent(t *testing.T, pool *store.Pool, records record.Store) {
	t.Helper()
	ctx := t.Context()
	approved := 1
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: rankWaitParent, Tree: rankWaitParent, Project: rankWaitProject,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: rankWaitParent, Status: "in_progress",
			DispatchStatus: "in_progress", Phase: phase.Admitted, Generation: 1, HandedOver: true, Rank: "a"}, phase.Admitted); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: rankWaitParent, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: rankWaitParent, ArtifactID: "spec-" + rankWaitParent,
			LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		for _, reading := range []record.DispatchReading{
			{Key: rankWaitParent, Project: rankWaitProject, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)},
			{Key: rankWaitChild, Project: rankWaitProject, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(rankWaitParent), Blockers: record.Carry[[]string](nil)},
		} {
			if err := records.PutDispatchIssue(ctx, tx, reading); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s and its open child: %v", rankWaitParent, err)
	}
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken(rankWaitProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, project, rankWaitParent, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", rankWaitParent, err)
	}
}

func rankWaitLines(t *testing.T, logs *syncBuffer, message string) [][]string {
	t.Helper()
	var waits [][]string
	for _, line := range loggedLines(t, logs.String(), message) {
		if line["msg"] != message || line["issue"] != rankWaitParent {
			continue
		}
		var on []string
		blockers, _ := line["blockers"].([]any)
		for _, blocker := range blockers {
			key, _ := blocker.(string)
			on = append(on, key)
		}
		waits = append(waits, on)
	}
	return waits
}
