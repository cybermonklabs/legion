package main

import (
	"testing"
)

func TestGoalFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"week-pass", 0, ""},
		{"median-31", 1, "median"},
		{"cancelled-20", 1, "cancelled"},
		{"earlier-ready-head", 1, "median"},
		{"new-failure", 1, "//tests:new"},
		{"known-failure", 0, ""},
		{"known-target-other-key", 1, "//tests:new"},
		{"incomplete-record", 3, "record"},
		{"failed-target-no-key", 3, "key"},
		{"added-then-fixed", 1, "landed-c"},
		{"runs-ci-evidence", 0, ""},
		{"evidence-unreadable", 3, "evidence"},
		{"before-records", 3, "created"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "goal", tc)
		})
	}
}
