package question

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func manyAsks(from, count int) string {
	rows := make([]string, 0, count)
	for n := range count {
		rows = append(rows, fmt.Sprintf(`{"id":"ask-%d","issue_key":"OPS-%d","state":"answered","question":"May I go on?","created_at":"2026-11-01T09:00:00Z"}`, from+n, from+n))
	}
	return strings.Join(rows, ",")
}

func askRow(n int) string { return manyAsks(n, 1) }

func projectRow(n int) string { return manyProjects(n, 1) }

func offeredTo(t *testing.T, run *fakeRun, id string) map[string]string {
	t.Helper()
	var offered map[string]string
	if err := json.Unmarshal(run.asked[id].Criteria, &offered); err != nil {
		t.Fatalf("the %s question is %+v: %v", id, run.asked[id], err)
	}
	return offered
}

func TestACountOfEveryAskCountsTheAnsweredOnesToo(t *testing.T) {
	run := opsRun(931, "There are asks.")
	delete(run.reads, "/api/v2/asks?limit=200&offset=0&state=all")
	run.lists = append(run.lists, servedList("/api/v2/asks", []string{"state=all"}, rowsOf(1, 931, askRow)))
	run.reads["/api/v2/asks?limit=1&offset=0&state=all"] = `{"items":[],"total":931}`
	run.reads["/api/v2/asks?limit=1&offset=0"] = `{"items":[],"total":5}`
	run.yes = map[string]bool{aspectAskListing: true, aspectCount: true}
	ask(t, run, "how many asks are there, answered or not")
	if facts := factsOf(run); !strings.Contains(facts, "Number of asks: 931.") {
		t.Errorf("the count of every ask is not the server's count of every state:\n%s", facts)
	}
}

func TestTheOpenAsksAreTheOnesTheServersOwnListCallsOpen(t *testing.T) {
	const onOpen = `{"id":"ask-1","issue_key":"OPS-1","state":"open","question":"May I skip the bucket?","created_at":"2026-11-01T09:00:00Z"}`
	const onClosed = `{"id":"ask-2","issue_key":"OPS-2","state":"open","question":"May I close this?","created_at":"2026-11-01T09:00:00Z"}`
	run := opsRun(2, "One ask is open.")
	run.reads["/api/v2/asks?limit=200&offset=0&state=all"] = `{"items":[` + onOpen + `,` + onClosed + `],"total":2}`
	run.reads["/api/v2/asks?limit=200&offset=0&state=open"] = `{"items":[` + onOpen + `],"total":1}`
	run.yes = map[string]bool{aspectAskListing: true, aspectCount: true}
	run.picks = map[string]string{pickStatus: "open", pickShape: shapeNumber}
	ask(t, run, "how many open asks are there")
	facts := factsOf(run)
	if !strings.Contains(facts, "Number of open asks: 1.") || strings.Contains(facts, "May I close this?") {
		t.Errorf("an open ask on a closed issue counts as open, which the server's list of open asks leaves out:\n%s", facts)
	}
	if len(run.drawn) != 1 || run.steps[run.drawn[0].Steps[0].Step] != "/api/v2/asks?limit=200&offset=0&state=open" {
		t.Errorf("the block is drawn from %+v, want the read of the open asks", run.drawn)
	}
}

func TestACutListOfEveryAskIsNotSaidOfAWholeListOfTheOpenOnes(t *testing.T) {
	run := opsRun(931, "One ask is open.")
	delete(run.reads, "/api/v2/asks?limit=200&offset=0&state=all")
	run.lists = append(run.lists, servedList("/api/v2/asks", []string{"state=all"}, rowsOf(1, 931, askRow)))
	run.reads["/api/v2/asks?limit=200&offset=0&state=open"] = `{"items":[{"id":"ask-900","issue_key":"OPS-1","state":"open","question":"May I skip the bucket?","created_at":"2026-11-01T09:00:00Z"}],"total":1}`
	run.yes = map[string]bool{aspectAskListing: true}
	run.picks = map[string]string{pickStatus: "open"}
	ask(t, run, "which asks are open")
	facts := factsOf(run)
	if !strings.Contains(facts, "Number of open asks: 1.") || !strings.Contains(facts, "May I skip the bucket?") {
		t.Errorf("the open ask past the rows of the list of every ask is not in the answer:\n%s", facts)
	}
	if strings.Contains(facts, "Dispatch read the first 797") {
		t.Errorf("the facts say the list is cut, and the list the answer uses is whole:\n%s", facts)
	}
}

