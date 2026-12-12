package intake

//ci:reads packages/daemon/**/*.go TestOnlyTheStoreLayerHoldsIntakeSQL walks production Go files under packages/daemon.

import (
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// intakeTables are the tables whose statements intake owns. Each must have a statement in the
// store layer, so a walk that finds nothing fails instead of passing vacuously.
var intakeTables = []string{"processed_events", "intake_epochs", "intake_failures"}

func TestOnlyTheStoreLayerHoldsIntakeSQL(t *testing.T) {
	t.Parallel()
	root, err := testcheckout.Path("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range intakeTables {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			result, err := claimwalk.Walk(root, table)
			if err != nil {
				t.Fatalf("walk %s: %v", table, err)
			}
			inStore := 0
			for _, statement := range result.Statements {
				if statement.Package == "internal/record" || statement.Package == "internal/store" {
					inStore++
					continue
				}
				t.Errorf("%s:%d: %s sends a statement on %s outside the store layer", statement.File, statement.Line, statement.Key(), table)
			}
			if inStore == 0 {
				t.Fatalf("the walk saw no statement on %s in the store layer, so it cannot say none is outside it", table)
			}
		})
	}
}
