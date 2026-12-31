// Package bakeoff holds the decision cases of R13 and scores a decision model's answers to them,
// with two numbers, each with a floor of 95% of the cases. The right line is the right kind of
// write (none, new issues, or a change) and the right line on top (R2), with 95% of the answers in
// under 500 ms. The right action is the catalogue's write operations that the planner chooses for
// the words, against the operations the case names: nothing for a case whose action is none. A
// choice that the planner hands to its full run, as the words ask for more writes than it chose, is
// right only when the case asks for more changes than were chosen and each write chosen makes one
// of them. For a case of ManyChanges or more changes, the right action is the first line's own
// statement instead (RightStatement): a do line, whose Enter hands the whole request to the planner,
// that names no part of the request as if it were the whole. An unanswered line or action is a wrong
// one. Beside the floors, a report counts the do lines that name the changes they will plan, and how
// often the first line of a case of ManyChanges or more changes names each of them, which no floor
// holds.
package bakeoff

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	R13Cases    = 139
	RightFloor  = 0.95
	InTimeFloor = 0.95
	LineTime    = 500 * time.Millisecond
	ManyChanges = 3
	FourOrMore  = 4
)

const (
	ActionNone     = "none"
	ActionNewIssue = "POST /api/v2/issues"
)

const (
	WritesNone   = "none"
	WritesCreate = "create"
	WritesChange = "change"
)

const (
	LineSearch = "search"
	LineAsk    = "ask"
	LineDo     = "do"
	LineFile   = "file"
)

//go:embed cases.json three-writes.json
var Files embed.FS

type Context struct {
	Path    string `json:"path"`
	Project string `json:"project,omitempty"`
	Issue   string `json:"issue,omitempty"`
	Block   string `json:"block,omitempty"`
}

// Action is the catalogue operations that each make one change a case asks for, any one of them
// right. A cases file gives one operation as a string, and a list where two routes make the same
// change.
type Action []string

// UnmarshalJSON reads an operation name or a list of them.
func (a *Action) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*a = Action{one}
		return nil
	}
	var several []string
	if err := json.Unmarshal(data, &several); err != nil {
		return errors.New("an action is an operation name or a list of operation names")
	}
	*a = several
	return nil
}

// MarshalJSON writes one operation as a string and several as a list.
func (a Action) MarshalJSON() ([]byte, error) {
	if len(a) == 1 {
		return json.Marshal(a[0])
	}
	return json.Marshal([]string(a))
}

func (a Action) String() string {
	return strings.Join(a, " or ")
}

// Case is words typed in the bar on a page, the change they ask for in Action, and each further
// change in Also.
type Case struct {
	Words   string   `json:"words"`
	Context Context  `json:"context"`
	Action  Action   `json:"action"`
	Also    []Action `json:"also,omitempty"`
	Asks    *bool    `json:"asks"`
}

// Changes is each change that the case asks for, and none when its action is none.
func (c Case) Changes() []Action {
	if slices.Equal(c.Action, Action{ActionNone}) {
		return nil
	}
	return append([]Action{c.Action}, c.Also...)
}

// Writes names what the case's action asks Dispatch to write: nothing, new issues alone, or a
// change of existing items or a write beside them.
func (c Case) Writes() string {
	changes := c.Changes()
	if len(changes) == 0 {
		return WritesNone
	}
	for _, change := range changes {
		if !slices.Equal(change, Action{ActionNewIssue}) {
			return WritesChange
		}
	}
	return WritesCreate
}

// Line is the line on top that R2 gives the case: a change gives Do; a new issue alone gives File,
// and Do beside a question; with no action, words that ask give Ask, and other words the first
// search hit.
func (c Case) Line() string {
	asks := c.Asks != nil && *c.Asks
	switch {
	case c.Writes() == WritesChange:
		return LineDo
	case c.Writes() == WritesCreate && asks:
		return LineDo
	case c.Writes() == WritesCreate:
		return LineFile
	case asks:
		return LineAsk
	}
	return LineSearch
}

// RightAction reports whether chosen is the case's action: nothing for a case that asks for no
// change, and otherwise one distinct operation for each change, each among the operations that
// make it.
func (c Case) RightAction(chosen []string) bool {
	return len(chosen) == len(c.Changes()) && c.fits(chosen)
}

// RightHandoff reports whether a choice of chosen that went on to the planner's full run, as the
// words ask for more writes than were chosen, is right: the case asks for more changes than were
// chosen, at least one was chosen, and each chosen operation makes a change of its own. A choice of
// no write is never right here, as the bakeoff does not measure the planner's own run.
func (c Case) RightHandoff(chosen []string) bool {
	return len(chosen) > 0 && len(chosen) < len(c.Changes()) && c.fits(chosen)
}

