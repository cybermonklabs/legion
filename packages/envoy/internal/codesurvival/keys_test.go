package codesurvival

import (
	"slices"
	"testing"
)

func TestIssueKeysReadTheTitleThenTheBodyEachKeyOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, title, body string
		want              []string
	}{
		{"a key in the title and the body is kept once, where the title holds it",
			"EXAMPLE-2: keep the rows (EXAMPLE-1)", "Part of EXAMPLE-1 and SAMPLE-7.\nSee EXAMPLE-2.",
			[]string{"EXAMPLE-2", "EXAMPLE-1", "SAMPLE-7"}},
		{"the title's keys come before the body's", "Fix SAMPLE-7", "EXAMPLE-1 first",
			[]string{"SAMPLE-7", "EXAMPLE-1"}},
		{"a reference names its issue's key", "", "See dispatch://EXAMPLE-3/spec.",
			[]string{"EXAMPLE-3"}},
		{"a lowercase or mixed-case key is no key", "example-1 and Example-2", "x-1, eXAMPLE-3",
			[]string{}},
		{"a key needs two to ten letters or digits, the first a letter, and a number with no leading zero",
			"A-1 ABCDEFGHIJK-2 9AB-3 EXAMPLE-0 EXAMPLE-01", "AB-1 ABCDEFGHIJ-2 E2E-3",
			[]string{"AB-1", "ABCDEFGHIJ-2", "E2E-3"}},
		{"a key runs to a word boundary", "EXAMPLE-12abc XEXAMPLE-4_", "(EXAMPLE-5)",
			[]string{"EXAMPLE-5"}},
		{"no text holds no key", "", "", []string{}},
	} {
		got := IssueKeys(row.title, row.body)
		if got == nil || !slices.Equal(got, row.want) {
			t.Errorf("%s: IssueKeys(%q, %q) = %#v, want %#v", row.name, row.title, row.body, got, row.want)
		}
	}
}

func TestTrailerKeysReadTheDispatchTrailerLinesOfTheBody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		want       []string
	}{
		{"each key once, in the order the lines name them",
			"Keeps the rows.\n\nDispatch: EXAMPLE-1\nDispatch: SAMPLE-2, EXAMPLE-1\n",
			[]string{"EXAMPLE-1", "SAMPLE-2"}},
		{"a trailer in any case and any indentation", "  dispatch:\tEXAMPLE-1\n\tDISPATCH: EXAMPLE-2\nDiSpAtCh: EXAMPLE-3",
			[]string{"EXAMPLE-1", "EXAMPLE-2", "EXAMPLE-3"}},
		{"the colon needs a space or a tab after it", "Dispatch:EXAMPLE-1\nDispatch: EXAMPLE-2",
			[]string{"EXAMPLE-2"}},
		{"a reference is no trailer", "dispatch://EXAMPLE-1/spec\nDispatch: EXAMPLE-2",
			[]string{"EXAMPLE-2"}},
		{"a trailer starts its line", "Mentions EXAMPLE-1 in prose. Dispatch: EXAMPLE-2\nDispatch: EXAMPLE-3",
			[]string{"EXAMPLE-3"}},
		{"a line ending in a carriage return", "Dispatch: EXAMPLE-1\r\nDispatch: EXAMPLE-2\r\n",
			[]string{"EXAMPLE-1", "EXAMPLE-2"}},
		{"a lowercase key on a trailer is no key", "Dispatch: example-1", []string{}},
		{"keys outside a trailer line are not the trailer's", "Part of EXAMPLE-1.", []string{}},
		{"no body holds no key", "", []string{}},
	} {
		got := TrailerKeys(row.body)
		if got == nil || !slices.Equal(got, row.want) {
			t.Errorf("%s: TrailerKeys(%q) = %#v, want %#v", row.name, row.body, got, row.want)
		}
	}
}
