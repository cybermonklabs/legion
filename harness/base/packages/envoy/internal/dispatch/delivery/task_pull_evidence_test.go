package delivery

import (
	"testing"
)

func TestTaskPullAttributionUsesEitherCapturedCommitSource(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 1)
	for _, tc := range []struct {
		name     string
		messages []string
		keys     *commitKeys
		want     bool
	}{
		{name: "raw messages", messages: []string{"Fix the work\n\nDispatch: " + issue}, want: true},
		{name: "cached keys", keys: &commitKeys{trailerKeys: []string{issue}}, want: true},
		{name: "unread commits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := withTestFactIDs(attributionFacts{
				Repo: "acme/gadgets", URL: "https://github.com/acme/gadgets/pull/61", HeadRef: "topic",
				Title: "A pull request", Body: "Follow the work in " + issue + ".",
				CommitMessages: tc.messages, commits: tc.keys,
				pull: PullRequestKey{Repo: "acme/gadgets", Number: 61},
			})
			head := PullRequestHead{attributionCheck: &headAttributionCheck{
				attributor: &Attributor{}, facts: facts, headRepo: facts.Repo,
			}}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			stands, err := TaskPullAttributedTo(ctx, tx, head, issue)
			if err != nil || stands != tc.want {
				t.Fatalf("the captured attribution stands = %t, err = %v, want %t", stands, err, tc.want)
			}
		})
	}
}
