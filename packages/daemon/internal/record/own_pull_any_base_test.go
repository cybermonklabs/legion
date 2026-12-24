package record

import "testing"

// A merge onto any base keeps its place as the task's own pull request against a pull request of
// its branch that stands open onto that same base (followsMerge), whatever branch that base is.
// #42 merged with no PullRequest.MergedAsOwn flag and #41, of the same branch, stands open: onto the
// base #42 merged into, #41 follows that merge and #42 stays own, into main and into another
// issue's branch alike. The control is #41 open onto main beside #42 merged into another issue's
// branch: it follows no merge, and the ranking picks it for its base, the task's base.
func TestAMergeOntoAnyBaseKeepsItsPlaceAgainstAPullRequestOpenOntoThatBase(t *testing.T) {
	t.Parallel()
	rowOf := func(number int, state PullRequestState, base string) pullRequestRow {
		return pullRequestRow{
			PullRequest: PullRequest{Issue: "LEG-7", Task: "a", Repo: "acme/widgets", Number: number, Branch: "legion/LEG-7",
				Base: base, State: state},
			held: true, ownRepo: true, taskBase: "main",
		}
	}
	for _, c := range []struct {
		name, mergedBase, openBase string
		wantOwnNo                  int
	}{
		{"merged into main, open onto main", "main", "main", 42},
		{"merged into another issue's branch, open onto it", "legion/LEG-6", "legion/LEG-6", 42},
		{"control: merged into another issue's branch, open onto main", "legion/LEG-6", "main", 41},
	} {
		rows := []pullRequestRow{rowOf(41, PullRequestOpen, c.openBase), rowOf(42, PullRequestMerged, c.mergedBase)}
		at := ownPullRequest(rows, "a")
		if at < 0 {
			t.Fatalf("UNKNOWN %s: no own pull request among %d rows", c.name, len(rows))
		}
		if got := rows[at].Number; got != c.wantOwnNo {
			t.Errorf("%s: task a's own pull request is #%d, want #%d", c.name, got, c.wantOwnNo)
		}
	}
}
