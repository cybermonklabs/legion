package eval

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Line sets. Dev cases tune the judgment of the command bar's first line, held cases are kept out
// of that tuning and give its final measure, and seen cases were tuned on before the split.
const (
	LineSetDev  = "dev"
	LineSetHeld = "held"
	LineSetSeen = "seen"
)

// LineKinds are the kinds of words the first-line cases hold.
var LineKinds = []string{
	"change", "change_compound", "split", "change_nokey",
	"question_dispatch", "question_work", "question_general",
	"new_issue", "new_issue_bare", "new_issue_question", "new_issue_more",
	"fault_report", "search", "ask_answer", "ask_question",
	"issue_page_do", "issue_page_ask", "issue_page_file", "issue_page_search",
}

// FirstLines are the lines a case can want.
var FirstLines = []string{"search", "ask", "do", "file"}

//go:embed lines.json
var linesJSON []byte

// LineCase is words typed into the command bar on a page, with the first line they want. Also
// names other lines that are right for the words too.
type LineCase struct {
	Set   string   `json:"set"`
	Kind  string   `json:"kind"`
	Line  string   `json:"line"`
	Also  []string `json:"also,omitempty"`
	Page  LinePage `json:"page"`
	Words string   `json:"words"`
	From  string   `json:"from,omitempty"`
}

// LinePage is the page the words were typed on.
type LinePage struct {
	Path    string `json:"path"`
	Project string `json:"project,omitempty"`
	Issue   string `json:"issue,omitempty"`
}

// Right says whether line is right for the case.
func (c LineCase) Right(line string) bool {
	return line == c.Line || slices.Contains(c.Also, line)
}

// LoadLineCases reads the first-line cases and refuses a case that names no known set, kind or
// line, and words typed twice on one page.
func LoadLineCases() ([]LineCase, error) {
	var cases []LineCase
	if err := json.Unmarshal(linesJSON, &cases); err != nil {
		return nil, fmt.Errorf("lines.json: %w", err)
	}
	var problems []string
	seen := map[string]int{}
	for i, c := range cases {
		where := fmt.Sprintf("case %d (%q)", i+1, c.Words)
		if !slices.Contains([]string{LineSetDev, LineSetHeld, LineSetSeen}, c.Set) {
			problems = append(problems, fmt.Sprintf("%s is in the set %q", where, c.Set))
		}
		if !slices.Contains(LineKinds, c.Kind) {
			problems = append(problems, fmt.Sprintf("%s is of the kind %q", where, c.Kind))
		}
		for _, line := range append([]string{c.Line}, c.Also...) {
			if !slices.Contains(FirstLines, line) {
				problems = append(problems, fmt.Sprintf("%s wants the line %q", where, line))
			}
		}
		if strings.TrimSpace(c.Words) == "" || c.Page.Path == "" {
			problems = append(problems, where+" has no words or no page")
		}
		key := c.Page.Path + "\x00" + c.Words
		if first, twice := seen[key]; twice {
			problems = append(problems, fmt.Sprintf("%s repeats case %d", where, first))
		}
		seen[key] = i + 1
	}
	if len(problems) != 0 {
		return nil, fmt.Errorf("lines.json: %s", strings.Join(problems, "; "))
	}
	return cases, nil
}

// LineTry is one reading of one case's words.
type LineTry struct {
	Case    int                `json:"case"`
	Try     int                `json:"try"`
	Line    string             `json:"line"`
	Decided bool               `json:"decided"`
	Served  string             `json:"served"`
	Millis  float64            `json:"millis"`
	Nouls   map[string]float64 `json:"nouls,omitempty"`
	Create  bool               `json:"create"`
	Change  bool               `json:"change"`
	Err     string             `json:"err,omitempty"`
}

// LineRow counts the tries of one kind of words in one set.
type LineRow struct {
	Set, Kind   string
	Cases       int
	Tries       int
	Right       int
	CasesRight  int
	WrongFiles  int
	ServedRight int
}

// LineReport is what a run of the first-line cases measured.
type LineReport struct {
	Rows       []LineRow
	Millis50   float64
	Millis95   float64
	Over       int
	Tries      int
	WrongFiles []string
}

// ReportLines counts the tries of cases by set and kind. A case is right when each of its tries
// gives a right line, and a wrong File is a try that gives file to words that want another line.
// Served is the line the bar shows, which bound cuts short.
func ReportLines(cases []LineCase, tries []LineTry, bound float64) LineReport {
	type key struct{ set, kind string }
	rows := map[key]*LineRow{}
	wrongCase := map[int]bool{}
	tried := map[int]bool{}
	var report LineReport
	var millis []float64
	for _, try := range tries {
		c := cases[try.Case]
		k := key{c.Set, c.Kind}
		if rows[k] == nil {
			rows[k] = &LineRow{Set: c.Set, Kind: c.Kind}
		}
		row := rows[k]
		row.Tries++
		tried[try.Case] = true
		if c.Right(try.Line) {
			row.Right++
		} else {
			wrongCase[try.Case] = true
		}
		if c.Right(try.Served) {
			row.ServedRight++
		}
		if try.Line == "file" && !c.Right("file") {
			row.WrongFiles++
			report.WrongFiles = append(report.WrongFiles, c.Words)
		}
		millis = append(millis, try.Millis)
		if try.Millis > bound {
			report.Over++
		}
	}
	for i, c := range cases {
		if !tried[i] {
			continue
		}
		row := rows[key{c.Set, c.Kind}]
		row.Cases++
		if !wrongCase[i] {
			row.CasesRight++
		}
	}
	for _, row := range rows {
		report.Rows = append(report.Rows, *row)
	}
	slices.SortFunc(report.Rows, func(a, b LineRow) int {
		if a.Set != b.Set {
			return strings.Compare(a.Set, b.Set)
		}
		return slices.Index(LineKinds, a.Kind) - slices.Index(LineKinds, b.Kind)
	})
	slices.Sort(millis)
	report.Tries = len(millis)
	report.Millis50, report.Millis95 = quantile(millis, 0.5), quantile(millis, 0.95)
	return report
}

func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(math.Ceil(q*float64(len(sorted))))-1]
}

// LineRightFloor is the least share of a run's readings of the line cases that must give a right
// first line. With one try a case it is the share of the cases.
const LineRightFloor = 0.95

// LineMillisFloor is the time in milliseconds that the 95th percentile of a run's readings must
// stay under: the bound the bar waits for a first line before it shows one.
const LineMillisFloor = 500.0

// Misses answers each floor the report misses: fewer than LineRightFloor of its readings giving a
// right line, a 95th percentile of LineMillisFloor or more, or no reading at all. None means the
// run meets them.
func (r LineReport) Misses() []string {
	if r.Tries == 0 {
		return []string{"the run made no reading"}
	}
	right := 0
	for _, row := range r.Rows {
		right += row.Right
	}
	var misses []string
	if share := float64(right) / float64(r.Tries); share < LineRightFloor {
		misses = append(misses, fmt.Sprintf("%d of %d readings (%.1f%%) give a right line, under %.0f%%", right, r.Tries, 100*share, 100*LineRightFloor))
	}
	if r.Millis95 >= LineMillisFloor {
		misses = append(misses, fmt.Sprintf("the 95th percentile of the readings took %.0f ms, not under %.0f ms", r.Millis95, LineMillisFloor))
	}
	return misses
}
