package intake

//ci:reads packages/daemon/**/*.go TestOnlyTheStoreLayerHoldsIntakeSQL walks production Go files under packages/daemon.

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

var intakeSQLWalks = map[string]func() (claimwalk.Result, error){
	"consumer_positions":     intakeSQLWalk("consumer_positions"),
	"processed_events":       intakeSQLWalk("processed_events"),
	"intake_epochs":          intakeSQLWalk("intake_epochs"),
	"inbox_receipts":         intakeSQLWalk("inbox_receipts"),
	"dispatch_label_setters": intakeSQLWalk("dispatch_label_setters"),
}

func intakeSQLWalk(table string) func() (claimwalk.Result, error) {
	return sync.OnceValues(func() (claimwalk.Result, error) {
		root, err := testcheckout.Path("../..")
		if err != nil {
			return claimwalk.Result{}, err
		}
		return claimwalk.Walk(root, table)
	})
}

func TestOnlyTheStoreLayerHoldsIntakeSQL(t *testing.T) {
	t.Parallel()
	for table, walk := range intakeSQLWalks {
		table, walk := table, walk
		t.Run(table, func(t *testing.T) {
			result, err := walk()
			if err != nil {
				t.Fatalf("walk %s: %v", table, err)
			}
			seenMark := false
			for _, statement := range result.Statements {
				if statement.Package == "internal/record" && statement.Function == "Postgres.MarkProcessed" {
					seenMark = true
				}
				if statement.Package != "internal/record" && statement.Package != "internal/store" {
					t.Errorf("%s:%d: %s sends a statement on %s outside the store layer", statement.File, statement.Line, statement.Key(), table)
				}
			}
			if table == "processed_events" && !seenMark {
				t.Fatal("the walk saw no statement of processed_events, so it cannot say none is outside the store layer")
			}
		})
	}
}
