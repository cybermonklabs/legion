package daemon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestAQuietTreeNoticeReachesTheRootsArchitectAndNotTheController publishes the notice of a stopped tree on its
// root architect's topic, beside the architect's goal check, and nothing on the registered controller's topic: a
// controller's only automatic messages are its feeds.
func TestAQuietTreeNoticeReachesTheRootsArchitectAndNotTheController(t *testing.T) {
	t.Parallel()
	rig := newGoalTimerRig(t, "", false)
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
	rig.seedStarted(goalRootA)
	due := rig.clock.Now().Add(goalHour)
	rig.mustOpen(goalRootA, due)
	rig.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set moved_at = $2 where key = $1", goalRootA, rig.clock.Now().Add(-7*time.Hour))
		return err
	})
	rig.apply(intake.ControllerTick{})
	rig.advance(goalHour)
	rig.drain()
	rig.wantPublications("the original goal timer", goalRootA, due)
	topic := architectTopic(t, goalRootA)
	stalled := rig.publisher.stalled()
	if len(stalled) != 1 || stalled[0].topic != topic || stalled[0].notice.Role != claim.RoleArchitect ||
		!strings.HasPrefix(stalled[0].notice.Reason, goalRootA+" has stopped.") {
		t.Fatalf("quiet-tree notices published %+v, want one on %s naming %s", stalled, topic, goalRootA)
	}

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	rig.runner.notices = notify.New(server.URL, "")
	if drained, _ := rig.runner.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}); !drained {
		t.Fatal("the controller notice queue did not drain")
	}
	if published := listener.publishes(); len(published) != 0 {
		t.Fatalf("the controller's role topic took %+v, want nothing: a stopped tree is its root architect's to hear of", published)
	}
	t.Logf("the quiet-tree notice reached %s and the controller's topic took nothing", topic)
}

// TestAQuietTreeNoticeWithManyPullRequestsReachesTheRootsArchitect tells the root's architect of a stopped tree
// whose pull requests overrun the notice's reason, with no controller registered: the reason keeps the root, the
// architect's instructions and a count of the details it leaves out, and the publish stays within the budget.
func TestAQuietTreeNoticeWithManyPullRequestsReachesTheRootsArchitect(t *testing.T) {
	t.Parallel()
	const publishBudget = 18 << 10
	rig := newGoalTimerRig(t, "", false)
	rig.seedStarted(goalRootA)
	repo := "acme/" + strings.Repeat("w", 95)
	rig.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with seeded as (
			insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
				failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state)
			select $1, $2, n, 'review/' || n, 'head', now(), '[]', 0, 0, '[]', 1, '', '', 'closed'
			from generate_series(1000, 1143) as pr(n)
			returning issue, repo, number
		)
		insert into pull_request_links (issue, repo, number) select issue, repo, number from seeded`, goalRootA, repo)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "update issues set moved_at = $2 where key = $1", goalRootA, rig.clock.Now().Add(-7*time.Hour))
		return err
	})
	rig.apply(intake.ControllerTick{})
	rig.advance(goalHour)
	rig.drain()

	topic := architectTopic(t, goalRootA)
	stalled := rig.publisher.stalled()
	if len(stalled) != 1 || stalled[0].topic != topic || stalled[0].notice.Role != claim.RoleArchitect {
		t.Fatalf("quiet-tree notices published %+v, want one on %s", stalled, topic)
	}
	reason := stalled[0].notice.Reason
	if !strings.HasPrefix(reason, goalRootA+" has stopped.") ||
		!strings.HasSuffix(reason, "Read the tree and decide what it needs. You can ask a role what it waits on.") {
		t.Fatalf("delivered quiet-tree notice %q lost the root or the instructions for the architect", reason)
	}
	if !regexp.MustCompile(`\b[1-9][0-9]* details? omitted\b`).MatchString(reason) {
		t.Fatal("delivered quiet-tree notice has no positive count of omitted details")
	}
	payload, err := json.Marshal(stalled[0].notice)
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) > publishBudget {
		t.Fatalf("the quiet-tree notice's payload is %d bytes, want at most %d", len(payload), publishBudget)
	}
	t.Logf("the root's architect took a %d-byte quiet-tree notice with %d bytes of reason", len(payload), len(reason))
}
