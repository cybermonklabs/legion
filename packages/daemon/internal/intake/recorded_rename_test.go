package intake

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A repository can be transferred while a pull request is open. The synchronize must compare
// the new head against the head recorded under the configured former name.
func TestASynchronizeReadsTheHeadUnderTheOtherNameOfARename(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	recordPullRequest(t, pool, "LEGION-208", 42)
	renamed := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		repo    string
		number  int
		want    bool
	}{
		{name: "current name with the rename configured", renames: renamed, repo: "cybermonklabs/legion", number: 42, want: true},
		{name: "former name with the rename configured", renames: renamed, repo: "sjawhar/legion", number: 42, want: true},
		{name: "recorded name without a rename", repo: "sjawhar/legion", number: 42, want: true},
		{name: "current name without a rename", repo: "cybermonklabs/legion", number: 42},
		{name: "unrecorded number with the rename configured", renames: renamed, repo: "cybermonklabs/legion", number: 43},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const next = "new-head"
			fact := PullRequestSynchronized{Repo: tc.repo, Number: tc.number, HeadSHA: next, Base: "main"}
			commits := &HeadCommits{From: "head-captured", To: next}
			var reads int
			spec := ConsumerSpec{AckWait: testwait.Remaining(t), Renames: tc.renames,
				ReadHeadCommits: func(_ context.Context, repo, from, to, base string) (*HeadCommits, error) {
					reads++
					if repo != tc.repo || from != "head-captured" || to != next || base != "main" {
						t.Errorf("read commits of %s from %s to %s on %s, want %s from head-captured to %s on main", repo, from, to, base, tc.repo, next)
					}
					return commits, nil
				},
			}
			got, err := readHeadCommits(t.Context(), spec, pool, fact)
			if err != nil {
				t.Fatal(err)
			}
			wantReads := 0
			if tc.want {
				wantReads = 1
				fact.Commits = commits
			}
			if got != fact || reads != wantReads {
				t.Fatalf("fact after %d reads = %#v, want %#v after %d reads", reads, got, fact, wantReads)
			}
		})
	}
}
