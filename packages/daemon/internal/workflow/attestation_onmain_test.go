package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARejectionOfATaskWhoseOwnWorkIsOnMainReturnsNothingOnAPlanThatDoesNotAttest(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its own pull request merged"
		if !merged {
			name = "its own pull request open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			if merged {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne})
			}
			reviewerRequestsChanges(t, pool, engine, "1", headOne)
			var told []string
			for _, message := range attestationMessages(t, pool, "LEGION-208") {
				if strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
					told = append(told, message.Body)
				}
			}
			got, moves := issuePhase(t, pool), backwardMoves(t, pool)
			if !merged {
				if got != phase.Implementing || moves["reviewing-implementing"] != 1 || len(told) != 0 {
					t.Fatalf("its own pull request open, after the request for changes the issue is in %s, moves back %v, told %q; "+
						"want it in implementing, one reviewing-implementing move, nothing told", got, moves, told)
				}
				return
			}
			if got != phase.Reviewing || len(moves) != 0 || len(told) != 1 ||
				!strings.Contains(told[0], "pull request at head "+headOne) || !strings.Contains(told[0], "Nothing was sent back") {
				t.Fatalf("after a request for changes to merged work: phase %s, moves back %v, told %q; "+
					"want reviewing, no moves back, and one notice of the review at head %s", got, moves, told, headOne)
			}
		})
	}
}
