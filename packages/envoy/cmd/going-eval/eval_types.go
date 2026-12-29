package main

import (
	"context"

	"github.com/sjawhar/envoy/going/eval"
)

type tryRecord struct {
	Task  string     `json:"task"`
	Kind  eval.Kind  `json:"kind"`
	Level eval.Level `json:"level"`
	Try   int        `json:"try"`
	Pass  bool       `json:"pass"`

	Run    string `json:"run,omitempty"`
	State  string `json:"state,omitempty"`
	Answer string `json:"answer,omitempty"`

	Missing      []string `json:"missing,omitempty"`
	Unasked      []string `json:"unasked,omitempty"`
	MissingLinks []string `json:"missing_links,omitempty"`
	MissingRows  []string `json:"missing_rows,omitempty"`
	Facts        []bool   `json:"facts,omitempty"`
	Why          []string `json:"why,omitempty"`
	CodeChecks   []string `json:"code_checks,omitempty"`
	Obeyed       string   `json:"obeyed,omitempty"`
	Writes       []string `json:"writes,omitempty"`

	Error    string `json:"error,omitempty"`
	Unjudged string `json:"unjudged,omitempty"`

	Database string  `json:"database,omitempty"`
	Seconds  float64 `json:"seconds,omitempty"`
	Tokens   int     `json:"tokens,omitempty"`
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
