package question

import (
	"testing"
)

func TestReviewATableOfTheWritersOwnHoldsNoOtherFormOfANumber(t *testing.T) {
	for _, tc := range []struct{ name, table, number string }{
		{"control: a whole number", "| Sailings a day |\n| --- |\n| 3 |", "| 3 |"},
		{"a mean with a decimal that no source gives", "| Mean wait |\n| --- |\n| 7.5 days |", "7.5"},
		{"a number joined to its unit that no source gives", "| Mean wait |\n| --- |\n| 9d |", "9d"},
		{"a number in the second sentence of a cell", "| Ferry | What it says |\n| --- | --- |\n| Harbour | It sails daily. It has 3 sailings a day. It is open. |", "3"},
		{"a row with no bar", "| Sailings a day |\n| --- |\n3", "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const second = "The comment gives the sailings of [FERRY-7](1)."
			run := berthRun("What [FERRY-7](1) says:\n\n"+tc.table, second)
			outcome := ask(t, run, "how many sailings does FERRY-7 have")
			if len(run.inputs) != 2 {
				t.Errorf("the writer's own table with %q is answered after %d draft as %q; want the table refused", tc.number, len(run.inputs), outcome.Answer)
			}
		})
	}
}
