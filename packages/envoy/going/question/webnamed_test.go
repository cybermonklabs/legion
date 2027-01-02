package question

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestAWebSearchThatNamesAProjectGoesOutOnlyWhenThePersonMeansSomethingPublic: where the words that
// would go to the web name a project that the person can read, one typed choice asks what the
// request means by it, and code decides. A public thing of that name, or an order in so many words,
// lets the search go out. The project, a request that does not say which, or no call left for the
// choice sends nothing to the web: the answer comes from Dispatch and says below it why it did not
// search the web and how to ask for it. Words that name no project search the web at once.
func TestAWebSearchThatNamesAProjectGoesOutOnlyWhenThePersonMeansSomethingPublic(t *testing.T) {
	const ferry = "what is the newest release of Ferry?"
	const ordered = "search the web for Ferry"
	const public = "what is the newest release of PostgreSQL?"
	earlier := []Turn{{Words: ferryTurn, Answer: ferryAnswer}}
	for _, c := range []struct {
		name, words, level, meant string
		records, follows          bool
		asked, search, uncalled   bool
	}{
		{name: "the project in Dispatch", words: ferry, level: levelStandard, meant: meantProject, asked: true},
		{name: "the request does not say which", words: ferry, level: levelStandard, meant: meantUnsaid, asked: true},
		{name: "something public of that name", words: ferry, level: levelStandard, meant: meantPublic, asked: true, search: true},
		{name: "an order in so many words", words: ordered, level: levelStandard, meant: meantOrdered, asked: true, search: true},
		{name: "the project, on the records' path", words: ferry, level: levelStandard, meant: meantProject, records: true, asked: true},
		{name: "something public, on the records' path", words: ferry, level: levelStandard, meant: meantPublic, records: true, asked: true, search: true},
		{name: "no call left at Fast", words: ferry, level: levelFast, uncalled: true},
		{name: "control: a public product", words: public, level: levelStandard, search: true},
		{name: "control: a public product in a follow-up on an issue", words: public, level: levelFast, follows: true, search: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun(releaseWeb)
			onLevel(run, c.level)
			run.yes = map[string]bool{aspectGeneral: true, aspectWeb: true, aspectRecords: c.records}
			run.picks = map[string]string{meantPrefix + "FERRY": c.meant}
			run.outside = map[string]string{"web_search " + c.words: releaseResults}
			request := Request{Words: c.words, Level: c.level}
			if c.follows {
				request.Issue, request.Earlier = "FERRY-7", earlier
			}
			outcome := askOn(t, run, request)
			var want []OutsideRead
			if c.search {
				want = []OutsideRead{{Kind: OutsideWebSearch, Query: c.words}}
			}
			if !slices.Equal(run.went, want) {
				t.Errorf("the outside reads were %+v, want %+v", run.went, want)
			}
			at := slices.IndexFunc(run.decided, func(asked []string) bool { return slices.Contains(asked, meantPrefix+"FERRY") })
			if asked := at >= 0; asked != c.asked {
				t.Fatalf("the choice of what the request means by the project's name was asked %t, want %t: %v", asked, c.asked, run.decided)
			}
			if c.asked && !strings.Contains(run.states[at], `"named_projects":[{"key":"FERRY","name":"Ferry"}]`) {
				t.Errorf("the choice was not given the project it asks of: %s", run.states[at])
			}
			deeper := ""
			if c.uncalled {
				deeper = "Fast"
			}
			if said := strings.Contains(outcome.Answer, barredNote([]string{"Ferry"}, deeper)); said == c.search {
				t.Errorf("the answer says why it did not search the web %t, want %t: %q", said, !c.search, outcome.Answer)
			}
			if c.uncalled && strings.Contains(outcome.Answer, "Dispatch did not "+doOutside) {
				t.Errorf("the answer also says that its level allowed no read of the web: %q", outcome.Answer)
			}
			if !c.search && (len(run.systems) == 0 || run.systems[0] == generalAloneRules) {
				t.Errorf("the answer that did not search the web was written as general knowledge alone, not from Dispatch")
			}
		})
	}
	for _, meant := range []string{meantProject, meantPublic} {
		t.Run("the second question's words name the project, and it means "+meant, func(t *testing.T) {
			run := ferryRun(releaseWeb)
			onLevel(run, levelStandard)
			run.yes = map[string]bool{aspectRecords: true, askWebSearch: true}
			run.picks = map[string]string{meantPrefix + "FERRY": meant}
			run.outside = map[string]string{"web_search " + ferry: releaseResults}
			outcome := askOn(t, run, Request{Words: ferry, Level: levelStandard})
			if !slices.ContainsFunc(run.decided, func(asked []string) bool {
				return slices.Contains(asked, askWebSearch) && slices.Contains(asked, meantPrefix+"FERRY")
			}) {
				t.Fatalf("the second question did not ask what the request means by the project's name beside whether it needs the web: %v", run.decided)
			}
			search := meant == meantPublic
			if went := len(run.went) == 1 && run.went[0].Query == ferry; went != search {
				t.Errorf("the outside reads were %+v, want a search %t", run.went, search)
			}
			if said := strings.Contains(outcome.Answer, barredNote([]string{"Ferry"}, "")); said == search {
				t.Errorf("the answer says why it did not search the web %t, want %t: %q", said, !search, outcome.Answer)
			}
		})
	}
}

