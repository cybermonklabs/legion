package record

import "testing"

// A root's merge into another issue's branch does not end its task. With MergedAsOwn false,
// ownPullRequest picks a newer open pull request of the task's branch to its base. A merge
// to main stays own, with or without MergedAsOwn.
func TestAnIntoIssueMergeLeavesTheOwnPlaceToANewPullRequest(t *testing.T) {
	t.Parallel()
	rowOf := func(number int, state PullRequestState, base string, intoIssue, asOwn bool) pullRequestRow {
		return pullRequestRow{
			PullRequest: PullRequest{Issue: "LEG-7", Task: "a", Repo: "acme/widgets", Number: number, Branch: "legion/LEG-7",
				Base: base, State: state, MergedIntoIssueBase: intoIssue, MergedAsOwn: asOwn},
			held: true, ownRepo: true, taskBase: "main",
		}
	}
	for _, c := range []struct {
		name      string
		merged    pullRequestRow
		wantOwnNo int
	}{
		{"control: merged to main as the task's own", rowOf(42, PullRequestMerged, "main", false, true), 42},
		{"control: merged to main with no flag", rowOf(42, PullRequestMerged, "main", false, false), 42},
		{"probe: merged into another issue's branch", rowOf(42, PullRequestMerged, "legion/LEG-6", true, false), 43},
	} {
		rows := []pullRequestRow{c.merged, rowOf(43, PullRequestOpen, "main", false, false)}
		at := ownPullRequest(rows, "a")
		if at < 0 {
			t.Fatalf("UNKNOWN %s: no own pull request among %d rows", c.name, len(rows))
		}
		if got := rows[at].Number; got != c.wantOwnNo {
			t.Errorf("%s: task a's own pull request is #%d, want #%d", c.name, got, c.wantOwnNo)
		}
	}
}
