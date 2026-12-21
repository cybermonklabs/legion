package intake

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Intake forwards the observed repository and pull request to the daemon's comparison reader.
func TestASynchronizeIdentifiesThePullRequestForTheHeadComparison(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		repo   string
		number int
		want   bool
	}{
		{name: "observed repository", repo: "cybermonklabs/legion", number: 42, want: true},
		{name: "former repository spelling", repo: "sjawhar/legion", number: 42, want: true},
		{name: "no recorded pull request", repo: "cybermonklabs/legion", number: 43},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const next = "new-head"
			fact := PullRequestSynchronized{Repo: tc.repo, Number: tc.number, HeadSHA: next, Base: "main"}
			commits := &HeadCommits{From: "head-captured", To: next}
			var reads int
			spec := ConsumerSpec{AckWait: testwait.Remaining(t),
				ReadHeadCommits: func(_ context.Context, repo string, number int, to string) (*HeadCommits, error) {
					reads++
					if repo != tc.repo || number != tc.number || to != next {
						t.Errorf("read %s#%d at %s, want %s#%d at %s", repo, number, to, tc.repo, tc.number, next)
					}
					if !tc.want {
						return nil, nil
					}
					return commits, nil
				},
			}
			got, err := readHeadCommits(t.Context(), spec, fact)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want {
				fact.Commits = commits
			}
			if got != fact || reads != 1 {
				t.Fatalf("fact after %d reads = %#v, want %#v after one read", reads, got, fact)
			}
		})
	}
}
