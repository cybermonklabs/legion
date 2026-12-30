package bakeoff

import (
	"strings"
	"testing"
	"testing/fstest"
)

func yes() *bool { v := true; return &v }

func no() *bool { v := false; return &v }

func TestTheLineOnTopFollowsTheActionAndWhetherTheWordsAsk(t *testing.T) {
	for _, row := range []struct {
		action string
		asks   *bool
		writes string
		line   string
	}{
		{"none", yes(), WritesNone, LineAsk},
		{"none", no(), WritesNone, LineSearch},
		{"dispatch_issue", no(), WritesCreate, LineFile},
		{"dispatch_issue", yes(), WritesCreate, LineDo},
		{"dispatch_comment", no(), WritesChange, LineDo},
		{"dispatch_issue_update", yes(), WritesChange, LineDo},
	} {
		c := Case{Words: "w", Action: row.action, Asks: row.asks}
		if got := c.Writes(); got != row.writes {
			t.Errorf("%s: Writes() = %q, want %q", row.action, got, row.writes)
		}
		if got := c.Line(); got != row.line {
			t.Errorf("%s asks=%t: Line() = %q, want %q", row.action, *row.asks, got, row.line)
		}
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
	lines := map[string]int{}
	for _, c := range cases {
		lines[c.Line()]++
	}
	for _, line := range []string{LineAsk, LineDo, LineFile, LineSearch} {
		if lines[line] == 0 {
			t.Errorf("no case has the line %s on top: %v", line, lines)
		}
	}
	if lines[LineSearch] < len(cases)/10 {
		t.Errorf("%d of %d cases have the first search hit on top, want at least a tenth, so that a decision that never searches misses the floor", lines[LineSearch], len(cases))
	}
}

func TestACaseThatDoesNotSayWhetherItAsksIsRefused(t *testing.T) {
	files := fstest.MapFS{"cases.json": {Data: []byte(`[{"words":"close DEMO-1","context":{"path":"/"},"action":"dispatch_issue_update"}]`)}}
	if _, err := Load(files); err == nil || !strings.Contains(err.Error(), "asks") {
		t.Fatalf("Load = %v, want a refusal naming asks", err)
	}
}

func rightAnswers(cases []Case) []Answer {
	answers := make([]Answer, len(cases))
	for i, c := range cases {
		answers[i] = Answer{Case: i, Words: c.Words, Writes: c.Writes(), Line: c.Line(), Decided: true, Millis: 100}
	}
	return answers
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
	if report := score(rightAnswers(cases)); !report.Meets() || report.Right != len(cases) {
		t.Fatalf("every answer right and fast: %+v, want the floors met", report)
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
		{"one action more wrong, with the right line", most + 1, func(a *Answer) { a.Writes = WritesCreate }, false},
		{"the most answers slow that 95% allows", most, func(a *Answer) { a.Millis = 501 }, true},
		{"one answer more slow", most + 1, func(a *Answer) { a.Millis = 500 }, false},
		{"one answer missing", 1, func(a *Answer) { *a = Answer{Case: a.Case, Words: a.Words, Error: "timeout"} }, false},
		{"one answer more missing", most + 1, func(a *Answer) { *a = Answer{Case: a.Case, Words: a.Words, Error: "timeout"} }, false},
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
		if report := score(answers); report.Meets() != row.meets {
			t.Errorf("%s: Meets() = %t, want %t (%+v)", row.name, report.Meets(), row.meets, report)
		}
	}
}

func TestEveryRepeatMeetsTheFloorsOnItsOwn(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	var answers []Answer
	for repeat := 1; repeat <= 3; repeat++ {
		run := rightAnswers(cases)
		for i := range run {
			run[i].Repeat = repeat
			if repeat == 1 && i <= len(cases)/20 {
				run[i].Line = "a line no case wants"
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
	if report.Share(report.Right) < RightFloor || report.Meets() {
		t.Fatalf("three repeats with the first under the floor: right %d of %d, Meets() %t; want over 95%% pooled and the floor missed", report.Right, report.Answers, report.Meets())
	}
}

func TestTenChangedLabelsBringARightRunUnderTheFloor(t *testing.T) {
	cases, err := Load(Files)
	if err != nil {
		t.Fatal(err)
	}
	answers := rightAnswers(cases)
	changed := append([]Case(nil), cases...)
	flipped := 0
	for i := range changed {
		if flipped == 10 {
			break
		}
		if changed[i].Action == ActionNone {
			changed[i].Action = "dispatch_comment"
			flipped++
		}
	}
	report, err := Score(changed, answers)
	if err != nil {
		t.Fatal(err)
	}
	if report.Meets() || report.Right != len(cases)-10 {
		t.Fatalf("ten labels changed: right %d of %d, Meets() %t; want %d right and the floor missed", report.Right, report.Cases, report.Meets(), len(cases)-10)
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
