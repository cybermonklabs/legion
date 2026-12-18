package queue

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Successful checks and comments cannot change readiness: an approval stands unless the same
// reviewer takes it back or a required check fails. Facts of an already merged pull cannot
// change the window either. A held pull waits for a fact that can change its verdict.
func TestTheWindowWakesAtFactsThatCanChangeReadiness(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, check, review, next string
	}{
		{name: "a successful check changes no verdict", check: "success", next: "10:30:00"},
		{name: "a failed check takes readiness back", check: "failure", next: "10:10:00"},
		{name: "a comment changes no approval", review: "commented", next: "10:30:00"},
		{name: "a dismissal takes approval back", review: "dismissed", next: "10:10:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := windowRecord(t, []pull{
				{number: 1, rank: 0, head: "a1", approved: "09:00"}, {number: 2, rank: 1, head: "b2"},
				{number: 3, rank: 2, head: "c3"},
			})
			record.PullRequests[2].Heads = append(record.PullRequests[2].Heads,
				window.PRHead{SHA: "c4", At: at(t, "10:01"), PathSet: -1})
			first := &record.PullRequests[0]
			first.Heads = append(first.Heads, window.PRHead{SHA: "a2", At: at(t, "10:30"), PathSet: -1})
			if row.check != "" {
				first.Checks = append(first.Checks, window.CheckRun{HeadSHA: "a1", Ended: at(t, "10:10"), Conclusion: row.check})
			}
			if row.review != "" {
				first.Reviews = append(first.Reviews, window.Review{Head: "a1", At: at(t, "10:10"), Actor: first.Reviews[0].Actor, State: row.review})
			}
			github, err := newGitHub(sim.Params{})
			if err != nil {
				t.Fatal(err)
			}
			step := (&WindowRule{queue: github}).Step(sim.Queue{
				Repo: "acme/repo-1", Waiting: []sim.QueueEntry{{PullRequest: 2, Issue: "ACME-2"}}, Record: record,
				Pulls: func() []sim.QueuePull {
					return []sim.QueuePull{
						{Number: 1, Head: "a1", Rank: 0}, {Number: 2, Head: "b2", Rank: 1},
						{Number: 3, Head: "c3", Rank: 2, Merged: true},
					}
				},
				Conflicts: conflicts{{2, 1}: true},
			}, at(t, "10:00"))
			if len(step.Enters) != 0 || clock(step.Next) != row.next {
				t.Errorf("the window allows %v and next reads at %s; want #2 held until %s", step.Enters, clock(step.Next), row.next)
			}
		})
	}
}
