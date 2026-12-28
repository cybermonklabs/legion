package workflowcore_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
)

func TestAProjectStateOfAnotherShapeIsRefused(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	saved := r.projectState()
	if len(saved.Table.Entries) == 0 {
		t.Fatal("the report opened no obligation: the case's premise")
	}
	own, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	other, err := json.Marshal(map[string]any{"Workflow": saved, "Delivery": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	store := func(body []byte) {
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update core_obligation_tables set state = $1 where core = $2 and project = 'LEGION'`, body, workflowcore.Name)
			return err
		})
	}
	again := workflowcore.Event(issueKey, workflow.NewReport(0, report))

	store(other)
	if _, err := r.runner().Apply(t.Context(), issueKey, "again", again); err == nil ||
		!strings.Contains(err.Error(), "decode the composed project state: json: unknown field") {
		t.Fatalf("the apply over the delivery route's shape answered %v, want its unknown field refused", err)
	}
	store(own)
	if _, err := r.runner().Apply(t.Context(), issueKey, "again", again); err != nil {
		t.Fatalf("the apply over the state's own shape answered %v, want it taken", err)
	}
}
