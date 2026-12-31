package daemon

import (
	"fmt"
	"os"
	"testing"
)

var probeEdits = append([]rootEdit{
	{name: "an unbinding", field: "parent", before: liveParent, bound: true, unbinds: true},
}, taskEdits...)

func TestProbeBoundRootsInEveryOrder(t *testing.T) {
	t.Parallel()
	for _, history := range rootHistories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			for order := range readOrders {
				for _, edit := range probeEdits {
					got := endOfHistory(t, edit, history, order)
					mark := "ok"
					if history.ends != "" && got.Ends != history.ends {
						mark = "WRONG"
					} else if got.Failing != "" {
						mark = "FAILING"
					}
					fmt.Fprintf(os.Stdout, "PROBE|%s|%s|%s|%s|want=%s|%+v\n", mark, edit.name, order, history.name, history.ends, got)
				}
			}
		})
	}
}
