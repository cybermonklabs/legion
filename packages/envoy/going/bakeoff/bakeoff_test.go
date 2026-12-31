package bakeoff

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	patch    = "PATCH /api/v2/issues/{key}"
	statuses = "POST /api/v2/issues/{key}/status-writes"
	comment  = "POST /api/v2/issues/{key}/comments"
	claim    = "PUT /api/v2/issues/{key}/claim"
)

func yes() *bool { v := true; return &v }

func no() *bool { v := false; return &v }

func TestTheLineOnTopFollowsTheActionAndWhetherTheWordsAsk(t *testing.T) {
	for _, row := range []struct {
		action Action
		also   []Action
		asks   *bool
		writes string
		line   string
	}{
		{Action{ActionNone}, nil, yes(), WritesNone, LineAsk},
		{Action{ActionNone}, nil, no(), WritesNone, LineSearch},
		{Action{ActionNewIssue}, nil, no(), WritesCreate, LineFile},
		{Action{ActionNewIssue}, nil, yes(), WritesCreate, LineDo},
		{Action{ActionNewIssue}, []Action{{ActionNewIssue}}, no(), WritesCreate, LineFile},
		{Action{ActionNewIssue}, []Action{{claim}}, no(), WritesChange, LineDo},
		{Action{comment}, nil, no(), WritesChange, LineDo},
		{Action{patch, statuses}, nil, yes(), WritesChange, LineDo},
	} {
		c := Case{Words: "w", Action: row.action, Also: row.also, Asks: row.asks}
		if got := c.Writes(); got != row.writes {
			t.Errorf("%v also %v: Writes() = %q, want %q", row.action, row.also, got, row.writes)
		}
		if got := c.Line(); got != row.line {
			t.Errorf("%v also %v asks=%t: Line() = %q, want %q", row.action, row.also, *row.asks, got, row.line)
		}
	}
}

func TestTheRightActionIsOneOperationOfEachChangeAndNothingMore(t *testing.T) {
	none := Case{Action: Action{ActionNone}}
	one := Case{Action: Action{patch, statuses}}
	two := Case{Action: Action{patch, statuses}, Also: []Action{{comment}}}
	shared := Case{Action: Action{patch, statuses}, Also: []Action{{patch}}}
	for _, row := range []struct {
		name   string
		c      Case
		chosen []string
		right  bool
	}{
		{"nothing for none", none, nil, true},
		{"a write for none", none, []string{comment}, false},
		{"the first route of one change", one, []string{patch}, true},
		{"the other route of one change", one, []string{statuses}, true},
		{"nothing for one change", one, nil, false},
		{"another write for one change", one, []string{comment}, false},
		{"both routes of one change", one, []string{patch, statuses}, false},
		{"one write of each change", two, []string{patch, comment}, true},
		{"one write of each change, the other order", two, []string{comment, statuses}, true},
		{"one of two changes", two, []string{patch}, false},
		{"the same write twice", two, []string{comment, comment}, false},
		{"a write more than the changes", two, []string{patch, comment, claim}, false},
		{"routes that fit only when the second takes the first's place", shared, []string{patch, statuses}, true},
		{"one route for two changes", shared, []string{patch, patch}, false},
	} {
		if got := row.c.RightAction(row.chosen); got != row.right {
			t.Errorf("%s: RightAction(%v) = %t, want %t", row.name, row.chosen, got, row.right)
		}
	}
}

