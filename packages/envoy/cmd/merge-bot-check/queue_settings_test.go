package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestQueueSettingsFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"both-settings-one-write", 1, "changes both queue settings"},
		{"cutover-changes-build", 1, "the cutover's write"},
		{"cutover-changes-merge", 1, "the cutover's write"},
		{"raise-before-first-merge", 1, "before the first watched group merged"},
		{"no-reading-before", 1, "no reading whose window ends before"},
		{"no-reading-after", 1, "no reading whose window starts after"},
		{"raise-with-other-change", 1, "changes other parts of the ruleset"},
		{"worse-kept", 1, "stands at 50"},
		{"worse-reverted", 0, ""},
		{"merges-9pct-fewer", 0, ""},
		{"merges-11pct-fewer", 1, "stands at 50"},
		{"reading-99-merges", 3, "99 merges"},
		{"history-refused", 3, "HTTP 403"},
		{"no-write", 3, "no write since"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "queue-settings", tc)
		})
	}
}

func TestQueueSettingsRefusesAFromThatIsNotATime(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"", "2026-12-18", "yesterday"} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"queue-settings", "--repo", "acme/widgets", "--from", from}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "--from must be") {
			t.Fatalf("--from %q: exit=%d: %s", from, code, &stderr)
		}
	}
}
