package record

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// cifmFacts is a close whose merged pull request #7 has the confirmed final head head.
func cifmFacts(head string) CloseFacts {
	width := len(head)
	return CloseFacts{Repo: cwRepo, Merge: Merge{Number: 7, Head: head, HeadConfirmed: true, SHA: strings.Repeat("a", width),
		Base: "main", Repo: cwRepo, MergedAt: cwEntered}}
}

// cifmVariants are ids that name the merge head only in part, or in another form: the other
// width, a digit short, a digit over, upper case.
func cifmVariants(head string) map[string]string {
	return map[string]string{
		"other width":   strings.Repeat(head[:1], 104-len(head)),
		"a digit short": head[:len(head)-1],
		"a digit over":  head + head[:1],
		"upper case":    strings.ToUpper(head),
	}
}

func TestCommitIDFormsSameCommitComparesWholeIDsOfEitherWidth(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		id := strings.Repeat("d", width)
		for _, tc := range []struct {
			a, b string
			want bool
		}{
			{id, id, true},
			{strings.Repeat("0", width), strings.Repeat("0", width), true},
			{id, strings.Repeat("d", 104-width), false},
			{id, id[:width-1], false},
			{id, id + "d", false},
			{id, strings.Repeat("e", width), false},
			{"", "", false},
		} {
			if got := sameCommit(tc.a, tc.b); got != tc.want {
				t.Errorf("sameCommit(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
			}
		}
	}
	// The record compares heads without regard to case; the 64-digit form is read as the 40-digit one is.
	if sameCommit(strings.Repeat("D", 40), strings.Repeat("d", 40)) != sameCommit(strings.Repeat("D", 64), strings.Repeat("d", 64)) {
		t.Error("sameCommit treats an upper-case 64-digit head unlike an upper-case 40-digit head")
	}
}

// A before-merge check whose own subject is the confirmed merge head is read at that subject, and
// a failure there carries the whole head; a subject of another width is not the merge head.
func TestCommitIDFormsCloseReadsTheCheckAtTheWholeMergeHead(t *testing.T) {
	t.Parallel()
	outcome := func(mergeHead, subject string) (CheckWait, bool) {
		check := cwBeforeMerge("c-forms", cwSubject(subject, 7, true, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, "r-fail"))
		return cifmFacts(mergeHead).checkAtMergeHead(check, nil)
	}
	variants := map[int]map[string]bool{}
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			head := strings.Repeat("d", width)
			got, counts := outcome(head, head)
			if !counts || got.State != CheckStateFail || got.Commit != head || got.Result != "r-fail" {
				t.Fatalf("a failing check at the %d-digit merge head = %+v, counts %t; want the failure at %s, counted", width, got, counts, head)
			}
			if got, counts := outcome(strings.Repeat("0", width), strings.Repeat("0", width)); !counts || got.Commit != strings.Repeat("0", width) {
				t.Fatalf("a failing check at the all-zero %d-digit merge head = %+v, counts %t; want it read as any other head", width, got, counts)
			}
			variants[width] = map[string]bool{}
			for name, subject := range cifmVariants(head) {
				_, counts := outcome(head, subject)
				variants[width][name] = counts
				if name != "upper case" && counts {
					t.Errorf("a subject at %s (%s) counted at the merge head %s", subject, name, head)
				}
			}
		})
	}
	for name, at40 := range variants[40] {
		if at64 := variants[64][name]; at64 != at40 {
			t.Errorf("a subject of %s counts %t at a 64-digit merge head and %t at a 40-digit one", name, at64, at40)
		}
	}
}

// cifmCheckBesideTheHead is a before-merge check whose only subject is another pull request and
// whose pull request basis names commit.
func cifmCheckBesideTheHead(width int, commit string) dispatch.CheckBlock {
	return cwCheck("c-read", dispatch.CheckBeforeMerge,
		dispatch.PassStands{Answer: dispatch.PassStandsYes, Subjects: []dispatch.PassStandsSubject{
			cwSubject(strings.Repeat("e", width), 9, true, dispatch.PassStandsYes, "", "r-other"),
		}},
		dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: commit})
}

func TestCommitIDFormsCloseAsksForAReadAtTheWholeMergeHead(t *testing.T) {
	t.Parallel()
	variants := map[int]map[string]bool{}
	for _, width := range []int{40, 64} {
		head := strings.Repeat("d", width)
		facts := cifmFacts(head)
		if !facts.ReadAtMergeHead(cifmCheckBesideTheHead(width, head)) || !facts.mergeHeadIsBasis(cifmCheckBesideTheHead(width, head), facts.Merge) {
			t.Errorf("a check whose pull request basis is the %d-digit merge head %s asks for no read at it", width, head)
		}
		variants[width] = map[string]bool{}
		for name, commit := range cifmVariants(head) {
			read := facts.ReadAtMergeHead(cifmCheckBesideTheHead(width, commit))
			variants[width][name] = read
			if name != "upper case" && read {
				t.Errorf("a basis at %s (%s) asks for a read at the merge head %s", commit, name, head)
			}
		}
	}
	for name, at40 := range variants[40] {
		if at64 := variants[64][name]; at64 != at40 {
			t.Errorf("a basis of %s asks for a read %t at a 64-digit merge head and %t at a 40-digit one", name, at64, at40)
		}
	}
}

// The diagnostic read at the merge head counts only for a basis that names the whole merge head.
func TestCommitIDFormsCloseUsesTheReadAtTheWholeMergeHead(t *testing.T) {
	t.Parallel()
	outcome := func(width int, named string) (CheckWait, bool) {
		head := strings.Repeat("d", width)
		read := cwCheck("c-read", dispatch.CheckBeforeMerge,
			dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonFail, Results: []string{"r-at-head"}, Commit: named},
			dispatch.CheckBasis{Kind: dispatch.CheckBasisNamed, Commit: named})
		atHead := cwResults(read)
		return cifmFacts(head).checkAtMergeHead(cifmCheckBesideTheHead(width, head), &atHead)
	}
	variants := map[int]map[string]bool{}
	for _, width := range []int{40, 64} {
		head := strings.Repeat("d", width)
		if got, counts := outcome(width, head); !counts || got.State != CheckStateFail || got.Commit != head || got.Result != "r-at-head" {
			t.Errorf("the read at the %d-digit merge head = %+v, counts %t; want its failure at %s, counted", width, got, counts, head)
		}
		variants[width] = map[string]bool{}
		for name, named := range cifmVariants(head) {
			_, counts := outcome(width, named)
			variants[width][name] = counts
			if name != "upper case" && counts {
				t.Errorf("a read at %s (%s) counted for the merge head %s", named, name, head)
			}
		}
	}
	for name, at40 := range variants[40] {
		if at64 := variants[64][name]; at64 != at40 {
			t.Errorf("a read at %s counts %t at a 64-digit merge head and %t at a 40-digit one", name, at64, at40)
		}
	}
}
