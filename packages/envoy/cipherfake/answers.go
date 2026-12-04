// Package cipherfake holds the in-process fake secrets broker used by the
// Dispatch test harness. Every answer it writes is declared in fakeAnswers and
// held to testdata/answer-inventory.tsv by TestEveryAnswerOfTheFakeHasARow.
package cipherfake

// Answer describes one distinct HTTP answer shape written by the fake broker.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

var fakeAnswers = []Answer{}