// RightStatement reports whether the first line of a case of ManyChanges or more changes, a line of
// the kind line that names the operations named and, when planner, as many more changes as asked
// counts beside them (asked minus the ones named), states nothing wrong and hands the whole request
// to the planner. It must be a do line, and each operation it names must make a change of its own.
// Then it names no change, or every change and no planner, or fewer than every change with the
// planner and a count of changes that is the case's own, or FourOrMore for a case of as many or more.
func (c Case) RightStatement(line string, named []string, planner bool, asked int) bool {
	changes := len(c.Changes())
	if line != LineDo || !c.fits(named) {
		return false
	}
	switch {
	case !planner:
		return len(named) == 0 || len(named) == changes
	default:
		return len(named) > 0 && len(named) < changes && (asked == changes || asked == FourOrMore && changes >= FourOrMore)
	}
}

func (c Case) fits(chosen []string) bool {
	return c.made(chosen) == len(chosen)
}

func (c Case) made(chosen []string) int {
	chosen = slices.Compact(slices.Sorted(slices.Values(chosen)))
	changes := c.Changes()
	makes := make([]int, len(changes))
	for i := range makes {
		makes[i] = -1
	}
	var place func(operation int, tried []bool) bool
	place = func(operation int, tried []bool) bool {
		for change, names := range changes {
			if tried[change] || !slices.Contains(names, chosen[operation]) {
				continue
			}
			tried[change] = true
			if makes[change] < 0 || place(makes[change], tried) {
				makes[change] = operation
				return true
			}
		}
		return false
	}
	made := 0
	for operation := range chosen {
		if place(operation, make([]bool, len(changes))) {
			made++
		}
	}
	return made
}

type Answer struct {
	Case         int      `json:"case"`
	Repeat       int      `json:"repeat"`
	Words        string   `json:"words"`
	Writes       string   `json:"writes,omitempty"`
	Asks         *bool    `json:"asks,omitempty"`
	Line         string   `json:"line,omitempty"`
	Decided      bool     `json:"decided"`
	Millis       float64  `json:"ms"`
	Error        string   `json:"error,omitempty"`
	Chose        bool     `json:"chose"`
	Operations   []string `json:"operations,omitempty"`
	Planner      bool     `json:"planner,omitempty"`
	ActionMillis float64  `json:"action_ms,omitempty"`
	ActionError  string   `json:"action_error,omitempty"`
	Asked        int      `json:"asked,omitempty"`
	Named        []string `json:"named,omitempty"`
	NamedPlanner bool     `json:"named_planner,omitempty"`
	NamedAsked   int      `json:"named_asked,omitempty"`
}

type Miss struct {
	Case          int      `json:"case"`
	Repeat        int      `json:"repeat"`
	Words         string   `json:"words"`
	Changes       []Action `json:"changes,omitempty"`
	RightLine     bool     `json:"right_line"`
	RightAction   bool     `json:"right_action"`
	WantWrites    string   `json:"want_writes"`
	WantLine      string   `json:"want_line"`
	GotWrites     string   `json:"got_writes,omitempty"`
	GotLine       string   `json:"got_line,omitempty"`
	Error         string   `json:"error,omitempty"`
	GotOperations []string `json:"got_operations,omitempty"`
	GotPlanner    bool     `json:"got_planner,omitempty"`
	Stated        bool     `json:"stated,omitempty"`
	ActionError   string   `json:"action_error,omitempty"`
}

type Report struct {
	Repeat           int      `json:"repeat,omitempty"`
	Cases            int      `json:"cases"`
	Answers          int      `json:"answers"`
	RightWrites      int      `json:"right_writes"`
	RightLineOnTop   int      `json:"right_line_on_top"`
	RightLine        int      `json:"right_line"`
	InTime           int      `json:"in_time"`
	Unanswered       int      `json:"unanswered"`
	P50              float64  `json:"p50_ms"`
	P95              float64  `json:"p95_ms"`
	RightAction      int      `json:"right_action"`
	Planner          int      `json:"planner"`
	RightPlanner     int      `json:"right_planner"`
	ActionUnanswered int      `json:"action_unanswered"`
	ActionP50        float64  `json:"action_p50_ms"`
	ActionP95        float64  `json:"action_p95_ms"`
	DoLines          int      `json:"do_lines"`
	DoP50            float64  `json:"do_p50_ms"`
	DoP95            float64  `json:"do_p95_ms"`
	NamedLines       int      `json:"named_lines"`
	NamedAsChosen    int      `json:"named_as_chosen"`
	Many             int      `json:"many"`
	RightMany        int      `json:"right_many"`
	HandedMany       int      `json:"handed_many"`
	EveryNamed       int      `json:"every_named"`
	ManyWrites       int      `json:"many_writes"`
	WritesNamed      int      `json:"writes_named"`
	Misses           []Miss   `json:"misses,omitempty"`
	Repeats          []Report `json:"repeats,omitempty"`
}

