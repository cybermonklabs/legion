package workflowcore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
)

func TestAReloadsMintedIsNeverBelowTheHighestCommittedId(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	var highest core.EffectID
	if err := r.pool.QueryRow(t.Context(), `select greatest(
		coalesce((select max(id) from core_effects where core = 'workflow' and subject = $1), 0),
		coalesce((select max((payload->'obligation'->>'episode')::bigint) from outbox where kind = 'core_point' and payload->>'core' = 'workflow' and issue = $1), 0),
		coalesce((select max((e->'ID'->>'Episode')::bigint) from core_obligation_tables, jsonb_array_elements(state->'Table'->'Entries') e where core = 'workflow' and project = 'LEGION'), 0)
	)`, issueKey).Scan(&highest); err != nil {
		t.Fatal(err)
	}
	if highest == 0 {
		t.Fatal("no committed effect id was found: the case's premise")
	}
	minted := r.load(workflow.Event{}).LastEffect
	if minted < highest {
		t.Fatalf("a reload's minted = %d, below the highest committed id %d", minted, highest)
	}
}