func assignedRun(total int) *fakeRun {
	run := opsRun(total, "I found nobody by that name.")
	assigned := strings.ReplaceAll(manyIssues(1, min(total, 200)), `"labels":[]`, `"labels":["bug"],"assignee":"ben@example.com","route":"session:s-1"`)
	run.reads["/api/v2/issues?limit=200&offset=0"] = fmt.Sprintf(`{"items":[%s],"total":%d}`, assigned, total)
	run.yes = map[string]bool{aspectListing: true, aspectCount: true}
	return run
}

func TestAFilterThatFitsNoRowIsSaidAndNeverDropped(t *testing.T) {
	for _, row := range []struct{ pick, words, said string }{
		{pickAssignee, "how many issues are assigned to Ana", "the assignee it names"},
		{pickLabel, "how many flaky-test issues are there", "the label it names"},
		{pickAgent, "how many issues does the release agent hold", "the agent session it names"},
	} {
		for _, total := range []int{2, 931} {
			run := assignedRun(total)
			run.picks = map[string]string{row.pick: "other", pickShape: shapeNumber}
			ask(t, run, row.words)
			facts := factsOf(run)
			if !strings.Contains(facts, row.said) || !strings.Contains(facts, "fits that name") {
				t.Errorf("%s of %d: the facts do not say that nothing fits the name the question gives:\n%.900s", row.pick, total, facts)
			}
			if strings.Contains(facts, "Number of issues") || len(run.drawn) != 0 || strings.Contains(facts, "[1]") {
				t.Errorf("%s of %d: the answer is given the issues without the limit, with %d blocks:\n%.900s", row.pick, total, len(run.drawn), facts)
			}
			if cut := strings.Contains(facts, "are not all"); cut != (total > 797) {
				t.Errorf("%s of %d: the facts say that the list is cut: %v\n%.900s", row.pick, total, cut, facts)
			}
		}
	}
}

func TestAnAskListingForAPersonNoAskWaitsOnSaysSo(t *testing.T) {
	run := opsRun(1, "No ask waits on Ana.")
	run.reads["/api/v2/asks?limit=200&offset=0&state=all"] = `{"items":[{"id":"ask-1","issue_key":"OPS-1","state":"open","question":"May I?","created_at":"2026-11-01T09:00:00Z"}],"total":1}`
	run.yes = map[string]bool{aspectAskListing: true}
	run.picks = map[string]string{pickWaitingOn: "other"}
	ask(t, run, "which asks wait on Ana")
	if facts := factsOf(run); !strings.Contains(facts, "the person the asks wait on it names") || strings.Contains(facts, "May I?") {
		t.Errorf("the asks of everybody are given for a person none waits on:\n%s", facts)
	}
}

func TestAPersonTheWordsNameByAddressIsAFilterWhateverTheRowsHold(t *testing.T) {
	run := assignedRun(2)
	run.picks = map[string]string{pickAssignee: "ana@example.com"}
	ask(t, run, "How many issues are assigned to Ana@example.com?")
	if offered := offeredTo(t, run, pickAssignee); offered["ana@example.com"] == "" || offered["ben@example.com"] == "" {
		t.Fatalf("the assignee question offers %v, want the person the words name and the one the rows hold", offered)
	}
	if facts := factsOf(run); !strings.Contains(facts, "Number of issues assigned to ana@example.com: 0.") {
		t.Errorf("the facts do not give the number for the person named:\n%s", facts)
	}
}

