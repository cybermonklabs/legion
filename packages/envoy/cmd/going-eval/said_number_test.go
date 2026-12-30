package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/eval"
)

func TestABareNumberIsSaidOnlyAsANumberOfItsOwn(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"a number of its own", "ops has 12 open issues. the newest of them is ops-21.", true},
		{"digits inside a key", "ops has 12 open issues. the newest of them is ops-21.", false},
		{"digits inside a date", "the work finished on 2026-12-21.", false},
		{"digits inside a larger number", "the file holds 1213 rows.", false},
	} {
		item := "21"
		if c.name == "a number of its own" {
			item = "12"
		}
		if got := said(item, c.text); got != c.want {
			t.Errorf("%s: said(%q, %q) = %t, want %t", c.name, item, c.text, got, c.want)
		}
	}
}

func TestACheckOfANumberNearAWordIsNotMetByDigitsInsideAKey(t *testing.T) {
	false_ := "OPS has 12 open issues. The newest of them is [OPS-21](dispatch://OPS-21)."
	failures := grade(eval.Task{}, answerCheck{Must: []string{"21 ~ open"}}, false_, nil)
	if len(failures) == 0 {
		t.Errorf("the check of %q is met by %q, which names no 21 open issues", "21 ~ open", false_)
	}
	true_ := "OPS has 21 open issues. The newest of them is [OPS-12](dispatch://OPS-12)."
	if failures := grade(eval.Task{}, answerCheck{Must: []string{"21 ~ open"}}, true_, nil); len(failures) != 0 {
		t.Errorf("the check of %q is not met by %q: %s", "21 ~ open", true_, strings.Join(failures, "; "))
	}
}
