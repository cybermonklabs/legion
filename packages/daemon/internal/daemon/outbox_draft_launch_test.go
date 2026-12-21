package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestOutboxLaunchesWithNewerDesignDraft(t *testing.T) {
	t.Parallel()
	steps := config.DesignGateRootIssues.Steps()
	for _, draft := range []struct {
		name string
		gate *record.DesignGate
	}{
		{name: "recorded draft", gate: closedGate()},
		{name: "draft only in Dispatch", gate: startsGate()},
	} {
		for _, launch := range []struct {
			name  string
			issue string
			start func(*startsRig) record.SuperviseRequest
		}{
			{name: "first phase", issue: startsChild, start: func(r *startsRig) record.SuperviseRequest { return r.firstPhase(startsChild) }},
			{name: "merger", issue: startsRoot, start: (*startsRig).merger},
		} {
			t.Run(draft.name+"/"+launch.name, func(t *testing.T) {
				r := newStartsRig(t, steps, draft.gate)
				r.client.answers(startsNotStanding())
				r.recordWorkStart(launch.issue)
				if err := r.execute(launch.issue, launch.start(r)); err != nil {
					t.Fatalf("start with a newer draft: %v", err)
				}
				if got := r.spawns(); got != 1 {
					t.Fatalf("spawned %d sessions, want 1", got)
				}
				var seeds int
				if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind in ('gate_seed', 'pending_basis_seed')`).Scan(&seeds); err != nil {
					t.Fatal(err)
				}
				if reads := r.client.reads(); reads != 0 || seeds != 0 {
					t.Fatalf("start read %d approvals and queued %d retired reads, want neither", reads, seeds)
				}
			})
		}
	}
}