func TestACutListThatHoldsNoneOfAFilterNeverSaysThereAreNone(t *testing.T) {
	run := assignedRun(931)
	run.picks = map[string]string{pickAssignee: "ana@example.com", pickShape: shapeNumber}
	ask(t, run, "How many issues are assigned to ana@example.com?")
	facts := factsOf(run)
	if !strings.Contains(facts, "never say that there are none") || strings.Contains(facts, "Number of") {
		t.Errorf("the facts let a cut list say there are none:\n%s", facts)
	}
	if len(run.drawn) != 0 {
		t.Errorf("a number is drawn from the rows of a cut list: %+v", run.drawn)
	}
}

func manyProjects(from, count int) string {
	rows := make([]string, 0, count)
	for n := range count {
		rows = append(rows, fmt.Sprintf(`{"key":"PROJ%d","name":"Project number %d"}`, from+n, from+n))
	}
	return strings.Join(rows, ",")
}

func TestAProjectPastTheFirstPageIsOfferedWhereTheWordsNameIt(t *testing.T) {
	run := opsRun(2, "ZEBRA has 1 issue.")
	delete(run.reads, "/api/v2/projects?limit=200&offset=0")
	run.lists = append(run.lists, servedList("/api/v2/projects", []string{""}, slices.Concat(rowsOf(1, 200, projectRow), []string{`{"key":"YAK","name":"Yak"}`, `{"key":"ZEBRA","name":"Zebra"}`})))
	run.reads["/api/v2/issues?limit=200&offset=0&project=ZEBRA"] = `{"items":[{"key":"ZEBRA-1","title":"Stripes","status":"todo","labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}],"total":1}`
	run.yes = map[string]bool{aspectListing: true, aspectCount: true}
	run.picks = map[string]string{pickScope: "ZEBRA"}
	ask(t, run, "how many issues does ZEBRA have")
	offered := offeredTo(t, run, pickScope)
	if offered["ZEBRA"] == "" || offered["PROJ1"] == "" || offered["YAK"] != "" {
		t.Errorf("the scope question offers ZEBRA %q, PROJ1 %q and YAK %q, want the first page and the one the words name", offered["ZEBRA"], offered["PROJ1"], offered["YAK"])
	}
	if facts := factsOf(run); !strings.Contains(facts, "Number of issues of ZEBRA: 1.") {
		t.Errorf("the answer is not of the project the words name:\n%.900s", facts)
	}
}

func TestAProjectPastTheProjectsReadFirstIsFoundAndNeverWidenedToEveryProject(t *testing.T) {
	const everyIssue = "are those of every project"
	for _, tc := range []struct {
		name, words, last string
		says, never       string
	}{
		{"the words name it by its key", "how many issues does ZEBRA have", `{"items":[{"key":"ZEBRA","name":"Striped herd"}],"total":1001}`, "Number of issues of ZEBRA: 1.", everyIssue},
		{"the words name it by its name", "how many issues does the striped herd have", `{"items":[{"key":"ZEBRA","name":"Striped herd"}],"total":1001}`, "Number of issues of ZEBRA: 1.", everyIssue},
		{"no project has the name", "how many PDF issues are there", `{"items":[{"key":"ZEBRA","name":"Striped herd"}],"total":1001}`, everyIssue, "looked at"},
		{"the last projects are not read", "how many issues does ZEBRA have", "", "found no project by a name in the question among those the person can see (it looked at 996 of their 1001 projects)", "Number of issues"},
		{"the words group by project", "how many issues by project", "", "Number of issues", "found no project"},
	} {
		run := opsRun(2, "ZEBRA has 1 issue.")
		delete(run.reads, "/api/v2/projects?limit=200&offset=0")
		last := `{"key":"PROJ1001","name":"Project number 1001"}`
		if tc.last != "" {
			last = `{"key":"ZEBRA","name":"Striped herd"}`
		}
		projects := servedList("/api/v2/projects", []string{""}, slices.Concat(rowsOf(1, 1000, projectRow), []string{last}))
		run.lists = append(run.lists, func(path string) (string, bool) {
			if tc.last == "" && strings.HasSuffix(path, "&offset=995") {
				return "", false
			}
			return projects(path)
		})
		run.reads["/api/v2/issues?limit=200&offset=0&project=ZEBRA"] = `{"items":[{"key":"ZEBRA-1","title":"Stripes","status":"todo","labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}],"total":1}`
		run.yes = map[string]bool{aspectListing: true, aspectCount: true}
		run.picks = map[string]string{pickScope: pickOther, pickShape: shapeNumber}
		ask(t, run, tc.words)
		if facts := factsOf(run); !strings.Contains(facts, tc.says) || strings.Contains(facts, tc.never) {
			t.Errorf("%s: want the words %q and never %q in the facts:\n%.900s", tc.name, tc.says, tc.never, facts)
		}
	}
}

