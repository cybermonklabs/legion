package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func commitOf(sha string, parents ...string) compareCommit {
	c := compareCommit{SHA: sha}
	for _, p := range parents {
		c.Parents = append(c.Parents, struct {
			SHA string `json:"sha"`
		}{SHA: p})
	}
	return c
}

func TestTheCommitsOfAMovedHeadAreNewWorkUnlessTheyMergeMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		since, lacking []compareCommit
		want           intake.HeadCommits
		catches        string
	}{
		{name: "a merge carrying commits from main",
			since:   []compareCommit{commitOf("m1", "m0"), commitOf("x", "h2", "m1")},
			lacking: []compareCommit{commitOf("h1", "m0"), commitOf("h2", "h1"), commitOf("x", "h2", "m1")},
			want:    intake.HeadCommits{From: "h2", To: "x"},
			catches: "a merge commit read as new work, or main's commit it brought read as new work"},
		{name: "a new commit",
			since:   []compareCommit{commitOf("c", "h2")},
			lacking: []compareCommit{commitOf("h2", "m0"), commitOf("c", "h2")},
			want:    intake.HeadCommits{From: "h2", To: "c", NewWork: true},
			catches: "a plain commit read as no new work"},
		{name: "a rebase",
			since:   []compareCommit{commitOf("r1", "m1"), commitOf("r2", "r1")},
			lacking: []compareCommit{commitOf("r1", "m1"), commitOf("r2", "r1")},
			want:    intake.HeadCommits{From: "h2", To: "r2", NewWork: true},
			catches: "a rebase's rewritten commits read as no new work"},
		{name: "a merge of another branch",
			since:   []compareCommit{commitOf("f", "m0"), commitOf("x", "h2", "f")},
			lacking: []compareCommit{commitOf("h2", "m0"), commitOf("f", "m0"), commitOf("x", "h2", "f")},
			want:    intake.HeadCommits{From: "h2", To: "x", NewWork: true},
			catches: "any merge commit read as a merge of main, whatever its other parent"},
		{name: "an octopus merge with parents on main",
			since:   []compareCommit{commitOf("m1", "m0"), commitOf("m2", "m0"), commitOf("x", "h2", "m1", "m2")},
			lacking: []compareCommit{commitOf("h2", "m0"), commitOf("x", "h2", "m1", "m2")},
			want:    intake.HeadCommits{From: "h2", To: "x", NewWork: true},
			catches: "a merge with more than two parents read as a forward merge"},
		{name: "two sequential merges of main",
			since:   []compareCommit{commitOf("m1", "m0"), commitOf("x", "h2", "m1"), commitOf("m2", "m1"), commitOf("y", "m2", "x")},
			lacking: []compareCommit{commitOf("h2", "m0"), commitOf("x", "h2", "m1"), commitOf("y", "m2", "x")},
			want:    intake.HeadCommits{From: "h2", To: "y"},
			catches: "requiring the recorded head as a direct parent of every forward merge, or assuming parent order"},
		{name: "a forward merge after a new task commit",
			since:   []compareCommit{commitOf("c", "h2"), commitOf("m1", "m0"), commitOf("x", "c", "m1")},
			lacking: []compareCommit{commitOf("h2", "m0"), commitOf("c", "h2"), commitOf("x", "c", "m1")},
			want:    intake.HeadCommits{From: "h2", To: "x", NewWork: true},
			catches: "checking only the terminal merge and ignoring earlier work on the task's side"},
		{name: "a merge of main into an earlier task head",
			since:   []compareCommit{commitOf("m1", "m0"), commitOf("x", "h1", "m1")},
			lacking: []compareCommit{commitOf("h1", "m0"), commitOf("x", "h1", "m1")},
			want:    intake.HeadCommits{From: "h2", To: "x", NewWork: true},
			catches: "a force-push to a merge that drops the old head h2 (a child of h1) read as a forward merge"},
		{name: "a forward merge already on main",
			since:   []compareCommit{commitOf("m1", "m0"), commitOf("x", "m1", "h2")},
			want:    intake.HeadCommits{From: "h2", To: "x"},
			catches: "a forward merge rejected because both parents are now on main"},
		{name: "a rollback with an empty comparison",
			want:    intake.HeadCommits{From: "h2", To: "h1", NewWork: true},
			catches: "a force-push back kept approval because GitHub listed no new commits"},
		{name: "an empty comparison at the same head",
			want:    intake.HeadCommits{From: "h2", To: "h2"},
			catches: "an unchanged head read as new work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			defaultLacks := mergeParentsOf(tc.since)
			mid := len(tc.lacking) / 2
			defaultLacks.markLacking(tc.lacking[:mid])
			defaultLacks.markLacking(tc.lacking[mid:])
			if got := headCommitsOf(tc.want.From, tc.want.To, tc.since, defaultLacks); got != tc.want {
				t.Fatalf("headCommitsOf = %+v, want %+v\nthis case catches: %s", got, tc.want, tc.catches)
			}
		})
	}
}
