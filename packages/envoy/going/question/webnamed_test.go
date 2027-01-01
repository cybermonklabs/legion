package question

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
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

// TestAWebQuestionIsNotSearchedBeforeTheSecondQuestionWhenNotEveryProjectWasRead: where the read of
// the projects failed, or stopped before the end of the list, no name of a project is known for
// certain, so the panel sends nothing to the web before the second question, which is told that not
// every project was read, and the earlier words are not offered for the search. A whole list lets a
// public product go to the web at once.
func TestAWebQuestionIsNotSearchedBeforeTheSecondQuestionWhenNotEveryProjectWasRead(t *testing.T) {
	const public = "what is the newest release of PostgreSQL?"
	const ferry = "what is the newest release of Ferry?"
	for _, c := range []struct {
		name, words string
		projects    func(run *fakeRun)
		whole       bool
	}{
		{name: "the projects read fails, and a public product", words: public, projects: func(run *fakeRun) {
			run.reads[projectsPath(0)] = `{"error":"the store is down"}`
			run.statuses = map[string]int{projectsPath(0): http.StatusInternalServerError}
		}},
		{name: "a project named on a page after the fifth", words: ferry, projects: func(run *fakeRun) {
			rows := make([]string, 1200)
			for at := range rows {
				rows[at] = fmt.Sprintf(`{"key":"P%04d","name":"Project %d"}`, at, at)
			}
			rows[1100] = `{"key":"FERRY","name":"Ferry"}`
			for page, offset := 0, 0; page < projectPages; page, offset = page+1, offset+projectsPage-1 {
				run.reads[projectsPath(offset)] = `{"items":[` + strings.Join(rows[offset:offset+projectsPage], ",") + `],"total":1200}`
			}
		}},
		{name: "control: every project read, and a public product", words: public, projects: func(*fakeRun) {}, whole: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun(releaseWeb)
			onLevel(run, levelStandard)
			run.yes = map[string]bool{aspectGeneral: true, aspectWeb: true}
			run.outside = map[string]string{"web_search " + c.words: releaseResults}
			c.projects(run)
			askOn(t, run, Request{Words: c.words, Level: levelStandard})
			var want []OutsideRead
			if c.whole {
				want = []OutsideRead{{Kind: OutsideWebSearch, Query: c.words}}
			}
			if !slices.Equal(run.went, want) {
				t.Errorf("the outside reads were %+v, want %+v", run.went, want)
			}
			at := slices.IndexFunc(run.decided, func(asked []string) bool { return slices.Contains(asked, askWebSearch) })
			if asked := at >= 0; asked == c.whole {
				t.Fatalf("the second question asked whether the question needs the web %t, want %t: %v", asked, !c.whole, run.decided)
			}
			if !c.whole && !strings.Contains(run.states[at], `"dispatch_projects_not_all_read":true`) {
				t.Errorf("the second question was not told that not every project was read: %s", run.states[at])
			}
		})
	}
	t.Run("the earlier words, where the projects read failed", func(t *testing.T) {
		earlier := []Turn{{Words: "what is the latest major release of PostgreSQL", Answer: releaseWeb}}
		for _, whole := range []bool{false, true} {
			a := newAnswer(&fakeRun{}, Request{Words: "and when was it released?", Earlier: earlier})
			a.projects = []projectRead{{Key: "FERRY", Name: "Ferry"}}
			a.projectsRead = paged[projectRead]{rows: a.projects, whole: whole, unread: !whole}
			offered := slices.ContainsFunc(a.searchWordsOffered(), func(words searchWords) bool { return words.id == "earlier" })
			if offered != whole {
				t.Errorf("with every project read %t, the earlier words were offered %t", whole, offered)
			}
		}
	})
}

func projectsPath(offset int) string {
	return "/api/v2/projects?limit=" + strconv.Itoa(projectsPage) + "&offset=" + strconv.Itoa(offset)
}