// TestTheChoiceIsGivenTheWordsAsTheRequestWritesThem: the choice of what a request means by a
// project's name quotes the name as the request writes it, so that "a good bet" reads as the common
// word it is, not as the project Bet.
func TestTheChoiceIsGivenTheWordsAsTheRequestWritesThem(t *testing.T) {
	bet := projectRead{Key: "BET", Name: "Bet"}
	for words, want := range map[string]string{
		"Is Rust a good bet for a new web backend?": "bet",
		"what is new in BET-4?":                     "BET",
		"control: words that name no project":       "Bet",
	} {
		if got := saidOf(bet, []string{words}); got != want {
			t.Errorf("the choice for %q quotes %q, want %q", words, got, want)
		}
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
			if !c.whole && run.asked[askWebSearch].Instructions != webSearchQuestion(true) {
				t.Errorf("the second question is not the one for a cut list of projects: %s", run.asked[askWebSearch].Instructions)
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

// TestTheWebQuestionSpeaksOfACutListOfProjectsOnlyWhenTheListIsCut: the question whether a request
// needs the web adds one sentence where the projects it is given are not all the projects of
// Dispatch, and is otherwise the question that was measured.
func TestTheWebQuestionSpeaksOfACutListOfProjectsOnlyWhenTheListIsCut(t *testing.T) {
	if cut, whole := webSearchQuestion(true), webSearchQuestion(false); cut == whole || !strings.HasPrefix(cut, whole) {
		t.Fatalf("the question for a cut list does not add to the question for a whole list:\n%s\n%s", cut, whole)
	}
	many := make([]projectRead, projectsGiven+1)
	for at := range many {
		many[at] = projectRead{Key: fmt.Sprintf("P%03d", at), Name: fmt.Sprintf("Project %d", at)}
	}
	ferry := []projectRead{{Key: "FERRY", Name: "Ferry"}}
	for _, c := range []struct {
		name     string
		projects []projectRead
		read     paged[projectRead]
		cut      bool
	}{
		{name: "control: every project read", projects: ferry, read: paged[projectRead]{whole: true}},
		{name: "the read failed", read: paged[projectRead]{unread: true}, cut: true},
		{name: "the read stopped before the end", projects: ferry, read: paged[projectRead]{steps: []int{projectsPage}}, cut: true},
		{name: "more projects than the question is given", projects: many, read: paged[projectRead]{whole: true}, cut: true},
	} {
		a := newAnswer(&fakeRun{}, Request{Words: "what is the newest release of PostgreSQL?"})
		a.projects, a.projectsRead = c.projects, c.read
		a.projectsRead.rows = c.projects
		asked := a.outsideQuestions(nil, nil, []searchWords{{id: "request", words: a.request.Words}})[askWebSearch]
		if asked.Instructions != webSearchQuestion(c.cut) {
			t.Errorf("%s: the web question is the one for a cut list %t, want %t", c.name, asked.Instructions == webSearchQuestion(true), c.cut)
		}
		if state := a.outsideState(nil, nil); state.ProjectsCut != c.cut {
			t.Errorf("%s: the state says the list is cut %t, want %t", c.name, state.ProjectsCut, c.cut)
		}
	}
}

// TestAProjectNameIsFoundHoweverItIsSpacedOrCased: a project's name is found in words that write it
// with other case, spaces, hyphens or underscores, and a name written so is found in words that
// write it plainly, but only at the borders of words. A project's key is found as a whole word, as
// before.
func TestAProjectNameIsFoundHoweverItIsSpacedOrCased(t *testing.T) {
	for _, c := range []struct {
		project projectRead
		words   string
		said    string
	}{
		{projectRead{Key: "DA", Name: "Demo app"}, "What is the newest release of demo-app?", "demo-app"},
		{projectRead{Key: "DA", Name: "Demo app"}, "What is the newest release of DemoApp?", "DemoApp"},
		{projectRead{Key: "DA", Name: "Demo app"}, "is demo_app down", "demo_app"},
		{projectRead{Key: "DA", Name: "Demo app"}, "the DEMO  APP docs", "DEMO  APP"},
		{projectRead{Key: "DA", Name: "DemoApp"}, "What is the newest release of Demo app?", "Demo app"},
		{projectRead{Key: "DA", Name: "demo-app"}, "What is the newest release of Demo App?", "Demo App"},
		{projectRead{Key: "DA", Name: "demo_app"}, "What is the newest release of demo-app?", "demo-app"},
		{projectRead{Key: "BET", Name: "Bet"}, "Is Rust a good bet?", "bet"},
		{projectRead{Key: "BET", Name: "Bet"}, "what is new in BET-4?", "BET"},
		{projectRead{Key: "DA", Name: "Demo app"}, "the demo apps", ""},
		{projectRead{Key: "DA", Name: "Demo app"}, "a pseudo demo apple", ""},
		{projectRead{Key: "BET", Name: "Bet"}, "Is Rust better than Go for a new web backend?", ""},
		{projectRead{Key: "BET", Name: "Bet"}, "the alphabet of the Greeks", ""},
		{projectRead{Key: "BET", Name: "Bet"}, "what is new in alphaBET-4?", ""},
		{projectRead{Key: "DEMO", Name: "Board"}, "what is new in de-mo?", ""},
		{projectRead{Key: "DEMO", Name: "Board"}, "what is new in DEMO-7?", "DEMO"},
	} {
		a := newAnswer(&fakeRun{}, Request{Words: c.words})
		a.projects = []projectRead{c.project}
		if found := len(a.namedIn(c.words)) > 0; found != (c.said != "") {
			t.Errorf("the project %s (%s) is found in %q %t, want %t", c.project.Key, c.project.Name, c.words, found, c.said != "")
			continue
		}
		if c.said != "" {
			if got := saidOf(c.project, []string{c.words}); got != c.said {
				t.Errorf("the choice for the project %s (%s) in %q quotes %q, want %q", c.project.Key, c.project.Name, c.words, got, c.said)
			}
		}
	}
}

func projectsPath(offset int) string {
	return "/api/v2/projects?limit=" + strconv.Itoa(projectsPage) + "&offset=" + strconv.Itoa(offset)
}
