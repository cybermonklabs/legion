package question

import (
	"testing"
)

func TestReviewANumberInALinksWordsIsJudgedInATableOfTheWritersOwn(t *testing.T) {
	for _, tc := range []struct{ name, table string }{
		{"control: a whole number", "| Sailings a day |\n| --- |\n| 3 |"},
		{"a whole number in the words of a link", "| Sailings a day |\n| --- |\n| [3 sailings](1) |"},
		{"a whole number alone in the words of a link", "| Sailings a day |\n| --- |\n| [3](1) |"},
		{"a number that nothing gives in the words of a link", "| Mean wait |\n| --- |\n| [7.5 days](1) |"},
		{"a table in a quote", "> | Sailings a day |\n> | --- |\n> | 3 |"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const second = "The comment gives the sailings of [FERRY-7](1)."
			run := berthRun("What [FERRY-7](1) says:\n\n"+tc.table, second)
			outcome := ask(t, run, "how many sailings does FERRY-7 have")
			if len(run.inputs) != 2 {
				t.Errorf("the writer's own table is answered after %d draft as %q; want the table refused", len(run.inputs), outcome.Answer)
			}
		})
	}
}