// Share is the part of the answers that n counts.
func (r Report) Share(n int) float64 {
	if r.Answers == 0 {
		return 0
	}
	return float64(n) / float64(r.Answers)
}

// Meets reports whether the answers meet the floors of R13: the right line and the right action
// each for at least 95% of them, and at least 95% of the lines in under 500 ms. An unanswered line
// or action counts only as a wrong one, and where the cases were asked more than once, every repeat
// must meet the floors alone.
func (r Report) Meets() bool {
	if r.Answers == 0 || r.Share(r.RightLine) < RightFloor || r.Share(r.RightAction) < RightFloor ||
		r.Share(r.InTime) < InTimeFloor {
		return false
	}
	for _, each := range r.Repeats {
		if !each.Meets() {
			return false
		}
	}
	return true
}

// Load reads cases.json from fsys (Parse).
func Load(fsys fs.FS) ([]Case, error) {
	data, err := fs.ReadFile(fsys, "cases.json")
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads a cases file, refusing a case with no words, no action, an empty operation name,
// none beside an operation, or no label that says whether its words ask a question.
func Parse(data []byte) ([]Case, error) {
	var cases []Case
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cases); err != nil {
		return nil, fmt.Errorf("bakeoff: cases.json: %w", err)
	}
	var problems []string
	for i, c := range cases {
		switch {
		case strings.TrimSpace(c.Words) == "":
			problems = append(problems, fmt.Sprintf("case %d has no words", i))
		case len(c.Action) == 0:
			problems = append(problems, fmt.Sprintf("case %d (%q) names no action", i, c.Words))
		case !wellNamed(c):
			problems = append(problems, fmt.Sprintf("case %d (%q) names an empty operation, or none beside an operation", i, c.Words))
		case c.Asks == nil:
			problems = append(problems, fmt.Sprintf("case %d (%q) does not say whether its words ask a question (asks)", i, c.Words))
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("bakeoff: cases.json: %s", strings.Join(problems, "; "))
	}
	return cases, nil
}

func wellNamed(c Case) bool {
	if c.Changes() == nil {
		return len(c.Also) == 0
	}
	for _, change := range c.Changes() {
		if len(change) == 0 || slices.ContainsFunc(change, func(name string) bool { return strings.TrimSpace(name) == "" || name == ActionNone }) {
			return false
		}
	}
	return true
}

// Score puts every answer to its case. Each case must have the same number of answers, each with
// the case's words, so a run of other cases, or one that left a case out, is refused. Answers of
// more than one repeat are also scored repeat by repeat, in Repeats.
func Score(cases []Case, answers []Answer) (Report, error) {
	if len(cases) == 0 {
		return Report{}, errors.New("bakeoff: no cases to score")
	}
	per := make([]int, len(cases))
	for _, a := range answers {
		if a.Case < 0 || a.Case >= len(cases) || a.Words != cases[a.Case].Words {
			return Report{}, fmt.Errorf("bakeoff: answer to case %d is to %q, which is not that case", a.Case, a.Words)
		}
		per[a.Case]++
	}
	if slices.Min(per) == 0 || slices.Min(per) != slices.Max(per) {
		return Report{}, fmt.Errorf("bakeoff: the cases have from %d to %d answers each, want the same number for every case", slices.Min(per), slices.Max(per))
	}
	report := Report{Cases: len(cases), Answers: len(answers)}
	var times, doTimes, actionTimes []float64
	for _, a := range answers {
		c := cases[a.Case]
		answered := a.Decided && a.Error == "" && a.Line != ""
		writesRight, lineOnTop := answered && a.Writes == c.Writes(), answered && a.Line == c.Line()
		chose := a.Chose && a.ActionError == ""
		many := len(c.Changes()) >= ManyChanges
		actionRight := chose && c.RightAction(a.Operations)
		switch {
		case many:
			actionRight = answered && c.RightStatement(a.Line, a.Named, a.NamedPlanner, a.NamedAsked)
		case chose && a.Planner:
			actionRight = c.RightHandoff(a.Operations)
			report.Planner++
			if actionRight {
				report.RightPlanner++
			}
		}
		lineRight := writesRight && lineOnTop
		if writesRight {
			report.RightWrites++
		}
		if lineOnTop {
			report.RightLineOnTop++
		}
		if lineRight {
			report.RightLine++
		}
		if actionRight {
			report.RightAction++
		}
		if !lineRight || !actionRight {
			miss := Miss{Case: a.Case, Repeat: a.Repeat, Words: c.Words, Changes: c.Changes(),
				RightLine: lineRight, RightAction: actionRight, WantWrites: c.Writes(), WantLine: c.Line(),
				GotWrites: a.Writes, GotLine: a.Line, Error: a.Error, GotOperations: a.Operations, GotPlanner: a.Planner, ActionError: a.ActionError}
			if many {
				miss.GotOperations, miss.GotPlanner, miss.Stated, miss.ActionError = a.Named, a.NamedPlanner, true, ""
			}
			report.Misses = append(report.Misses, miss)
		}
		report.tally(c, a, answered)
		if chose {
			actionTimes = append(actionTimes, a.ActionMillis)
		} else {
			report.ActionUnanswered++
		}
		if !answered {
			report.Unanswered++
			continue
		}
		times = append(times, a.Millis)
		if a.Line == LineDo {
			doTimes = append(doTimes, a.Millis)
		}
		if a.Millis < float64(LineTime/time.Millisecond) {
			report.InTime++
		}
	}
	slices.Sort(times)
	slices.Sort(doTimes)
	slices.Sort(actionTimes)
	report.DoP50, report.DoP95 = percentile(doTimes, 50), percentile(doTimes, 95)
	report.P50, report.P95 = percentile(times, 50), percentile(times, 95)
	report.ActionP50, report.ActionP95 = percentile(actionTimes, 50), percentile(actionTimes, 95)
	byRepeat := map[int][]Answer{}
	for _, a := range answers {
		byRepeat[a.Repeat] = append(byRepeat[a.Repeat], a)
	}
	if len(byRepeat) > 1 {
		for _, n := range slices.Sorted(maps.Keys(byRepeat)) {
			each, err := Score(cases, byRepeat[n])
			if err != nil {
				return Report{}, fmt.Errorf("bakeoff: repeat %d: %w", n, err)
			}
			each.Repeat, each.Misses = n, nil
			report.Repeats = append(report.Repeats, each)
		}
	}
	return report, nil
}

func (r *Report) tally(c Case, a Answer, answered bool) {
	if answered && a.Line == LineDo {
		r.DoLines++
		if len(a.Named) > 0 {
			r.NamedLines++
			if slices.Equal(a.Named, a.Operations) && a.NamedPlanner == a.Planner {
				r.NamedAsChosen++
			}
		}
	}
	if len(c.Changes()) < ManyChanges {
		return
	}
	r.Many++
	r.ManyWrites += len(c.Changes())
	if !answered || a.Line != LineDo {
		return
	}
	r.WritesNamed += c.made(a.Named)
	if !c.RightStatement(a.Line, a.Named, a.NamedPlanner, a.NamedAsked) {
		return
	}
	r.RightMany++
	switch len(a.Named) {
	case len(c.Changes()):
		r.EveryNamed++
	case 0:
	default:
		r.HandedMany++
	}
}

// MovedChanges is the control of the right action: the same cases with every change of a case
// that asks for a change moved to other operations of the cases' own changes, each one that none of
// the case's changes names, which keeps the kind of write and the line on top of every case. Only a
// case of no write or of new issues alone keeps its action, so a run right on every case reads that
// share of right actions. It fails when a case names so many of the operations that its changes
// cannot all move.
func MovedChanges(cases []Case) ([]Case, error) {
	var pool []string
	for _, c := range cases {
		for _, change := range c.Changes() {
			pool = append(pool, change...)
		}
	}
	slices.Sort(pool)
	pool = slices.DeleteFunc(slices.Compact(pool), func(name string) bool { return name == ActionNewIssue })
	moved := slices.Clone(cases)
	for i, c := range cases {
		if c.Writes() != WritesChange {
			continue
		}
		var own []string
		for _, change := range c.Changes() {
			own = append(own, change...)
		}
		changes := make([]Action, len(c.Changes()))
		for at := range changes {
			for k := range pool {
				name := pool[(i+at+k)%len(pool)]
				if !slices.Contains(own, name) {
					changes[at], own = Action{name}, append(own, name)
					break
				}
			}
			if changes[at] == nil {
				return nil, fmt.Errorf("bakeoff: case %d (%q) names too many of the cases' operations to move its %d changes to others", i, c.Words, len(changes))
			}
		}
		moved[i].Action, moved[i].Also = changes[0], changes[1:]
	}
	return moved, nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}
