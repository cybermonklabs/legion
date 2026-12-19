package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// factCollector is a handler that keeps every fact it is handed.
type factCollector struct{ facts []intake.Fact }

func (c *factCollector) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	c.facts = append(c.facts, fact)
	return intake.Result{}, nil
}

// Decision 22 of dispatch://INFRA-3759: the resume's one admission pass is a fact of its own,
// intake.ProjectResumed, applied through the workflow's handlers and keyed on the ended pause, so
// a resume applies it once and the resume of another pause applies its own. It is no controller
// tick, which would queue a tick notice (internal/admit's
// TestTheResumesPassPromotesAndQueuesNoTickNotice holds what admission does with it).
func TestTheResumesPassIsAFactOfItsOwnAppliedOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	collector := &factCollector{}
	p := &projectPause{project: "LEGION", log: quietLogger(),
		workflow: &workflowRuntime{pool: pool, handlers: []intake.Handler{collector}, log: quietLogger()}}

	p.applyResumePass(context.Background(), store.Pause{ID: 7}, "project-resumed:LEGION:7")
	p.applyResumePass(context.Background(), store.Pause{ID: 7}, "project-resumed:LEGION:7")
	p.applyResumePass(context.Background(), store.Pause{ID: 8}, "project-resumed:LEGION:8")

	if len(collector.facts) != 2 || collector.facts[0] != (intake.ProjectResumed{Pause: 7}) || collector.facts[1] != (intake.ProjectResumed{Pause: 8}) {
		t.Fatalf("facts applied = %#v, want one ProjectResumed for pause 7 and one for pause 8", collector.facts)
	}
}

// openLegionPause opens a pause of project LEGION at at, as the operator's pause writes its row
// (store's Pause, project_pauses), and answers its id.
func openLegionPause(t *testing.T, pool *store.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'the model provider is down') returning id`, at).Scan(&id); err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	return id
}

// endLegionPause ends pause id at at, as the operator's resume ends it (store's Resume).
func endLegionPause(t *testing.T, pool *store.Pool, id int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update project_pauses
		set ended_at = $2, ended_by_kind = 'operator', ended_by_session = '' where id = $1`, id, at); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
}