func TestALabelThatTheWordsNameIsNeverDroppedWhateverTheModelPicks(t *testing.T) {
	for words, named := range map[string]bool{
		"zebra-labelled issues by project":                        true,
		"zebra-labeled issues":                                    true,
		"how many issues are P1 and Zebra-tagged":                 true,
		"count of issues with the zebra label by priority":        true,
		"issues per label in OPS":                                 false,
		"how many issues have no label":                           false,
		"un-labelled issues by project":                           false,
		"issues labelled per project":                             false,
		"open issues with their labels":                           false,
		"which issues with a zebra crossing have the most labels": false,
	} {
		l := newAnswer(nil, Request{Words: words, Now: noon}).shapeListing(decisions{pickLabel: {Choice: "any"}}, false, "", "")
		if said := slices.Contains(l.unmatched, "the label"); said != named {
			t.Errorf("%q names a label that the model did not pick: the listing says %v, want %v", words, said, named)
		}
	}
	for words, named := range map[string]bool{"which labels does OPS use": false, "What tags are there in OPS?": false, "Which labels do zebra-labelled issues have?": true, "Which labels do issues labelled giraffe have?": true, "What tags are on issues tagged zebra?": true, "how many flaky-test issues are there": true} {
		l := newAnswer(nil, Request{Words: words, Now: noon}).shapeListing(decisions{pickLabel: {Choice: pickOther}}, false, "", "")
		if said := slices.Contains(l.unmatched, "the label"); said != named {
			t.Errorf("%q, for which the model picks a label that no issue carries, names one: the listing says %v, want %v", words, said, named)
		}
	}
	l := newAnswer(nil, Request{Words: "bug-labelled issues by project", Now: noon}).shapeListing(decisions{pickLabel: {Choice: "bug"}}, false, "", "")
	if len(l.unmatched) != 0 || l.query.Get("label") != "bug" {
		t.Errorf("a label that the model picked is not kept to: unmatched %v, asked %v", l.unmatched, l.query)
	}
}

func TestAQuestionAboutLabelsIsGivenTheLabelsOfTheIssues(t *testing.T) {
	const read = "/api/v2/issues?limit=200&offset=0"
	for _, c := range []struct {
		words, picked string
		says, never   []string
	}{
		{"Which labels do the issues use?", "any", []string{"The labels that these issues carry: alert, bug.", "Quote commas · labels bug", "Nightly backup · labels none"}, nil},
		{"What tags are on the open issues?", "any", []string{"The labels that these issues carry: alert, bug."}, nil},
		{"Which labels do issues labelled giraffe have?", pickOther, []string{"The question limits the issues to the label it names, and none of the 3 issues"}, []string{"OPS-1", "alert, bug"}},
		{"which issues are open", "any", []string{"Quote commas"}, []string{"labels bug", "The labels that"}},
	} {
		run := opsRun(3, "The issues carry labels.")
		run.reads[read] = `{"items":[{"key":"OPS-1","title":"Quote commas","status":"todo","labels":["bug"]},{"key":"OPS-2","title":"Nightly backup","status":"todo","labels":[]},{"key":"OPS-3","title":"Harbour light","status":"todo","labels":["bug","alert"]}],"total":3}`
		run.yes = map[string]bool{aspectListing: strings.HasPrefix(c.words, "which issues")}
		run.picks = map[string]string{pickLabel: c.picked}
		ask(t, run, c.words)
		facts := factsOf(run)
		for _, says := range c.says {
			if !strings.Contains(facts, says) {
				t.Errorf("%q: the writer is not told %q:\n%.1500s", c.words, says, facts)
			}
		}
		for _, never := range c.never {
			if strings.Contains(facts, never) {
				t.Errorf("%q: the writer is told %q:\n%.1500s", c.words, never, facts)
			}
		}
	}
	cut := opsRun(931, "The issues carry labels.")
	ask(t, cut, "Which labels do the issues use?")
	if facts := factsOf(cut); !strings.Contains(facts, "None of these issues carries a label. Dispatch did not read all of the issues, so others can.") {
		t.Errorf("a cut list is taken for all of the issues:\n%.900s", facts)
	}
}

