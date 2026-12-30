//go:build testhooks

package apitest

import (
	"slices"
	"testing"
)

const AfterMergeChecks = ":::check{#k5 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k6 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

const (
	AfterMergeM  = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	AfterMergeC0 = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	AfterMergeC1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
)

func WantStands(t *testing.T, what string, stands AfterMergeStands, answer, reason string, results []string, commit string) {
	t.Helper()
	if stands.Answer != answer || stands.Reason != reason || !slices.Equal(stands.Results, results) || stands.Commit != commit {
		t.Fatalf("%s: the check answers %+v, want %s (reason %q) with the results %v at the commit %q",
			what, stands, answer, reason, results, commit)
	}
}

func WantBases(t *testing.T, what string, check AfterMergeCheck, want ...AfterMergeBasis) {
	t.Helper()
	if check.ComparedNothing != "" || !slices.Equal(check.ComparedWith, want) {
		t.Fatalf("%s: the check compares with %+v (compared_nothing %q), want %+v", what, check.ComparedWith, check.ComparedNothing, want)
	}
}

func BranchBasis(branch, merge string) AfterMergeBasis {
	return AfterMergeBasis{Kind: "branch", Branch: branch, MergeCommit: merge}
}
