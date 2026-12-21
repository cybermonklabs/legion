package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestLoadReadsExplicitPlanFromSelectedSource(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	if s := r.load(workflow.Event{}); s.ExplicitPlan || len(s.Tasks) != 1 {
		t.Fatalf("the stored default plan loaded as explicit=%t with %d tasks", s.ExplicitPlan, len(s.Tasks))
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, source, version, artifact_id, given_by, given_at)
			values ($1, 7, 'owner', 1, 'document', 'legion-legion-legion-208-architect', now())`, issueKey); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update plan_tasks set plan_version = 1 where issue = $1 and generation = 7`, issueKey)
		return err
	})
	if s := r.load(workflow.Event{}); !s.ExplicitPlan || len(s.Tasks) != 1 {
		t.Fatalf("the selected owner plan loaded as explicit=%t with %d tasks", s.ExplicitPlan, len(s.Tasks))
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from issue_plans where issue = $1 and generation = 7`, issueKey)
		return err
	})
	if s := r.load(workflow.Event{}); s.ExplicitPlan {
		t.Fatal("a generation without plan rows loaded as explicit")
	}
}
