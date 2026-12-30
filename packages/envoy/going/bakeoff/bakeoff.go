// Package bakeoff holds the decision cases of R13 and scores a decision model's answers to them:
// the right kind of write (none, new issues, or a change) and the right line on top (R2) for at
// least 95% of the cases, and 95% of the answers in under 500 ms, with every case answered.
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
	R13Cases    = 130
	RightFloor  = 0.95
	InTimeFloor = 0.95
	LineTime    = 500 * time.Millisecond
)

const (
	ActionNone     = "none"
	ActionNewIssue = "dispatch_issue"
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

//go:embed cases.json
var Files embed.FS

type Context struct {
	Path    string `json:"path"`
	Project string `json:"project,omitempty"`
	Issue   string `json:"issue,omitempty"`
	Block   string `json:"block,omitempty"`
}

type Case struct {
	Words   string  `json:"words"`
	Context Context `json:"context"`
	Action  string  `json:"action"`
	Asks    *bool   `json:"asks"`
}

// Writes names what the case's action asks Dispatch to write: nothing, new issues alone, or a
// change of existing items or a write beside them.
func (c Case) Writes() string {
	switch c.Action {
	case ActionNone:
		return WritesNone
	case ActionNewIssue:
		return WritesCreate
	}
	return WritesChange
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

type Answer struct {
	Case    int     `json:"case"`
	Repeat  int     `json:"repeat"`
	Words   string  `json:"words"`
	Writes  string  `json:"writes,omitempty"`
	Asks    *bool   `json:"asks,omitempty"`
	Line    string  `json:"line,omitempty"`
	Decided bool    `json:"decided"`
	Millis  float64 `json:"ms"`
	Error   string  `json:"error,omitempty"`
}

type Miss struct {
	Case       int    `json:"case"`
	Repeat     int    `json:"repeat"`
	Words      string `json:"words"`
	Action     string `json:"action"`
	WantWrites string `json:"want_writes"`
	WantLine   string `json:"want_line"`
	GotWrites  string `json:"got_writes,omitempty"`
	GotLine    string `json:"got_line,omitempty"`
	Error      string `json:"error,omitempty"`
}

type Report struct {
	Repeat      int      `json:"repeat,omitempty"`
	Cases       int      `json:"cases"`
	Answers     int      `json:"answers"`
	RightWrites int      `json:"right_writes"`
	RightLine   int      `json:"right_line"`
	Right       int      `json:"right"`
	InTime      int      `json:"in_time"`
	Unanswered  int      `json:"unanswered"`
	P50         float64  `json:"p50_ms"`
	P95         float64  `json:"p95_ms"`
	Misses      []Miss   `json:"misses,omitempty"`
	Repeats     []Report `json:"repeats,omitempty"`
}

// Share is the part of the answers that n counts.
func (r Report) Share(n int) float64 {
	if r.Answers == 0 {
		return 0
	}
	return float64(n) / float64(r.Answers)
}

// Meets reports whether the answers meet both floors of R13: the right kind of write and line on
// top for at least 95% of them, and at least 95% of them in under 500 ms. Every answer must be
// there, and where the cases were asked more than once, every repeat must meet the floors alone.
func (r Report) Meets() bool {
	if r.Answers == 0 || r.Unanswered > 0 || r.Share(r.Right) < RightFloor || r.Share(r.InTime) < InTimeFloor {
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

// Parse reads a cases file, refusing a case with no words, no action, or no label that says
// whether its words ask a question.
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
		case strings.TrimSpace(c.Action) == "":
			problems = append(problems, fmt.Sprintf("case %d (%q) names no action", i, c.Words))
		case c.Asks == nil:
			problems = append(problems, fmt.Sprintf("case %d (%q) does not say whether its words ask a question (asks)", i, c.Words))
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("bakeoff: cases.json: %s", strings.Join(problems, "; "))
	}
	return cases, nil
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
	var times []float64
	for _, a := range answers {
		c := cases[a.Case]
		answered := a.Error == "" && a.Line != ""
		writesRight, lineRight := answered && a.Writes == c.Writes(), answered && a.Line == c.Line()
		if writesRight {
			report.RightWrites++
		}
		if lineRight {
			report.RightLine++
		}
		if writesRight && lineRight {
			report.Right++
		} else {
			report.Misses = append(report.Misses, Miss{Case: a.Case, Repeat: a.Repeat, Words: c.Words, Action: c.Action, WantWrites: c.Writes(), WantLine: c.Line(),
				GotWrites: a.Writes, GotLine: a.Line, Error: a.Error})
		}
		if !answered {
			report.Unanswered++
			continue
		}
		times = append(times, a.Millis)
		if a.Millis < float64(LineTime/time.Millisecond) {
			report.InTime++
		}
	}
	slices.Sort(times)
	report.P50, report.P95 = percentile(times, 50), percentile(times, 95)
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

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}
