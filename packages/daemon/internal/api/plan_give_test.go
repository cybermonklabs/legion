package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type planWorld struct {
	h                *harness
	engine           *workflow.Engine
	root, sub, third liveClaim
}

func newPlanWorld(t *testing.T, recorded bool) planWorld {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories})
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	parent := "LEGION-208"
	h.handoffs.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &parent},
	}
	members := []string{"LEGION-211", "LEGION-212"}
	if recorded {
		members = append(members, "LEGION-209")
	}
	for _, key := range members {
		seedMember(t, h, key, "LEGION-208")
	}
	return planWorld{h: h, engine: engine, root: newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect),
		sub: newLiveClaimIn(t, h, "LEGION-208", "LEGION-211", claim.RoleArchitect), third: newLiveClaimIn(t, h, "LEGION-208", "LEGION-212", claim.RoleArchitect)}
}

func legacyReader(t *testing.T) (planWorld, dispatch.DocumentBlock, dispatch.DocumentBlock) {
	t.Helper()
	w := newPlanWorld(t, true)
	a := taskBlock("a", "implementer reviewer")
	b := needing(taskBlock("b", "reviewer"), childRef("a"))
	err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: childDoc, GivenBy: w.root.token, GivenAt: time.Now()}
		tasks := []record.PlanTask{
			{Issue: v.Issue, Generation: 1, PlanVersion: 1, Task: "a", BlockText: a.Text, State: record.TaskWaiting},
			{Issue: v.Issue, Generation: 1, PlanVersion: 1, Task: "b", BlockText: b.Text, Needs: []string{"a"}, State: record.TaskDone,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: v.Issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Issue: v.Issue, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
			{Issue: v.Issue, Generation: 1, Task: "b", Position: 1, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
		}
		return record.NewStore().PutPlan(ctx, tx, v, tasks, steps)
	})
	if err != nil {
		t.Fatalf("record the legacy plan: %v", err)
	}
	return w, a, b
}

func TestAFreshRunGivesAnUnpreparedTaskFromAnEarlierPlanItsImplementer(t *testing.T) {
	t.Parallel()
	w, _, _ := legacyReader(t)
	if _, err := w.h.store.Pool().Exec(t.Context(), `update issues set generation = 2 where key = 'LEGION-209'`); err != nil {
		t.Fatalf("record a fresh generation: %v", err)
	}
	w.firstStep(t)
	var previous, current, upstream, steps string
	if err := w.h.store.Pool().QueryRow(t.Context(), `select old.state, copy.state, upstream.state,
		(select string_agg(position || ' ' || role, ', ' order by position) from retained_roles
			where issue = copy.issue and generation = copy.generation and task = copy.task)
		from plan_tasks old join plan_tasks copy on copy.issue = old.issue and copy.task = old.task
		join plan_tasks upstream on upstream.issue = copy.issue and upstream.generation = copy.generation and upstream.task = 'a'
		where old.issue = 'LEGION-209' and old.generation = 1 and old.task = 'b' and copy.generation = 2`).
		Scan(&previous, &current, &upstream, &steps); err != nil {
		t.Fatalf("read both runs' task rows: %v", err)
	}
	if previous != "done" || current != "waiting" || upstream != "running" || steps != "1 implementer, 2 reviewer" {
		t.Fatalf("prior b=%q, fresh b=%q with steps %q, upstream a=%q; want the earlier work preserved, b waiting with an implementer before its reviewer, and a running",
			previous, current, steps, upstream)
	}
}

func (w planWorld) firstStep(t *testing.T) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		issue, err := record.NewStore().Issue(ctx, tx, "LEGION-209")
		if err != nil || issue == nil {
			return errors.Join(err, errors.New("LEGION-209 is not recorded"))
		}
		ctx = w.engine.OpenFact(ctx)
		if err := w.engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return w.engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first step of LEGION-209: %v", err)
	}
}
