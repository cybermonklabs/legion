package model

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestIssueEventsKeepEqualDependencySpellings(t *testing.T) {
	t.Parallel()
	for _, issue := range []Issue{
		{},
		{BlockedBy: []string{"CORE-2"}},
	} {
		payload := NewIssueEventPayload(issue, ReferenceChanges{})
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		var needs, blockedBy []string
		if err := json.Unmarshal(fields["needs"], &needs); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(fields["blocked_by"], &blockedBy); err != nil {
			t.Fatal(err)
		}
		if needs == nil || blockedBy == nil || !slices.Equal(needs, blockedBy) {
			t.Fatalf("dependency spellings differ or are null: %s", encoded)
		}
		want := issue.BlockedBy
		if !slices.Equal(needs, want) {
			t.Fatalf("needs = %v, want %v", needs, want)
		}
	}
}

func TestIssueDependencyCopiesFollowStoredBlockedBy(t *testing.T) {
	t.Parallel()
	for _, stored := range [][]string{nil, {}, {"CORE-2"}} {
		blockedBy, needs := stored, []string{"IGNORED-1"}
		NormalizeIssueDependencies(&blockedBy, &needs)
		if blockedBy == nil || needs == nil || !slices.Equal(blockedBy, stored) || !slices.Equal(needs, stored) {
			t.Fatalf("stored %v: blocked_by %v, needs %v", stored, blockedBy, needs)
		}
	}
}
