package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A reload's minted (State.LastEffect) is never below the highest effect id any committed store
// references: the ids the runner keeps (core_effects) and the episodes the issue's obligation table
// and its points hold, each the id of the effect that opened it. The runner mints every new effect
// it (corerun's mintedInOrder), so a reload below it would mint an id an open obligation already
// names. The planted fault lowers the loaded minted, and the test then fails.
func TestAReloadsMintedIsNeverBelowTheHighestCommittedId(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	var highest core.EffectID
	if err := r.pool.QueryRow(t.Context(), `select greatest(
		coalesce((select max(id) from core_effects where core = 'workflow' and subject = $1), 0),
		coalesce((select max((payload->'obligation'->>'episode')::bigint) from outbox where kind = 'core_point' and payload->>'core' = 'workflow' and issue = $1), 0),
		coalesce((select max((e->'ID'->>'Episode')::bigint) from core_issue_tables, jsonb_array_elements(coalesce(nullif(state->'Entries', 'null'), '[]')) e
			where core = 'workflow' and project = 'LEGION' and issue = $1), 0)
	)`, issueKey).Scan(&highest); err != nil {
		t.Fatal(err)
	}
	if highest == 0 {
		t.Fatal("no committed effect id was found: the case's premise")
	}
	minted := r.load(workflow.NewRestart(0)).LastEffect
	if minted < highest {
		t.Fatalf("a reload's minted = %d, below the highest committed id %d", minted, highest)
	}
}
