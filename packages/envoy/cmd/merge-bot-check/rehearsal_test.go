package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// The recorded cases of c-rehearsal-proof (Verification v177), written by
// testdata/rehearsal/make_cases.py. Each negative-control case must fail at its step, each
// unreadable record must read UNKNOWN, and the good rehearsal must pass.
func TestRehearsalRecordedCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  int
		wants []string
	}{
		{"good", 0, []string{"PASS: rehearsal"}},
		{"tree-differs", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-logged", 1, []string{"FAIL: tree:", "#102", "logged ERROR"}},
		{"planted-stayed", 1, []string{"FAIL: planted:", "#201 stayed"}},
		{"planted-merged", 1, []string{"FAIL: planted:", "#201 merged"}},
		{"planted-no-reason", 1, []string{"FAIL: planted:", "#201 left with no reason"}},
		{"others-not-run-again", 1, []string{"FAIL: planted:", "#202 did not run again"}},
		{"others-not-merged", 1, []string{"FAIL: planted:", "#203 did not merge"}},
		{"no-second-run", 1, []string{"FAIL: second-run:", "no second run"}},
		{"second-run-other-commit", 1, []string{"FAIL: second-run:", "another staging commit"}},
		{"second-run-recorded-after-split", 1, []string{"FAIL: second-run:", "recorded", "after the group split"}},
		{"second-run-started-after-split", 1, []string{"FAIL: second-run:", "started", "after the group split"}},
		{"second-call-too-soon", 1, []string{"FAIL: merge-405:", "less than 1 minute"}},
		{"third-call", 1, []string{"FAIL: merge-405:", "third merge call"}},
		{"silent-stayed", 1, []string{"FAIL: silent:", "#301 stayed in its group past 10 minutes"}},
		{"silent-without-upper", 1, []string{"FAIL: silent:", "without the stack layer above it, #302"}},
		{"silent-no-warn", 1, []string{"FAIL: silent:", "#301 left with no WARN line"}},
		{"silent-no-page", 1, []string{"FAIL: silent:", "no page"}},
		{"silent-others-not-merged", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"silent-others-new-staging", 1, []string{"FAIL: silent:", "#303 merged only after a new staging"}},
		{"silent-others-unanswered", 1, []string{"FAIL: silent:", "GitHub also left #303's"}},
		{"restart-merged-twice", 1, []string{"FAIL: restart:", "#103 merged twice"}},
		{"restart-other-head", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"missing-land", 1, []string{"FAIL: land:", "lacks a group that merged whole"}},
		{"missing-planted", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"missing-405", 1, []string{"FAIL: merge-405:", "lacks a merge call that GitHub refused with 405"}},
		{"missing-silent", 1, []string{"FAIL: silent:", "lacks a member that left"}},
		{"missing-restart", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"unreadable-journal", 3, []string{"UNKNOWN:", "Dispatch merge-bot/journal: HTTP 502"}},
		{"unreadable-log", 3, []string{"UNKNOWN:", "Cloud Logging entries:list: HTTP 403"}},
		{"unreadable-commit", 3, []string{"UNKNOWN: tree:", "HTTP 502"}},
		{"no-attempts-record", 3, []string{"UNKNOWN: second-run:", "t-second-run"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"rehearsal", "--from-file", filepath.Join("testdata", "rehearsal", tc.name+".json")}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if code != tc.code {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.code, text)
			}
			for _, want := range tc.wants {
				if !strings.Contains(text, want) {
					t.Errorf("output lacks %q:\n%s", want, text)
				}
			}
			if tc.code != 0 && strings.Contains(stdout.String(), "PASS") {
				t.Errorf("a case that does not pass prints PASS:\n%s", text)
			}
		})
	}
}
