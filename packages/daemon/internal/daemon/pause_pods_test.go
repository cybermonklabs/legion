package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
// (store's Pause, project_pauses), and answers its id (insertLegionPause).
func openLegionPause(t *testing.T, pool *store.Pool, at time.Time) int64 {
	t.Helper()
	id, err := insertLegionPause(pool, at)
	if err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	return id
}

// insertLegionPause writes the row of a pause of project LEGION opened at at, as the operator's
// pause writes it (store's Pause, project_pauses), and answers its id or the error of the write
// rather than failing a test, so a hook on a machine's goroutine may call it.
func insertLegionPause(pool *store.Pool, at time.Time) (int64, error) {
	var id int64
	err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'the model provider is down') returning id`, at).Scan(&id)
	return id, err
}

// endLegionPause ends pause id at at, as the operator's resume ends it (store's Resume).
func endLegionPause(t *testing.T, pool *store.Pool, id int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update project_pauses
		set ended_at = $2, ended_by_kind = 'operator', ended_by_session = '' where id = $1`, id, at); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
}

// closeAuthorizingTrees returns the configured authorization for an issue close.
type closeAuthorizingTrees struct {
	outboxTrees
	act bool
}

func (c closeAuthorizingTrees) IssueSuspension(context.Context, string, store.IssueClose, func(string) bool) (bool, error) {
	return c.act, nil
}

// A close may delete the pod only when the store authorizes it.
func TestAnIssueCloseDeletesItsPodOnlyWithAuthorization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		act     bool
		deleted int
	}{
		{name: "the store authorizes the close", act: true, deleted: 1},
		{name: "the store refuses the close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			st := outboxTreeStore(t, pool, "LEGION-208")
			ctx := context.Background()
			rt := &releaseRuntime{Runtime: fake.NewRuntime()}
			runner := &outbox{supervisor: &supervisor{deps: supervise.Deps{Runtime: rt}},
				trees: closeAuthorizingTrees{outboxTrees: st, act: tc.act}, project: "legion", dispatchProject: "LEGION",
				log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.suspendIssue(ctx, record.OutboxRow{ID: 7, Issue: "LEGION-208"},
				record.IssueSuspend{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1}); err != nil {
				t.Fatalf("close the issue: %v", err)
			}
			if _, deleted := rt.reads(); deleted != tc.deleted {
				t.Fatalf("pod deletions = %d, want %d", deleted, tc.deleted)
			}
		})
	}
}
