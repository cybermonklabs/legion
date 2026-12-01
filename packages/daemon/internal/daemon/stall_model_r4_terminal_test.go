package daemon

import (
	"testing"
)

// A future retry may restore the architect: a transient terminal claim cannot consume history.
func TestStallR4HistoricalTerminal(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"r4-close", "r4-acquisition"} {
		t.Run(kind, func(t *testing.T) {
			head := 0
			if kind == "r4-acquisition" {
				head = -1
			}
			c := smDeliveryCase{
				rec: smRecord{phase: "testing", prState: "open", head: head, conflicting: -1, firstHead: -1,
					ask: smAsk{head: -1}, notice: smNotice{head: -1}, launches: map[string]int{"architect": 1}},
				row: smRow{kind: kind, role: "architect", head: head, phase: "testing"}, where: "R4 historical Notice, retired architect before a later retry",
			}
			smDeliverOnce(t, c, "retired claim")
		})
	}
}
