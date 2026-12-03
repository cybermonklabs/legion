package main

import (
	"slices"
	"testing"
)

func TestTheReleasePassesAreTheMustCompletePassesOfTheBootInventory(t *testing.T) {
	t.Parallel()
	want := []string{
		"document-search-fill",
		"session-titles-fill",
		"decisions-phase-1",
		"parent-status-fix",
		"project-owners",
		"dashboard-assets",
	}
	got := make([]string, len(releasePasses))
	for i, pass := range releasePasses {
		got[i] = pass.Name
		if pass.DoneCheck == "" || pass.Run == nil {
			t.Errorf("release pass %q lacks a done check or a runner", pass.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("release pass names = %q, want %q in that order", got, want)
	}
}
