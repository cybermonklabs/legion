package record

import "testing"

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
