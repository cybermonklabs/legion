package workflow

import (
	"slices"
	"testing"
)

func TestApprovedDesignVersionsPreserveExactHistory(t *testing.T) {
	t.Parallel()
	v2 := DesignReview{Version: 2, Ask: "both-2", Approved: true}
	v4 := DesignReview{Version: 4, Ask: "spec-4", Approved: true}
	history := []DesignReview{{Version: 3}, v4, {Version: 3, Approved: true}, v2}
	for _, row := range []struct {
		name string
		pin  int
		want []DesignReview
	}{
		{"missing pin does not use nearest version", 5, nil},
		{"new verdict refuses the same version", 3, nil},
		{"newer verdict leaves an earlier approval", 2, []DesignReview{v2}},
		{"unpinned picks the newest approved version", 0, []DesignReview{v4, v2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ApprovedDesignVersions(history, row.pin, ""); !slices.Equal(got, row.want) {
				t.Fatalf("approval candidates for version %d = %+v, want %+v", row.pin, got, row.want)
			}
		})
	}
}

func TestApprovedDesignVersionsPrioritizeVerificationFromTheSameRequest(t *testing.T) {
	t.Parallel()
	paired := DesignReview{Version: 7, Ask: "both-2", Approved: true}
	independent := DesignReview{Version: 9, Ask: "only-verification", Approved: true}
	history := []DesignReview{independent, paired, {Version: 6, Ask: "both-2", Approved: true}}
	want := []DesignReview{paired, {Version: 6, Ask: "both-2", Approved: true}, independent}
	if got := ApprovedDesignVersions(history, 0, "both-2"); !slices.Equal(got, want) {
		t.Fatalf("verification candidates = %+v, want %+v", got, want)
	}
}

func TestApprovedDesignVersionsKeepTheRecordedCarryRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		carryAsk     string
		sourcePerson string
		want         string
	}{
		{"uses the original approval request", "", "alice", "both"},
		{"does not borrow a different person's request", "", "bob", ""},
		{"keeps a request already named by the carry", "new-request", "alice", "new-request"},
	} {
		t.Run(row.name, func(t *testing.T) {
			history := []DesignReview{
				{Version: 3, Ask: row.carryAsk, Approved: true, Reviewer: "alice", CarriesVersion: 2},
				{Version: 2, Ask: "both", Approved: true, Reviewer: row.sourcePerson},
			}
			got := ApprovedDesignVersions(history, 3, "")
			if len(got) != 1 || got[0].Version != 3 || got[0].Ask != row.want {
				t.Fatalf("approved v3 = %+v, want v3 with request %q", got, row.want)
			}
		})
	}
}

func TestVerificationCoversOnlyTheCitedScope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		targets []VerificationTarget
		pair    bool
		want    bool
	}{
		{"approved whole verification", nil, false, true},
		{"another issue's requirement", []VerificationTarget{{Block: "r1"}}, false, false},
		{"unrelated requirement", []VerificationTarget{{Block: "r2", Matches: true}}, false, false},
		{"another version", []VerificationTarget{{Block: "r1", Matches: true, Version: 2}}, false, false},
		{"independent verification", []VerificationTarget{{Block: "r1", Matches: true}}, false, true},
		{"another pair does not transfer unpinned verification", []VerificationTarget{{Block: "r1", Matches: true}}, true, false},
		{"explicit coverage of the cited version", []VerificationTarget{{Block: "r1", Matches: true, Version: 3}}, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := VerificationCovers([]string{"r1"}, 3, row.pair, slices.Values(row.targets)); got != row.want {
				t.Fatalf("scope coverage = %t, want %t", got, row.want)
			}
		})
	}
}
