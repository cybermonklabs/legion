package workflowcore_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// An issue's saved table is its entries, Highest rows and counter alone, and the project's outage
// row is the row alone, each as SaveAt writes it. A row saved in another shape, the project table
// of the release before the split per issue (its Table and Issues), is refused in either row, not
// read as an empty table that drops each obligation it holds, or as an outage row with no item open.
// The same apply over each row in its own shape is taken: the refusal is the shape's.
func TestATableOfAnotherShapeIsRefused(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	if len(r.table().Entries) == 0 {
		t.Fatal("the report opened no obligation: the case's premise")
	}
	for _, row := range []struct {
		what, read, write string
		refused           string
	}{
		{"the issue's table", `select state from core_issue_tables where core = $1 and project = 'LEGION' and issue = 'LEGION-208'`,
			`update core_issue_tables set state = $1 where core = $2 and project = 'LEGION' and issue = 'LEGION-208'`,
			"decode the obligation table of LEGION-208: json: unknown field"},
		{"the project's outage row", `select state from core_obligation_tables where core = $1 and project = 'LEGION'`,
			`update core_obligation_tables set state = $1 where core = $2 and project = 'LEGION'`,
			"decode the outage row of LEGION: json: unknown field"},
	} {
		var own []byte
		if err := r.pool.QueryRow(t.Context(), row.read, workflowcore.Name).Scan(&own); err != nil {
			t.Fatal(err)
		}
		other, err := json.Marshal(map[string]any{"Table": json.RawMessage(own), "Issues": nil})
		if err != nil {
			t.Fatal(err)
		}
		store := func(body []byte) {
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, row.write, body, workflowcore.Name)
				return err
			})
		}
		key := "again: " + row.what
		again := workflowcore.Event(issueKey, workflow.NewReport(0, report))

		store(other)
		if _, err := r.runner().Apply(t.Context(), issueKey, key, again); err == nil || !strings.Contains(err.Error(), row.refused) {
			t.Fatalf("the apply over %s in the shape before the split answered %v, want its unknown field refused (%q)", row.what, err, row.refused)
		}
		store(own)
		if _, err := r.runner().Apply(t.Context(), issueKey, key, again); err != nil {
			t.Fatalf("the apply over %s in its own shape answered %v, want it taken", row.what, err)
		}
	}
}
