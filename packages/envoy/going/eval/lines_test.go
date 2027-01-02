package eval

import (
	"math"
	"slices"
	"testing"
)

func TestTheLineCasesHoldEveryKindWithAThirdHeldOut(t *testing.T) {
	t.Parallel()
	cases, err := LoadLineCases()
	if err != nil {
		t.Fatal(err)
	}
	split := map[string][2]int{}
	lines := map[string]map[string]bool{}
	for _, c := range cases {
		if lines[c.Kind] == nil {
			lines[c.Kind] = map[string]bool{}
		}
		lines[c.Kind][c.Line] = true
		count := split[c.Kind]
		switch c.Set {
		case LineSetDev:
			count[0]++
		case LineSetHeld:
			count[1]++
		}
		split[c.Kind] = count
	}
	if total := len(cases); total < 160 {
		t.Errorf("lines.json holds %d cases, want at least 160", total)
	}
	for _, kind := range LineKinds {
		dev, held := split[kind][0], split[kind][1]
		if dev+held < 5 {
			t.Errorf("the kind %s has %d new cases, want at least 5", kind, dev+held)
		}
		if want := int(math.Round(float64(dev+held) / 3)); held != want {
			t.Errorf("the kind %s holds %d of its %d new cases out, want a third, %d", kind, held, dev+held, want)
		}
		if len(lines[kind]) != 1 {
			t.Errorf("the cases of the kind %s want the lines %v, want one line for a kind", kind, lines[kind])
		}
	}
}

func TestALineReportCountsACaseRightOnlyWhenEachTryIsRight(t *testing.T) {
	t.Parallel()
	cases := []LineCase{
		{Set: LineSetDev, Kind: "split", Line: "do", Words: "split DEMO-6 in two"},
		{Set: LineSetDev, Kind: "new_issue", Line: "file", Also: []string{"do"}, Words: "file a bug: the export hangs"},
		{Set: LineSetHeld, Kind: "search", Line: "search", Words: "export timeout"},
	}
	tries := []LineTry{
		{Case: 0, Line: "do", Served: "do", Millis: 300},
		{Case: 0, Line: "file", Served: "ask", Millis: 700},
		{Case: 1, Line: "do", Served: "file", Millis: 200},
		{Case: 1, Line: "file", Served: "file", Millis: 400},
		{Case: 2, Line: "file", Served: "search", Millis: 100},
	}
	report := ReportLines(cases, tries, 500)
	want := []LineRow{
		{Set: LineSetDev, Kind: "split", Cases: 1, Tries: 2, Right: 1, ServedRight: 1, WrongFiles: 1},
		{Set: LineSetDev, Kind: "new_issue", Cases: 1, Tries: 2, Right: 2, CasesRight: 1, ServedRight: 2},
		{Set: LineSetHeld, Kind: "search", Cases: 1, Tries: 1, ServedRight: 1, WrongFiles: 1},
	}
	if !slices.Equal(report.Rows, want) {
		t.Errorf("the rows are %+v, want %+v", report.Rows, want)
	}
	if !slices.Equal(report.WrongFiles, []string{"split DEMO-6 in two", "export timeout"}) {
		t.Errorf("the wrong File lines are %q, want the split and the search", report.WrongFiles)
	}
	if report.Millis50 != 300 || report.Millis95 != 700 || report.Over != 1 || report.Tries != 5 {
		t.Errorf("the times read p50 %v, p95 %v, %d over the bound of %d tries, want 300, 700, 1 of 5", report.Millis50, report.Millis95, report.Over, report.Tries)
	}
}

func TestALineRunMeetsItsFloorsAndTenChangedExpectationsOrAllAskFallUnderThem(t *testing.T) {
	t.Parallel()
	cases, err := LoadLineCases()
	if err != nil {
		t.Fatal(err)
	}
	var dev []LineCase
	for _, c := range cases {
		if c.Set == LineSetDev && len(dev) < 100 {
			dev = append(dev, c)
		}
	}
	if len(dev) == 0 || float64(len(dev)-10)/float64(len(dev)) >= LineRightFloor {
		t.Fatalf("UNKNOWN: the first dev cases are %d, so ten changed expectations cannot fall under %.0f%%", len(dev), 100*LineRightFloor)
	}
	read := func(wanted []LineCase, line func(int) string, millis float64) LineReport {
		tries := make([]LineTry, len(wanted))
		for i := range wanted {
			tries[i] = LineTry{Case: i, Line: line(i), Served: line(i), Decided: true, Millis: millis}
		}
		return ReportLines(wanted, tries, LineMillisFloor)
	}
	given := func(i int) string { return dev[i].Line }
	if misses := read(dev, given, 120).Misses(); len(misses) != 0 {
		t.Fatalf("a run that gives every case its line in 120 ms misses the floors: %v", misses)
	}
	if misses := read(dev, given, LineMillisFloor).Misses(); len(misses) != 1 {
		t.Errorf("a run whose readings take %.0f ms misses %v, want the time floor alone", LineMillisFloor, misses)
	}
	changed := slices.Clone(dev)
	for i, moved := 0, 0; i < len(changed) && moved < 10; i++ {
		for _, line := range FirstLines {
			if !changed[i].Right(line) {
				changed[i].Line, changed[i].Also = line, nil
				moved++
				break
			}
		}
	}
	if misses := read(changed, given, 120).Misses(); len(misses) != 1 {
		t.Errorf("the same readings against ten changed expectations miss %v, want the right-line floor", misses)
	}
	if misses := read(dev, func(int) string { return "ask" }, 120).Misses(); len(misses) != 1 {
		t.Errorf("a run that gives every case ask misses %v, want the right-line floor", misses)
	}
	if misses := ReportLines(nil, nil, LineMillisFloor).Misses(); len(misses) == 0 {
		t.Error("a run with no reading meets the floors")
	}
}
