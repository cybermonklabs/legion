package question

import (
	"slices"
	"strings"
	"testing"
)

func TestAQuestionThatAlsoAsksHowManyAreOpenIsGivenTheServersOpenCount(t *testing.T) {
	const (
		closedInNovember = "/api/v2/issues?closed_from=2026-11-01T00%3A00%3A00Z&closed_to=2026-12-01T00%3A00%3A00Z&limit=1&offset=0&project=OPS"
		openOfOps        = "/api/v2/issues?limit=1&offset=0&open=true&project=OPS"
	)
	for _, c := range []struct {
		name string
		also bool
	}{
		{name: "a question that also asks how many are open", also: true},
		{name: "control: a question about the closed ones alone"},
	} {
		run := opsRun(1203, "Of OPS, 926 are open and 11 closed in November.")
		run.reads[closedInNovember] = `{"items":[],"total":11}`
		run.reads[openOfOps] = `{"items":[],"total":926}`
		run.yes = map[string]bool{aspectListing: true, aspectCount: true, pickAlsoOpen: c.also}
		run.picks = map[string]string{pickShape: shapeNumber, pickGroup: "none", pickLabel: "any", pickAssignee: "any", pickStatus: "any",
			pickScope: "OPS", pickSpan: "2026-11", pickWhen: "closed"}
		if _, err := Answer(t.Context(), run, Request{Words: "how many open issues does OPS have, and how many closed in November", Now: noon}); err != nil {
			t.Fatal(err)
		}
		facts := factsOf(run)
		if !strings.Contains(facts, ": 11.") {
			t.Errorf("%s: the count of the issues closed in November is not given:\n%.3000s", c.name, facts)
		}
		if got := slices.Contains(readPaths(run), openOfOps) && strings.Contains(facts, ": 926."); got != c.also {
			t.Errorf("%s: the server's count of the open issues of OPS is read and given %t, want %t: %v\n%.3000s", c.name, got, c.also, readPaths(run), facts)
		}
	}
}
