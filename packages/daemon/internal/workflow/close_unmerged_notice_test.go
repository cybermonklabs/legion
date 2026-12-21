package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnUnprovedTaskHeadNotifiesEvenThoughChecksAreUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull record.PullRequestState
		want int
	}{
		{"open head", record.PullRequestOpen, 1},
		{"no own pull request", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := staleTesterCloseRig(t, tc.pull)
			for i, id := range []string{"failed read", "repeated failed read"} {
				mustTake(t, id, r.apply(id, intake.CloseChecksRead{Issue: closeTaskIssue, Generation: closeTaskGen,
					ReadAt: r.clock.now.Add(time.Duration(i+1) * time.Second), Failure: "Dispatch answered 503"}))
				issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
			}
			n := noticesOfKind(t, r.pool, closeTaskIssue, "close-unmerged-task-head")
			if len(n) != tc.want {
				t.Fatalf("unproved-head notices after two unread checks = %+v, want %d", n, tc.want)
			}
			if tc.want != 0 && (n[0].Role != claim.RoleArchitect || !strings.Contains(n[0].Reason, "#44") ||
				!strings.Contains(n[0].Reason, closeTaskHead)) {
				t.Fatalf("notice = %+v, want the architect told that #44 at %s holds the close", n[0], closeTaskHead)
			}
		})
	}
}

func TestAnUnprovedTaskHeadNoticeKeepsEachPartOfItsIdentity(t *testing.T) {
	t.Parallel()
	r := staleTesterCloseRig(t, "")
	issue := issueRecord(t, r.pool, closeTaskIssue)
	base := record.CloseTaskHead{Task: "t", Repo: closeTaskRepo, Number: 44, Head: closeTaskHead, DefaultBranch: "main"}
	for _, tc := range []struct {
		generation uint64
		heads      []record.CloseTaskHead
		want       int
	}{
		{issue.Generation, []record.CloseTaskHead{base, base}, 1},
		{issue.Generation, []record.CloseTaskHead{{Task: "t", Repo: closeTaskRepo, Number: 45, Head: closeTaskHead, DefaultBranch: "main"}}, 2},
		{issue.Generation, []record.CloseTaskHead{{Task: "u", Repo: closeTaskRepo, Number: 44, Head: closeTaskHead, DefaultBranch: "main"}}, 3},
		{issue.Generation, []record.CloseTaskHead{{Task: "t", Repo: closeTaskRepo, Number: 44, Head: "new-t", DefaultBranch: "main"}}, 4},
		{issue.Generation, []record.CloseTaskHead{{Task: "t", Repo: "sjawhar/peer", Number: 44, Head: closeTaskHead, DefaultBranch: "main"}}, 5},
		{issue.Generation + 1, []record.CloseTaskHead{base, base}, 6},
	} {
		issue.Generation = tc.generation
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			return r.engine.tellUnmergedTaskHeads(t.Context(), tx, *issue, tc.heads, nil, nil)
		})
		if n := noticesOfKind(t, r.pool, closeTaskIssue, "close-unmerged-task-head"); len(n) != tc.want {
			t.Fatalf("notice count for generation %d and %+v = %d, want %d", tc.generation, tc.heads, len(n), tc.want)
		}
	}
}
