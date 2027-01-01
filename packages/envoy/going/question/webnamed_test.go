package question

import (
	"slices"
	"strings"
	"testing"
)

// TestAWebQuestionThatNamesAProjectIsNotSearchedBeforeTheSecondQuestion: a question that the first
// decision reads as one for the web, and whose words name a project that the person can read, sends
// nothing to the web before the second question, which is given the projects of Dispatch, asks
// whether it needs the web; and sends nothing at all when that question says no. At Fast, where no
// call is left for that question, the answer says that it did not read the web. A question that
// names no project searches the web at once, as a follow-up on an issue does.
func TestAWebQuestionThatNamesAProjectIsNotSearchedBeforeTheSecondQuestion(t *testing.T) {
	const ferry = "what is the newest release of Ferry?"
	const public = "what is the newest release of PostgreSQL?"
	earlier := []Turn{{Words: ferryTurn, Answer: ferryAnswer}}
	for _, c := range []struct {
		name    string
		words   string
		earlier []Turn
		level   string
		yes     bool
		asked   bool
		search  string
	}{
		{name: "a project's name, and the second question says no", words: ferry, level: levelStandard, asked: true},
		{name: "a project's name, and the second question says yes", words: ferry, level: levelStandard, yes: true, asked: true, search: ferry},
		{name: "a project's name in a follow-up on its issue", words: ferry, earlier: earlier, level: levelStandard, asked: true},
		{name: "a project's name at Fast", words: ferry, level: levelFast},
		{name: "control: a public product", words: public, level: levelStandard, search: public},
		{name: "control: a public product in a follow-up on an issue", words: public, earlier: earlier, level: levelFast, search: public},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun(releaseWeb)
			onLevel(run, c.level)
			run.yes = map[string]bool{aspectGeneral: true, aspectWeb: true, askWebSearch: c.yes}
			run.outside = map[string]string{"web_search " + c.words: releaseResults}
			issue := ""
			if len(c.earlier) > 0 {
				issue = "FERRY-7"
			}
			outcome := askOn(t, run, Request{Words: c.words, Issue: issue, Level: c.level, Earlier: c.earlier})
			var want []OutsideRead
			if c.search != "" {
				want = []OutsideRead{{Kind: OutsideWebSearch, Query: c.search}}
			}
			if !slices.Equal(run.went, want) {
				t.Errorf("the outside reads were %+v, want %+v", run.went, want)
			}
			at := slices.IndexFunc(run.decided, func(asked []string) bool { return slices.Contains(asked, askWebSearch) })
			if asked := at >= 0; asked != c.asked {
				t.Fatalf("the second question asked whether the question needs the web %t, want %t: %v", asked, c.asked, run.decided)
			}
			if c.asked && !strings.Contains(run.states[at], `"dispatch_projects":["FERRY: Ferry"]`) {
				t.Errorf("the second question was not given the projects of Dispatch: %s", run.states[at])
			}
			if c.search == "" && !c.asked && !strings.Contains(outcome.Answer, "Dispatch did not "+doOutside) {
				t.Errorf("no call was left for the second question, and the answer does not say that it did not read the web: %q", outcome.Answer)
			}
		})
	}
}
