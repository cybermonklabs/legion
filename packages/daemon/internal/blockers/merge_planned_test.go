package blockers

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A blocker's wait ends when all of its planned merges are on its default branch (the owner's
// answer of 2026-12-19, dispatch://INFRA-3570/ask/745e01da-2430-4169-918f-be2425deaf0c): for each
// branch of its plan's merging tasks (record.BlockerMerge.Planned), a pull request in the blocker's
// own repository, compared without case, from that branch of that repository, merged into the
// default branch since the blocker was last reopened, with no pull request from that branch there
// open since. A pull request from a branch no planned merge works on, from the planned branch's
// name in another repository, or from a fork's branch of that name, holds nothing and ends
// nothing; an open one in the blocker's repository whose branch or head repository nothing read
// may be a planned one, and holds the wait. A planned merge whose repository the read did not name
// has no pull request, and holds the wait. A blocker whose plan is not known counts as one planned
// merge, from any branch in any repository, with no pull request of it open.
func TestABlockersWaitEndsWhenEveryPlannedMergeIsOnTheDefaultBranch(t *testing.T) {
	from := func(branch string, number int) record.BlockerPullRequest {
		pull := mergedPull(number)
		pull.Branch, pull.HeadRepo = branch, pull.Repo
		return pull
	}
	open := func(branch string, number int) record.BlockerPullRequest {
		return record.BlockerPullRequest{Repo: "other/repo", Number: number, State: record.PullRequestOpen, Branch: branch, HeadRepo: "other/repo"}
	}
	in := func(repo string, pull record.BlockerPullRequest) record.BlockerPullRequest {
		pull.Repo, pull.HeadRepo = repo, repo
		return pull
	}
	headIn := func(repo string, pull record.BlockerPullRequest) record.BlockerPullRequest {
		pull.HeadRepo = repo
		return pull
	}
	plannedIn := func(repo string, branches []string, pulls ...record.BlockerPullRequest) *record.BlockerMerge {
		merge := readMerge(pulls...)
		for _, branch := range branches {
			merge.Planned = append(merge.Planned, record.PlannedMerge{Repo: repo, Branch: branch})
		}
		return merge
	}
	planned := func(branches []string, pulls ...record.BlockerPullRequest) *record.BlockerMerge {
		return plannedIn("other/repo", branches, pulls...)
	}
	// renamed is the blocker other/old-repo's planned merge of legion/OTHER-9, whose read names the
	// other name a configured rename pairs it with as partner ("" for none: no rename configured).
	renamed := func(partner string, pulls ...record.BlockerPullRequest) *record.BlockerMerge {
		merge := plannedIn("other/old-repo", []string{"legion/OTHER-9"}, pulls...)
		merge.Planned[0].Partner = partner
		return merge
	}
	two := []string{"legion/OTHER-9", "legion/OTHER-9.b"}
	intoAnother := from("legion/OTHER-9", 3)
	intoAnother.Base = "release"
	beforeReopen := planned([]string{"legion/OTHER-9"}, from("legion/OTHER-9", 3))
	beforeReopen.ReopenedAt = mergedAt.Add(time.Minute)
	baseUnread := from("legion/OTHER-9", 3)
	baseUnread.Base = ""
	for _, tc := range []struct {
		name  string
		merge *record.BlockerMerge
		ends  bool
	}{
		{"the first of two planned merges", planned(two, from("legion/OTHER-9", 3)), false},
		{"a merge in the other name of the blocker's renamed repository", renamed("other/repo", from("legion/OTHER-9", 3)), true},
		{"a merge addressed by the blocker's name from a head GitHub names by the other", renamed("other/repo",
			headIn("other/repo", in("other/old-repo", from("legion/OTHER-9", 3)))), true},
		{"control: a merge in another name with no rename configured", renamed("", from("legion/OTHER-9", 3)), false},
		{"a fork's merge into the renamed repository", renamed("other/repo", headIn("someone/repo", from("legion/OTHER-9", 3))), false},
		{"both planned merges", planned(two, from("legion/OTHER-9", 3), from("legion/OTHER-9.b", 4)), true},
		{"a planned branch with a newer open pull request after its merge", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), open("legion/OTHER-9", 5)), false},
		{"control: an open pull request from a branch no planned merge works on", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), open("docs-follow-up", 6)), true},
		{"an open pull request whose branch nothing read", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), open("", 6)), false},
		{"a merge from the planned branch's name in another repository", planned([]string{"legion/OTHER-9"},
			in("another/repo", from("legion/OTHER-9", 3))), false},
		{"control: a merge from the planned branch in the blocker's repository spelt in another case", planned([]string{"legion/OTHER-9"},
			in("Other/Repo", from("legion/OTHER-9", 3))), true},
		{"an open pull request from the planned branch's name in another repository", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), in("another/repo", open("legion/OTHER-9", 5))), true},
		{"an open pull request whose branch nothing read in another repository", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), in("another/repo", open("", 6))), true},
		{"a merge from a fork's branch of the planned name into the blocker's repository", planned([]string{"legion/OTHER-9"},
			headIn("someone/repo", from("legion/OTHER-9", 3))), false},
		{"an open pull request from a fork's branch of the planned name beside the planned merge", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), headIn("someone/repo", open("legion/OTHER-9", 5))), true},
		{"a merge from the planned branch whose head repository nothing read", planned([]string{"legion/OTHER-9"},
			headIn("", from("legion/OTHER-9", 3))), false},
		{"an open pull request from the planned branch whose head repository nothing read", planned([]string{"legion/OTHER-9"},
			from("legion/OTHER-9", 3), headIn("", open("legion/OTHER-9", 5))), false},
		{"a planned merge whose repository the read did not name", plannedIn("", []string{"legion/OTHER-9"}, from("legion/OTHER-9", 3)), false},
		{"a planned task with no branch yet", planned([]string{"legion/OTHER-9", ""}, from("legion/OTHER-9", 3)), false},
		{"a merge from a branch no planned merge works on", planned([]string{"legion/OTHER-9.b"}, from("legion/OTHER-9", 3)), false},
		{"a planned merge into another branch", planned([]string{"legion/OTHER-9"}, intoAnother), false},
		{"a planned merge before the last reopen", beforeReopen, false},
		{"a planned merge whose base is unread", planned([]string{"legion/OTHER-9"}, baseUnread), false},
		{"no plan known: one merge", readMerge(from("", 3)), true},
		{"no plan known: one merge in any repository", readMerge(in("another/repo", from("", 3))), true},
		{"no plan known: one merge beside an open pull request", readMerge(from("", 3), open("docs-follow-up", 6)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := workMerged(tc.merge); got != tc.ends {
				t.Fatalf("workMerged(%+v) = %t, want %t", *tc.merge, got, tc.ends)
			}
		})
	}
}