func TestThePagesProjectIsOfferedAndKeptWhenNoReadListsIt(t *testing.T) {
	run := opsRun(2, "ZEBRA has 1 issue.")
	run.reads["/api/v2/issues?limit=200&offset=0&project=ZEBRA"] = `{"items":[{"key":"ZEBRA-1","title":"Stripes","status":"todo","labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}],"total":1}`
	run.yes = map[string]bool{aspectListing: true, aspectCount: true}
	run.picks = map[string]string{pickScope: "ZEBRA"}
	if _, err := Answer(t.Context(), run, Request{Words: "how many issues are here", Project: "ZEBRA", Now: noon}); err != nil {
		t.Fatal(err)
	}
	if facts := factsOf(run); !strings.Contains(facts, "Number of issues of ZEBRA: 1.") || !strings.Contains(facts, "name ZEBRA in the answer") {
		t.Errorf("a question on the page of ZEBRA is answered for other projects, offered %v:\n%s", offeredTo(t, run, pickScope), facts)
	}
}

func TestAProjectThePersonCannotSeeIsSaidAndNeverWidenedToEveryProject(t *testing.T) {
	for _, yes := range []map[string]bool{{aspectListing: true, aspectCount: true}, {aspectWork: true}, {aspectAskListing: true}} {
		run := opsRun(2, "I found no project ZEBRA.")
		run.yes = yes
		run.picks = map[string]string{pickScope: "other"}
		ask(t, run, "how is project ZEBRA going")
		facts := factsOf(run)
		if !strings.Contains(facts, "found no project by a name in the question among those the person can see") {
			t.Errorf("%v: the facts do not say that the project was not found:\n%.900s", yes, facts)
		}
		if strings.Contains(facts, "Number of") || strings.Contains(facts, "OPS-1") {
			t.Errorf("%v: a question about one project is answered for every project:\n%.900s", yes, facts)
		}
	}
}

func TestAWordThatMayBeNoProjectIsAnsweredForEveryProjectAndSaysSo(t *testing.T) {
	for _, words := range []string{"open Terraform issues", "open PDF issues", "which API issues are open", "open issues of ZEBRA"} {
		run := opsRun(2, "There are 2 issues of every project.")
		run.yes = map[string]bool{aspectListing: true}
		run.picks = map[string]string{pickScope: "other"}
		ask(t, run, words)
		facts := factsOf(run)
		if !strings.Contains(facts, "are those of every project: say so") || !strings.Contains(facts, "OPS-1") {
			t.Errorf("%q: the issues of every project are not given with the words that say so:\n%.900s", words, facts)
		}
	}
	named := opsRun(2, "There are 2 issues.")
	named.yes = map[string]bool{aspectListing: true}
	ask(t, named, "which issues are open")
	if facts := factsOf(named); strings.Contains(facts, "every project") || strings.Contains(facts, "in the answer.") {
		t.Errorf("a question that names no project is told which project it is of:\n%.900s", facts)
	}
}

