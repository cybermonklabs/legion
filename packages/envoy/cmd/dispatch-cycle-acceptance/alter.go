package main

import "errors"

// fileCopies is the list alter writes beside the copies it makes.
const fileCopies = "copies.json"

// What the evaluation of a copy must answer.
const (
	expectFail = "fail"
	expectPass = "pass"
)

// Copy is one copy alter made: its directory's name, what its evaluation must answer, for an
// altered copy the rule it must fail on, what the copy changes and the files it changes.
type Copy struct {
	Name   string   `json:"name"`
	Expect string   `json:"expect"`
	Rule   string   `json:"rule,omitempty"`
	What   string   `json:"what"`
	Files  []string `json:"files"`
}

// Copies is the list of copies alter made.
type Copies struct {
	Copies []Copy `json:"copies"`
}

func alter(from, into string) error { return errors.New("not built") }