func TestAChoiceHandedToThePlannerIsRightOnlyWhenTheCaseAsksForMore(t *testing.T) {
	none := Case{Action: Action{ActionNone}}
	one := Case{Action: Action{patch, statuses}}
	two := Case{Action: Action{patch, statuses}, Also: []Action{{comment}}}
	three := Case{Action: Action{patch}, Also: []Action{{comment}, {claim}}}
	for _, row := range []struct {
		name   string
		c      Case
		chosen []string
		right  bool
	}{
		{"one of two changes", two, []string{comment}, true},
		{"two of three changes", three, []string{claim, patch}, true},
		{"one of three changes", three, []string{comment}, true},
		{"no write of two changes", two, nil, false},
		{"no write of no change", none, nil, false},
		{"a write of no change", none, []string{comment}, false},
		{"the one change", one, []string{statuses}, false},
		{"both changes of two", two, []string{patch, comment}, false},
		{"another write beside one of three", three, []string{patch, statuses}, false},
		{"one route twice", three, []string{patch, patch}, false},
		{"both routes of one change", two, []string{patch, statuses}, false},
	} {
		if got := row.c.RightHandoff(row.chosen); got != row.right {
			t.Errorf("%s: RightHandoff(%v) = %t, want %t", row.name, row.chosen, got, row.right)
		}
	}
}

func TestAScoreCountsTheChoicesHandedToThePlanner(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	two := slices.IndexFunc(cases, func(c Case) bool { return len(c.Changes()) == 2 })
	one := slices.IndexFunc(cases, func(c Case) bool { return len(c.Changes()) == 1 && c.Writes() == WritesChange })
	none := slices.IndexFunc(cases, func(c Case) bool { return c.Writes() == WritesNone })
	for name, row := range map[string]struct {
		at    int
		bend  func(*Answer)
		right bool
	}{
		"the first of two changes":        {two, func(a *Answer) { a.Operations, a.Planner = a.Operations[:1], true }, true},
		"both of two changes":             {two, func(a *Answer) { a.Planner = true }, false},
		"no write of two changes":         {two, func(a *Answer) { a.Operations, a.Planner = nil, true }, false},
		"the one change":                  {one, func(a *Answer) { a.Planner = true }, false},
		"no write of words of no write":   {none, func(a *Answer) { a.Planner = true }, false},
		"a failed choice for the planner": {two, func(a *Answer) { a.Operations, a.Planner, a.Chose = a.Operations[:1], true, false }, false},
	} {
		answers := rightAnswers(cases)
		row.bend(&answers[row.at])
		report, err := Score(cases, answers)
		if err != nil {
			t.Fatal(err)
		}
		handed, right := 1, 0
		if row.right {
			right = 1
		}
		if name == "a failed choice for the planner" {
			handed = 0
		}
		if report.RightAction != len(cases)-1+right || report.Planner != handed || report.RightPlanner != right {
			t.Errorf("%s: right action %d, handed %d, right of them %d; want %d, %d and %d",
				name, report.RightAction, report.Planner, report.RightPlanner, len(cases)-1+right, handed, right)
		}
	}
}

