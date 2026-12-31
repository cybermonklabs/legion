package question

import (
	"fmt"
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
		name, words string
		also, reads bool
	}{
		{name: "the decision says it also asks", words: "of OPS, how many are left and how many closed in November", also: true, reads: true},
		{name: "the words ask how many are open", words: "how many open issues does OPS have, and how many closed in November", reads: true},
		{name: "control: a question about the closed ones alone", words: "how many issues of OPS closed in November"},
	} {
		run := opsRun(1203, "Of OPS, 926 are open and 11 closed in November.")
		run.reads[closedInNovember] = `{"items":[],"total":11}`
		run.reads[openOfOps] = `{"items":[],"total":926}`
		run.yes = map[string]bool{aspectListing: true, aspectCount: true, pickAlsoOpen: c.also}
		run.picks = map[string]string{pickShape: shapeNumber, pickGroup: "none", pickLabel: "any", pickAssignee: "any", pickStatus: "any",
			pickScope: "OPS", pickSpan: "2026-11", pickWhen: "closed"}
		if _, err := Answer(t.Context(), run, Request{Words: c.words, Now: noon}); err != nil {
			t.Fatal(err)
		}
		facts := factsOf(run)
		if !strings.Contains(facts, ": 11.") {
			t.Errorf("%s: the count of the issues closed in November is not given:\n%.3000s", c.name, facts)
		}
		lines := strings.Split(facts, "\n")
		given := slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, ": 926") && strings.Contains(line, "1203") })
		if got := slices.Contains(readPaths(run), openOfOps) && given; got != c.reads {
			t.Errorf("%s: the server's count of the open issues of OPS is read and given with all 1203 issues %t, want %t: %v\n%.3000s", c.name, got, c.reads, readPaths(run), facts)
		}
	}
}

func TestTheNameOfTheProjectAskedAboutIsNoLabel(t *testing.T) {
	row := func(n int, labels string) string {
		return fmt.Sprintf(`{"key":"OPS-%d","title":"issue %d","status":"todo","priority":2,"labels":[%s],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}`, n, n, labels)
	}
	for _, c := range []struct {
		name, words string
		counted     int
	}{
		{name: "the project's name", words: "how many issues does Operations have", counted: 2},
		{name: "control: a label the question names as one", words: "how many operations-labelled issues does OPS have", counted: 1},
	} {
		run := opsRun(2, "There are some.")
		run.lists = append([]func(string) (string, bool){servedList("/api/v2/issues", []string{"", "project=OPS"}, []string{row(1, `"operations"`), row(2, "")})}, run.lists...)
		run.yes = map[string]bool{aspectListing: true, aspectCount: true}
		run.picks = map[string]string{pickShape: shapeNumber, pickGroup: "none", pickLabel: "operations", pickAssignee: "any", pickStatus: "any",
			pickScope: "OPS", pickSpan: "none", pickWhen: "created"}
		if _, err := Answer(t.Context(), run, Request{Words: c.words, Now: noon}); err != nil {
			t.Fatal(err)
		}
		if facts := factsOf(run); !strings.Contains(facts, fmt.Sprintf(": %d.", c.counted)) {
			t.Errorf("%s: the facts give no count of %d issues:\n%.3000s", c.name, c.counted, facts)
		}
	}
}
