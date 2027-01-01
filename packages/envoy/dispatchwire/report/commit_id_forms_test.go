package report

import (
	"strings"
	"testing"
)

// The launch review comparison binds and proves commit ids of either form: 40 lowercase hex digits
// in a SHA-1 repository, 64 in a SHA-256 one, never two forms in one comparison.

func TestCommitIDFormsReviewComparisonMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		head, revision, base, at string
		want                     bool
	}{
		{name: "sha1", head: strings.Repeat("a", 40), revision: strings.Repeat("a", 40), base: strings.Repeat("b", 40), at: strings.Repeat("b", 40), want: true},
		{name: "sha256", head: strings.Repeat("a", 64), revision: strings.Repeat("a", 64), base: strings.Repeat("b", 64), at: strings.Repeat("b", 64), want: true},
		{name: "head 64 against its 40-digit prefix", head: strings.Repeat("a", 64), revision: strings.Repeat("a", 40), base: strings.Repeat("b", 64), at: strings.Repeat("b", 64)},
		{name: "base 64 against its 40-digit prefix", head: strings.Repeat("a", 64), revision: strings.Repeat("a", 64), base: strings.Repeat("b", 64), at: strings.Repeat("b", 40)},
		{name: "head 64 in another case", head: strings.Repeat("A", 64), revision: strings.Repeat("a", 64), base: strings.Repeat("b", 64), at: strings.Repeat("b", 64)},
		{name: "head 65 against 64", head: strings.Repeat("a", 65), revision: strings.Repeat("a", 64), base: strings.Repeat("b", 64), at: strings.Repeat("b", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ReviewComparison{Repository: "acme/widgets", PullRequest: 7, Base: tc.base, Head: tc.head, State: ReviewComparisonProved}
			p := Placement{Repository: "Acme/Widgets", PullRequest: 7, Revision: tc.revision}
			if got := c.Matches(p, tc.at); got != tc.want {
				t.Fatalf("Matches(head %d digits %q, revision %d digits, base %d digits, asked %d digits) = %t, want %t",
					len(tc.head), tc.head, len(tc.revision), len(tc.base), len(tc.at), got, tc.want)
			}
		})
	}
}

func TestCommitIDFormsReviewComparisonProvesFull(t *testing.T) {
	t.Parallel()
	a40, b40, c40 := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	a64, b64, c64 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, tc := range []struct {
		name                  string
		base, head, mergeBase string
		want                  bool
	}{
		{name: "sha1", base: b40, head: a40, mergeBase: c40, want: true},
		{name: "sha256", base: b64, head: a64, mergeBase: c64, want: true},
		{name: "base 40 with head 64", base: b40, head: a64, mergeBase: c64},
		{name: "base 64 with head 40", base: b64, head: a40, mergeBase: c40},
		{name: "merge base 40 with head 64", base: b64, head: a64, mergeBase: c40},
		{name: "merge base 64 with head 40", base: b40, head: a40, mergeBase: c64},
		{name: "uppercase head 64", base: b64, head: strings.Repeat("A", 64), mergeBase: c64},
		{name: "uppercase merge base 64", base: b64, head: a64, mergeBase: strings.Repeat("C", 64)},
		{name: "uppercase base 40", base: strings.Repeat("B", 40), head: a40, mergeBase: c40},
		{name: "39 digits", base: strings.Repeat("b", 39), head: strings.Repeat("a", 39), mergeBase: strings.Repeat("c", 39)},
		{name: "63 digits", base: strings.Repeat("b", 63), head: strings.Repeat("a", 63), mergeBase: strings.Repeat("c", 63)},
		{name: "65 digits", base: strings.Repeat("b", 65), head: strings.Repeat("a", 65), mergeBase: strings.Repeat("c", 65)},
		{name: "zero base 64", base: strings.Repeat("0", 64), head: a64, mergeBase: c64},
		{name: "zero head 64", base: b64, head: strings.Repeat("0", 64), mergeBase: c64},
		{name: "zero merge base 64", base: b64, head: a64, mergeBase: strings.Repeat("0", 64)},
		{name: "zero merge base 40", base: b40, head: a40, mergeBase: strings.Repeat("0", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ReviewComparison{Repository: "acme/widgets", RepositoryID: 91, PullRequest: 7,
				Base: tc.base, Head: tc.head, MergeBase: tc.mergeBase, State: ReviewComparisonProved}
			if got := c.ProvesFull(); got != tc.want {
				t.Fatalf("ProvesFull(base %d digits, head %d digits, merge base %d digits) = %t, want %t",
					len(tc.base), len(tc.head), len(tc.mergeBase), got, tc.want)
			}
		})
	}
}

func TestAttestedForkRevisionAcrossRepositories(t *testing.T) {
	t.Parallel()
	const (
		headA    = "1111111111111111111111111111111111111111"
		headB    = "2222222222222222222222222222222222222222"
		joinHead = "3333333333333333333333333333333333333333"
		upstream = "upstream/widgets"
		fork     = "fork/widgets"
	)
	a := AttemptInput{Attempt: "a", Attests: true}
	b := AttemptInput{Attempt: "b", Attests: true}
	joined := []AttemptInput{a, b, {Attempt: "join"}}
	reportsAfterDelivery := func(joinRepository string) map[string]InputRevision {
		return map[string]InputRevision{
			"a":    {Head: headA, Repository: upstream, Delivered: true},
			"b":    {Head: headB, Repository: upstream, Delivered: true},
			"join": {Head: joinHead, Repository: joinRepository, Inputs: []AttemptInput{a, b}},
		}
	}
	for _, tc := range []struct {
		name          string
		inputs        []AttemptInput
		reports       map[string]InputRevision
		confirmedHead string
		wantSelection string
		wantSelected  bool
		wantCoverage  bool
	}{
		{
			name: "delivered fork", inputs: []AttemptInput{a},
			reports:       map[string]InputRevision{"a": {Head: headA, Repository: fork, Delivered: true}},
			confirmedHead: headA, wantSelection: headA, wantSelected: true, wantCoverage: true,
		},
		{
			name: "undelivered fork in another repository", inputs: []AttemptInput{a},
			reports:       map[string]InputRevision{"a": {Head: headA, Repository: fork}},
			confirmedHead: headA,
		},
		{
			name: "foreign needed input after delivery", inputs: joined, reports: reportsAfterDelivery(fork),
			confirmedHead: joinHead, wantSelection: headB, wantSelected: true,
		},
		{
			name: "same-repository join after delivery", inputs: joined, reports: reportsAfterDelivery(upstream),
			confirmedHead: joinHead, wantSelection: headB, wantSelected: true, wantCoverage: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(id string) (InputRevision, bool) {
				revision, found := tc.reports[id]
				return revision, found
			}
			if revision, ok := CoveringInputRevision(tc.inputs, upstream, lookup); revision != tc.wantSelection || ok != tc.wantSelected {
				t.Errorf("selection = %q, %t, want %q, %t", revision, ok, tc.wantSelection, tc.wantSelected)
			}
			if covers := InputRevisionCovers(tc.inputs, upstream, tc.confirmedHead, lookup); covers != tc.wantCoverage {
				t.Errorf("settlement coverage = %t, want %t", covers, tc.wantCoverage)
			}
		})
	}
}