func TestAnActionIsOneNameOrAListOfThem(t *testing.T) {
	cases, err := Parse([]byte(`[{"words":"a","context":{"path":"/"},"action":"PATCH /api/v2/issues/{key}","asks":false},
		{"words":"b","context":{"path":"/"},"action":["PATCH /api/v2/issues/{key}","POST /api/v2/issues/{key}/status-writes"],"also":["POST /api/v2/issues/{key}/comments"],"asks":false}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cases[0].Action, Action{patch}) || !slices.Equal(cases[1].Action, Action{patch, statuses}) || len(cases[1].Also) != 1 {
		t.Fatalf("read %+v", cases)
	}
	written, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(written)
	if err != nil || !slices.EqualFunc(again, cases, func(a, b Case) bool {
		return slices.Equal(a.Action, b.Action) && slices.EqualFunc(a.Also, b.Also, func(x, y Action) bool { return slices.Equal(x, y) })
	}) {
		t.Fatalf("written as %s and read again as %+v (%v)", written, again, err)
	}
	if !strings.Contains(string(written), `"action":"PATCH /api/v2/issues/{key}"`) {
		t.Errorf("one operation is written as %s, want a string", written)
	}
}

func TestTheCommittedCasesAreTheSetR13Names(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != R13Cases {
		t.Fatalf("cases.json holds %d cases, want the %d R13 names", len(cases), R13Cases)
	}
	lines, several := map[string]int{}, 0
	for _, c := range cases {
		lines[c.Line()]++
		if len(c.Changes()) > 1 {
			several++
		}
	}
	for _, line := range []string{LineAsk, LineDo, LineFile, LineSearch} {
		if lines[line] == 0 {
			t.Errorf("no case has the line %s on top: %v", line, lines)
		}
	}
	if lines[LineSearch] < len(cases)/10 {
		t.Errorf("%d of %d cases have the first search hit on top, want at least a tenth, so that a decision that never searches misses the floor", lines[LineSearch], len(cases))
	}
	if several == 0 {
		t.Errorf("no case asks for more than one change")
	}
}

func TestEveryCaseOfTheThreeWritesFileAsksForThreeChangesOrMore(t *testing.T) {
	data, err := fs.ReadFile(Files, "three-writes.json")
	if err != nil {
		t.Fatal(err)
	}
	cases, err := Parse(data)
	if err != nil || len(cases) == 0 {
		t.Fatalf("three-writes.json gives %d cases and %v, want cases", len(cases), err)
	}
	for i, c := range cases {
		if len(c.Changes()) < ManyChanges {
			t.Errorf("case %d (%q) asks for %d changes, want %d or more", i, c.Words, len(c.Changes()), ManyChanges)
		}
	}
}

func TestACaseThatDoesNotSayWhetherItAsksIsRefused(t *testing.T) {
	files := fstest.MapFS{"cases.json": {Data: []byte(`[{"words":"close DEMO-1","context":{"path":"/"},"action":"PATCH /api/v2/issues/{key}"}]`)}}
	if _, err := Load(files); err == nil || !strings.Contains(err.Error(), "asks") {
		t.Fatalf("Load = %v, want a refusal naming asks", err)
	}
}

func TestACaseThatMixesNoneWithAnOperationIsRefused(t *testing.T) {
	for _, entry := range []string{
		`"action":["none","PATCH /api/v2/issues/{key}"]`,
		`"action":"none","also":["PATCH /api/v2/issues/{key}"]`,
		`"action":"PATCH /api/v2/issues/{key}","also":["none"]`,
		`"action":"PATCH /api/v2/issues/{key}","also":[""]`,
		`"action":[]`,
	} {
		if _, err := Parse([]byte(`[{"words":"close DEMO-1","context":{"path":"/"},` + entry + `,"asks":false}]`)); err == nil {
			t.Errorf("a case with %s was read", entry)
		}
	}
}

func rightAnswers(cases []Case) []Answer {
	answers := make([]Answer, len(cases))
	for i, c := range cases {
		answers[i] = Answer{Case: i, Words: c.Words, Writes: c.Writes(), Line: c.Line(), Decided: true, Millis: 100, Chose: true, ActionMillis: 900}
		for _, change := range c.Changes() {
			answers[i].Operations = append(answers[i].Operations, change[len(change)-1])
		}
	}
	return answers
}

func TestAReportCountsTheDoLinesThatNameTheChangesTheActionChose(t *testing.T) {
	two := Case{Words: "set P1 and comment", Context: Context{Path: "/"}, Action: Action{patch}, Also: []Action{{comment}}, Asks: no()}
	search := Case{Words: "plans of the week", Context: Context{Path: "/"}, Action: Action{ActionNone}, Asks: no()}
	cases := []Case{two, two, two, two, search, two}
	for i := range cases {
		cases[i].Words += strings.Repeat(" ", i)
	}
	answers := rightAnswers(cases)
	answers[0].Named = answers[0].Operations
	answers[1].Named = []string{comment, patch}
	answers[3].Named, answers[3].NamedPlanner = answers[3].Operations, true
	answers[4].Named = []string{comment}
	answers[5].Named, answers[5].Decided = answers[5].Operations, false
	for i := range answers {
		answers[i].Millis = float64(100 * (len(answers) - i))
	}
	answers[4].Millis = 900
	report, err := Score(cases, answers)
	if err != nil {
		t.Fatal(err)
	}
	if report.DoP50 != 400 || report.DoP95 != 600 || report.P95 != 900 {
		t.Errorf("do lines p50 %.0f and p95 %.0f, all lines p95 %.0f; want 400 and 600 of the four answered do lines, and 900", report.DoP50, report.DoP95, report.P95)
	}
	if report.DoLines != 4 || report.NamedLines != 3 || report.NamedAsChosen != 1 {
		t.Errorf("do lines %d, naming their changes %d, the action's own %d; want 4, 3 and 1: the writes chosen, in their order, with the same handoff",
			report.DoLines, report.NamedLines, report.NamedAsChosen)
	}
}

func TestACaseOfThreeChangesIsRightWhenItsLineSaysNothingWrongAndGoesToThePlanner(t *testing.T) {
	three := Case{Words: "set P1, comment and claim", Context: Context{Path: "/"}, Action: Action{patch, statuses}, Also: []Action{{comment}, {claim}}, Asks: no()}
	two := Case{Words: "set P1 and comment", Context: Context{Path: "/"}, Action: Action{patch}, Also: []Action{{comment}}, Asks: no()}
	for _, row := range []struct {
		name                         string
		bend                         func(*Answer)
		right, every, handed, writes int
	}{
		{"no change named", func(*Answer) {}, 1, 0, 0, 0},
		{"every change named", func(a *Answer) { a.Named = []string{statuses, comment, claim} }, 1, 1, 0, 3},
		{"two named and one more", func(a *Answer) { a.Named, a.NamedPlanner, a.NamedAsked = []string{claim, statuses}, true, 3 }, 1, 0, 1, 2},
		{"one named and one more of three", func(a *Answer) { a.Named, a.NamedPlanner, a.NamedAsked = []string{claim}, true, 2 }, 0, 0, 0, 1},
		{"one named and four or more", func(a *Answer) { a.Named, a.NamedPlanner, a.NamedAsked = []string{claim}, true, FourOrMore }, 0, 0, 0, 1},
		{"two named as the whole", func(a *Answer) { a.Named = []string{claim, statuses} }, 0, 0, 0, 2},
		{"every change named and more", func(a *Answer) {
			a.Named, a.NamedPlanner, a.NamedAsked = []string{statuses, comment, claim}, true, FourOrMore
		}, 0, 0, 0, 3},
		{"a wrong write beside a right one", func(a *Answer) {
			a.Named, a.NamedPlanner, a.NamedAsked = []string{claim, "PUT /api/v2/asks/{id}/state"}, true, 3
		}, 0, 0, 0, 1},
		{"one route twice", func(a *Answer) { a.Named = []string{claim, claim, comment} }, 0, 0, 0, 2},
		{"both routes of one change and another", func(a *Answer) { a.Named = []string{patch, statuses, comment} }, 0, 0, 0, 2},
		{"a file line", func(a *Answer) {
			a.Line, a.Writes, a.Named = LineFile, WritesCreate, []string{statuses, comment, claim}
		}, 0, 0, 0, 0},
		{"an unanswered line", func(a *Answer) { a.Named, a.Decided = []string{statuses, comment, claim}, false }, 0, 0, 0, 0},
		{"the action's own choice of none", func(a *Answer) { a.Operations = nil }, 1, 0, 0, 0},
	} {
		cases := []Case{three, two}
		answers := rightAnswers(cases)
		row.bend(&answers[0])
		report, err := Score(cases, answers)
		if err != nil {
			t.Fatal(err)
		}
		if report.Many != 1 || report.ManyWrites != 3 || report.RightMany != row.right || report.EveryNamed != row.every || report.HandedMany != row.handed ||
			report.WritesNamed != row.writes || report.RightAction != 1+row.right {
			t.Errorf("%s: %d of %d right, %d naming every change, %d handed, %d of %d writes named, right action %d; want %d of 1, %d, %d, %d of 3, %d",
				row.name, report.RightMany, report.Many, report.EveryNamed, report.HandedMany, report.WritesNamed, report.ManyWrites, report.RightAction,
				row.right, row.every, row.handed, row.writes, 1+row.right)
		}
		if row.right == 0 && (len(report.Misses) != 1 || !report.Misses[0].Stated || !slices.Equal(report.Misses[0].GotOperations, answers[0].Named) ||
			report.Misses[0].GotPlanner != answers[0].NamedPlanner) {
			t.Errorf("%s: the misses are %+v; want the line's own statement, %v with the planner %t", row.name, report.Misses, answers[0].Named, answers[0].NamedPlanner)
		}
	}
}

func TestAPlannerLineOfFourOrMoreCountsAsTheCaseOfFourOrMoreChanges(t *testing.T) {
	five := Case{Words: "five things", Context: Context{Path: "/"}, Action: Action{patch}, Also: []Action{{comment}, {claim}, {statuses}, {"POST /api/v2/asks"}}, Asks: no()}
	three := Case{Words: "three things", Context: Context{Path: "/"}, Action: Action{patch}, Also: []Action{{comment}, {claim}}, Asks: no()}
	for _, row := range []struct {
		c     Case
		asked int
		right bool
	}{{five, FourOrMore, true}, {five, 3, false}, {three, FourOrMore, false}, {three, 3, true}} {
		if got := row.c.RightStatement(LineDo, []string{patch}, true, row.asked); got != row.right {
			t.Errorf("%q, one named and %d counted: RightStatement = %t, want %t", row.c.Words, row.asked, got, row.right)
		}
	}
}

func TestAScoreMeetsTheFloorsOnlyAtNinetyFivePercentRightAndInTime(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	score := func(answers []Answer) Report {
		t.Helper()
		report, err := Score(cases, answers)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	if report := score(rightAnswers(cases)); !report.Meets() || report.RightLine != len(cases) || report.RightAction != len(cases) {
		t.Fatalf("every answer right and fast: %+v, want the floors met", report)
	}
	slow := rightAnswers(cases)
	for i := range slow {
		slow[i].ActionMillis = 5000
	}
	if report := score(slow); !report.Meets() {
		t.Fatalf("every action slow: %+v, want the floors met, as the time floor is the line's alone", report)
	}
	lineMissing := func(a *Answer) {
		*a = Answer{Case: a.Case, Words: a.Words, Error: "timeout", Chose: true, Operations: a.Operations}
	}
	most := len(cases) / 20
	for _, row := range []struct {
		name  string
		bent  int
		bend  func(*Answer)
		meets bool
	}{
		{"the most lines wrong that 95% allows", most, func(a *Answer) { a.Line = LineSearch }, true},
		{"one line more wrong", most + 1, func(a *Answer) { a.Line = LineSearch }, false},
		{"one kind of write more wrong, with the right line on top", most + 1, func(a *Answer) { a.Writes = WritesCreate }, false},
		{"the most actions wrong that 95% allows", most, func(a *Answer) { a.Operations = []string{"an operation no case wants"} }, true},
		{"one action more wrong", most + 1, func(a *Answer) { a.Operations = []string{"an operation no case wants"} }, false},
		{"one action more of nothing", most + 1, func(a *Answer) { a.Operations = nil }, false},
		{"the most actions unanswered that 95% allows", most, func(a *Answer) { a.Chose, a.Operations = false, nil }, true},
		{"one action more unanswered", most + 1, func(a *Answer) { a.Chose, a.Operations = false, nil }, false},
		{"the most actions failed that 95% allows", most, func(a *Answer) { a.ActionError = "a typed decision left route without an answer it offered" }, true},
		{"one action more failed", most + 1, func(a *Answer) { a.ActionError = "a typed decision left route without an answer it offered" }, false},
		{"the most answers slow that 95% allows", most, func(a *Answer) { a.Millis = 501 }, true},
		{"one answer more slow", most + 1, func(a *Answer) { a.Millis = 500 }, false},
		{"the most answers missing that 95% allows", most, lineMissing, true},
		{"one answer more missing", most + 1, lineMissing, false},
	} {
		answers := rightAnswers(cases)
		bent := 0
		for i := range answers {
			if bent == row.bent {
				break
			}
			if cases[i].Line() != LineDo || cases[i].Writes() != WritesChange {
				continue
			}
			row.bend(&answers[i])
			bent++
		}
		if bent != row.bent {
			t.Fatalf("%s: bent %d answers, want %d", row.name, bent, row.bent)
		}
		if report := score(answers); report.Meets() != row.meets {
			t.Errorf("%s: Meets() = %t, want %t (%+v)", row.name, report.Meets(), row.meets, report)
		}
	}
}

func TestAFailedChoiceIsNeverARightAction(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	none := slices.IndexFunc(cases, func(c Case) bool { return c.Writes() == WritesNone })
	for name, fail := range map[string]func(*Answer){
		"a failed choice":            func(a *Answer) { a.Chose, a.ActionError = false, "the model: time: the decision went past 1s" },
		"a choice that was not made": func(a *Answer) { a.Chose = false },
	} {
		answers := rightAnswers(cases)
		fail(&answers[none])
		report, err := Score(cases, answers)
		if err != nil {
			t.Fatal(err)
		}
		if report.RightAction != len(cases)-1 || report.ActionUnanswered != 1 {
			t.Errorf("%s for words of no write: right action %d, unanswered %d; want %d and 1",
				name, report.RightAction, report.ActionUnanswered, len(cases)-1)
		}
	}
}

func TestEveryRepeatMeetsTheFloorsOnItsOwn(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, bend := range []func(*Answer){
		func(a *Answer) { a.Line = "a line no case wants" },
		func(a *Answer) { a.Operations = []string{"an operation no case wants"} },
	} {
		var answers []Answer
		for repeat := 1; repeat <= 3; repeat++ {
			run := rightAnswers(cases)
			for i := range run {
				run[i].Repeat = repeat
				if repeat == 1 && i <= len(cases)/20 {
					bend(&run[i])
				}
			}
			answers = append(answers, run...)
		}
		report, err := Score(cases, answers)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Repeats) != 3 || report.Repeats[0].Repeat != 1 || report.Repeats[0].Meets() || !report.Repeats[1].Meets() {
			t.Fatalf("the repeats are %+v, want three, the first under the floor and the second over it", report.Repeats)
		}
		if report.Share(report.RightLine) < RightFloor || report.Share(report.RightAction) < RightFloor || report.Meets() {
			t.Fatalf("three repeats with the first under the floor: right line %d, right action %d of %d, Meets() %t; want over 95%% pooled and the floor missed",
				report.RightLine, report.RightAction, report.Answers, report.Meets())
		}
	}
}

func TestTenChangedLabelsBringARightRunUnderTheFloor(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	answers := rightAnswers(cases)
	changed := slices.Clone(cases)
	flipped := 0
	for i := range changed {
		if flipped == 10 {
			break
		}
		if changed[i].Writes() == WritesNone {
			changed[i].Action = Action{comment}
			flipped++
		}
	}
	report, err := Score(changed, answers)
	if err != nil {
		t.Fatal(err)
	}
	if report.Meets() || report.RightLine != len(cases)-10 || report.RightAction != len(cases)-10 {
		t.Fatalf("ten labels changed: right line %d, right action %d of %d, Meets() %t; want %d of each right and the floor missed",
			report.RightLine, report.RightAction, report.Cases, report.Meets(), len(cases)-10)
	}
}

func TestEveryChangeMovedToAnotherOperationMissesTheActionFloorAndKeepsTheLine(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	answers := rightAnswers(cases)
	moved, err := MovedChanges(cases)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for i, c := range moved {
		if c.Writes() != cases[i].Writes() || c.Line() != cases[i].Line() || len(c.Changes()) != len(cases[i].Changes()) {
			t.Fatalf("case %d moved from %v to %v changes its line or its number of changes", i, cases[i].Changes(), c.Changes())
		}
		if cases[i].Writes() != WritesChange {
			kept++
			continue
		}
		for at, change := range c.Changes() {
			if slices.ContainsFunc(cases[i].Changes(), func(own Action) bool { return slices.Contains(own, change[0]) }) {
				t.Fatalf("case %d moves its change %d to %v, an operation one of its changes names", i, at, change)
			}
		}
	}
	report, err := Score(moved, answers)
	if err != nil {
		t.Fatal(err)
	}
	right, err := Score(cases, answers)
	if err != nil {
		t.Fatal(err)
	}
	if report.RightLine != right.RightLine || report.RightAction != kept || report.Share(report.RightAction) >= RightFloor || report.Meets() {
		t.Fatalf("every change moved: right line %d (was %d), right action %d of %d, Meets() %t; want the line kept, %d actions right (none and new issues) and the floor missed",
			report.RightLine, right.RightLine, report.RightAction, report.Answers, report.Meets(), kept)
	}
}

func TestAMovedChangeTakesAnotherOperationOfTheCases(t *testing.T) {
	cases := []Case{{Words: "a", Action: Action{patch}}, {Words: "b", Action: Action{comment}}, {Words: "c", Action: Action{ActionNone}}}
	moved, err := MovedChanges(cases)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(moved[0].Action, Action{comment}) || !slices.Equal(moved[1].Action, Action{patch}) || !slices.Equal(moved[2].Action, Action{ActionNone}) {
		t.Fatalf("moved %v, want each change moved to the other's operation and none kept", moved)
	}
}

func TestAMovedChangeTakesNoOperationOfAnyChangeOfItsCase(t *testing.T) {
	cases := []Case{{Words: "a", Action: Action{comment}, Also: []Action{{patch}}}, {Words: "b", Action: Action{claim}, Also: []Action{{statuses}}}}
	moved, err := MovedChanges(cases)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range moved {
		if c.RightAction(rightAnswers(cases)[i].Operations) {
			t.Errorf("case %q moved to %v is still right for its own operations", c.Words, c.Changes())
		}
	}
	took := func(c Case) []string {
		var names []string
		for _, change := range c.Changes() {
			names = append(names, change...)
		}
		return slices.Sorted(slices.Values(names))
	}
	if !slices.Equal(took(moved[0]), took(cases[1])) || !slices.Equal(took(moved[1]), took(cases[0])) {
		t.Errorf("moved %v and %v; want each case's changes moved to the other's operations", moved[0].Changes(), moved[1].Changes())
	}
	_, err = MovedChanges(cases[:1])
	if err == nil || !strings.Contains(err.Error(), "case 0") {
		t.Errorf("a case whose changes name every operation of the cases moved with %v; want an error that names it", err)
	}
}

func TestAnUndecidedLineIsNeverARightLine(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	answers := rightAnswers(cases)
	asks := slices.IndexFunc(cases, func(c Case) bool { return c.Line() == LineAsk })
	answers[asks].Decided = false
	report, err := Score(cases, answers)
	if err != nil {
		t.Fatal(err)
	}
	if report.RightLine != len(cases)-1 || report.RightLineOnTop != len(cases)-1 || report.Unanswered != 1 {
		t.Fatalf("a saved Ask line with no decision behind it: right line %d, line on top %d, unanswered %d; want %d, %d and 1",
			report.RightLine, report.RightLineOnTop, report.Unanswered, len(cases)-1, len(cases)-1)
	}
}

func TestAScoreRefusesAnswersOfOtherCases(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	answers := rightAnswers(cases)
	answers[3].Words = "something else"
	if _, err := Score(cases, answers); err == nil {
		t.Fatal("an answer to other words was scored")
	}
	if _, err := Score(cases, rightAnswers(cases)[:len(answers)-1]); err == nil {
		t.Fatal("a run that left a case out was scored")
	}
}