func TestAQuestionThatGroupsByProjectNamesNoProject(t *testing.T) {
	for _, words := range []string{"open asks by project", "open asks per project and state", "asks of each project", "which project has the most open asks"} {
		run := opsRun(2, "The table shows the open asks.")
		run.reads["/api/v2/asks?limit=200&offset=0&state=open"] = `{"items":[{"id":"k1","issue_key":"OPS-1","project":"OPS","question":"Which berth?","state":"open"}],"total":1}`
		run.yes = map[string]bool{aspectAskListing: true, aspectTable: true}
		run.picks = map[string]string{pickScope: "other", pickShape: shapeTable, pickGroup: "project", pickStatus: "open"}
		ask(t, run, words)
		if facts := factsOf(run); strings.Contains(facts, "Dispatch did not find") || strings.Contains(facts, "found no project") {
			t.Errorf("%q is told of a project that was not found:\n%.900s", words, facts)
		}
		if len(run.drawn) != 1 {
			t.Errorf("%q drew %d blocks, want its table", words, len(run.drawn))
		}
	}
}

func TestAsksThatTheWordsNameAreListedWhereTheKindIsNotSure(t *testing.T) {
	run := opsRun(2, "The table shows the open asks.")
	run.reads["/api/v2/asks?limit=200&offset=0&state=open"] = `{"items":[{"id":"k1","issue_key":"OPS-1","project":"OPS","question":"Which berth?","state":"open"},{"id":"k2","issue_key":"FERRY-7","project":"FERRY","question":"Which pier?","state":"open"}],"total":2}`
	run.nouls = map[string]float64{aspectAskListing: 0.44, aspectAsksNamed: 0.77, aspectListing: 0.34, aspectTable: 0.49}
	run.picks = map[string]string{pickShape: shapeTable, pickGroup: "project", pickStatus: "open"}
	ask(t, run, "open asks by project")
	if len(run.drawn) != 1 || !strings.Contains(run.drawn[0].Title, "asks") {
		t.Errorf("the question about asks drew %+v, want one table of asks", run.drawn)
	}
	for words, asked := range map[string]bool{"open issues by project": false, "open tasks by project": false, "what did the planner ask ana": true} {
		run := opsRun(2, "OPS has 2 open issues.")
		ask(t, run, words)
		if _, was := run.asked[aspectAsksNamed]; was != asked {
			t.Errorf("%q: asked whether its asks are a noun: %v, want %v", words, was, asked)
		}
	}
}

func TestAProjectOfThePersonsOwnListNarrowsWhateverTheChoiceSays(t *testing.T) {
	for _, words := range []string{"open PDF issues in OPS", "open PDF issues of operations"} {
		run := opsRun(2, "OPS has 2 open issues.")
		run.yes = map[string]bool{aspectListing: true, aspectCount: true}
		run.picks = map[string]string{pickScope: "other"}
		ask(t, run, words)
		if facts := factsOf(run); !strings.Contains(facts, "of OPS: ") || strings.Contains(facts, "every project") {
			t.Errorf("%q is not answered for OPS alone:\n%.900s", words, facts)
		}
	}
}

func TestACountOfSomeOfTheIssuesReadGivesTheWholeItIsPartOf(t *testing.T) {
	for _, tc := range []struct {
		name   string
		others int
		says   string
	}{
		{"some of them", 1, "Number of issues assigned to ben@example.com: 2. Of all 3 "},
		{"the other named", 1, ", the other is OPS-1 (todo): give both numbers, and name it."},
		{"all of them", 0, "Number of issues assigned to ben@example.com: 3. That is every one of the 3 "},
	} {
		run := assignedRun(3)
		const read = "/api/v2/issues?limit=200&offset=0"
		run.reads[read] = strings.Replace(run.reads[read], "ben@example.com", "ana@example.com", tc.others)
		run.picks = map[string]string{pickAssignee: "ben@example.com"}
		ask(t, run, "How many issues are assigned to ben@example.com?")
		if facts := factsOf(run); !strings.Contains(facts, tc.says) {
			t.Errorf("%s: the facts do not give the whole the count is part of:\n%.1500s", tc.name, facts)
		}
	}
}
