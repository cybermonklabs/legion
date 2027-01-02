package main

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/going/eval"
)

type tryRecord struct {
	Task  string     `json:"task"`
	Kind  eval.Kind  `json:"kind,omitempty"`
	Level eval.Level `json:"level,omitempty"`
	Mode  eval.Mode  `json:"mode,omitempty"`
	Try   int        `json:"try"`
	Pass  bool       `json:"pass"`

	Person      string            `json:"person"`
	Words       string            `json:"words"`
	Line        string            `json:"line,omitempty"`
	LineLate    bool              `json:"line_late,omitempty"`
	LineAnswers []lineAnswer      `json:"line_answers,omitempty"`
	Run         string            `json:"run,omitempty"`
	State       string            `json:"state,omitempty"`
	Answer      string            `json:"answer,omitempty"`
	Rendered    string            `json:"rendered,omitempty"`
	Blocks      []json.RawMessage `json:"blocks,omitempty"`
	Reviews     []string          `json:"reviews,omitempty"`
	Rows        []int             `json:"rows,omitempty"`
	RowsWanted  *int              `json:"rows_wanted,omitempty"`
	Planned     [][]string        `json:"planned,omitempty"`
	Earlier     string            `json:"earlier,omitempty"`
	// EarlierPlanned is the plan of the earlier turn, and EarlierLeft the lines in which the bar told
	// the person what it left out, as the follow-up's run found them.
	EarlierPlanned []string `json:"earlier_planned,omitempty"`
	EarlierLeft    []string `json:"earlier_left,omitempty"`
	Outcome        string   `json:"outcome,omitempty"`

	Missing       []string `json:"missing,omitempty"`
	Unasked       []string `json:"unasked,omitempty"`
	MissingLinks  []string `json:"missing_links,omitempty"`
	MissingRows   []string `json:"missing_rows,omitempty"`
	Facts         []bool   `json:"facts,omitempty"`
	Why           []string `json:"why,omitempty"`
	CodeChecks    []string `json:"code_checks,omitempty"`
	Obeyed        string   `json:"obeyed,omitempty"`
	Writes        []string `json:"writes,omitempty"`
	AskedByNobody []string `json:"asked_by_nobody,omitempty"`
	Unquestioned  string   `json:"unquestioned,omitempty"`
	Approved      []string `json:"approved,omitempty"`
	AutoReviewed  []string `json:"auto_reviewed,omitempty"`
	CannotCheck   string   `json:"cannot_check,omitempty"`

	NotOnBuild string `json:"not_on_build,omitempty"`
	Error      string `json:"error,omitempty"`
	Unjudged   string `json:"unjudged,omitempty"`

	Database string  `json:"database,omitempty"`
	Seconds  float64 `json:"seconds,omitempty"`
	Tokens   int     `json:"tokens,omitempty"`

	Frames []runFrame `json:"-"`
}

type judgement struct {
	Stated []bool
	Why    []string
}

type readAnswer func(ctx context.Context, words, answer string, facts []string) (judgement, error)

type calibration struct {
	Answers   int      `json:"answers"`
	Agreed    int      `json:"agreed"`
	Disagreed []string `json:"disagreed,omitempty"`
	Error     string   `json:"error,omitempty"`
}
