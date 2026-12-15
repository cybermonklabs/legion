package workflowcore_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The real stop-only delivery step asks for a stopped owner's session with
// EffectNeed. Until sessions wiring consumes it, the exact effect must remain
// durably pending across a runner restart; marking it carried would lose work.
func TestAStoppedOwnerNoticeKeepsItsNeedUnspent(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	owner := r.load(workflow.NewRestart(0)).Owner
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set role = 'gone-role' where issue = $1 and position = 2`, issueKey)
		return err
	})
	runner := workflowcore.Runner(r.pool, r.adapter()).WithClock(r.clock)
	if _, err := workflowcore.ApplyDelivery(t.Context(), runner, "LEGION", "owner-facts",
		delivery.NewFacts(0, owner, delivery.Facts{Recipient: true, Launch: 1})); err != nil {
		t.Fatal(err)
	}
	result, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
	if err != nil {
		t.Fatal(err)
	}
	var need delivery.Effect
	for _, effect := range result.Effects {
		if effect.Part == composed.PartDelivery && effect.Delivery.Kind == delivery.EffectNeed {
			need = effect.Delivery
		}
	}
	if need.ID == 0 || need.Need.Agent != owner || need.Need.Ref == "" {
		t.Fatalf("the real stop emitted need %+v, want a need for owner %s and its notice", need, owner)
	}
	var body []byte
	if err := r.pool.QueryRow(t.Context(), `select payload from core_delivery_pending where core = 'workflow' and project = 'LEGION' and effect = $1`, need.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var stored delivery.Effect
	if err := json.Unmarshal(body, &stored); err != nil {
		t.Fatal(err)
	}
	if stored != need {
		t.Fatalf("pending effect = %+v, want the exact emitted need %+v", stored, need)
	}
	// A fresh runner must not consume a Need merely by replaying the report.
	replay, err := workflowcore.Runner(r.pool, r.adapter()).WithClock(r.clock).Apply(t.Context(), issueKey, report.Key,
		workflowcore.Event(issueKey, workflow.NewReport(0, report)))
	if err != nil || !replay.Repeat {
		t.Fatalf("report replay = %+v, %v; want the original result", replay, err)
	}
	if n := r.count(`select count(*) from core_delivery_pending where core = 'workflow' and project = 'LEGION' and effect = $1`, need.ID); n != 1 {
		t.Errorf("pending need rows after restart = %d, want 1", n)
	}
}
