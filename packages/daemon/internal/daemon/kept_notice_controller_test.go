package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A pod no role runs in, kept for its disk, is told to someone. The daemon counts the pod told when
// it queues the issue's architect's workspace-kept notice (store's recordDecline), so the notice
// must not finish with nobody told: where the owning architect will not hold its role again (its
// claim failed, as the root of a production issue's round did on a provider's 429), the daemon
// writes the notice's words on the issue's Dispatch issue, once, however often its row runs, and
// nothing goes to the project's controller, whose session holds its role live. The same holds where
// the notice's row runs after the architect stopped with its tree, which lingers now
// (stoppedWithTree): a row that waited on its backoff while the tree finished ends there before any
// publish, and its words are written on the issue as well. Control: an architect that holds its
// role gets the notice, and nothing is written on the issue.
func TestAKeptPodsNoticeIsWrittenOnTheIssueWhenNoArchitectWillHearIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		lingers bool
		absent  bool
		// written is how many messages on the issue carry the notice's words.
		written int
	}{
		{"its_architect_failed", supervise.StateFailed, false, true, 1},
		{"its_tree_lingers_and_its_architect_stopped_with_it", supervise.StateSuspended, true, true, 1},
		{"control:_its_architect_holds_its_role", supervise.StateWorking, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", tc.state)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", kept, time.Now()))
			// The row runs twice, as a run whose finish was lost runs again.
			for range 2 {
				if err := runner.notice(ctx, row, kept); err != nil {
					t.Fatalf("run the workspace-kept notice: %v", err)
				}
			}
			count := func(query string) int {
				t.Helper()
				var n int
				if err := pool.QueryRow(ctx, query).Scan(&n); err != nil {
					t.Fatalf("count %q: %v", query, err)
				}
				return n
			}
			const written = `select count(*) from outbox where kind = 'dispatch_message' and issue = 'LEGION-1'
				and payload->>'body' like '%workspace-kept notice%' and payload->>'body' like '%pod pod-a%'`
			if n := count(written); n != tc.written {
				t.Fatalf("messages on the issue with the notice's words = %d, want %d", n, tc.written)
			}
			if n := count(`select count(*) from outbox where kind = 'controller_notice'`); n != tc.written {
				t.Fatalf("controller_notice rows queued = %d, want only %d deployment alerts", n, tc.written)
			}
			if n := count(`select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'unheard-pod-alert'
				and payload->>'summary' = 'workspace-kept'`); n != tc.written {
				t.Fatalf("deployment alerts for workspace-kept queued = %d, want %d", n, tc.written)
			}
			toArchitect := 0
			publisher.mu.Lock()
			for _, published := range publisher.delivered {
				notice, ok := published.payload.(record.Notice)
				if !ok || notice.Kind != record.WorkspaceKeptNotice || notice.Reason != kept.Reason {
					continue
				}
				if published.topic == controllerRoleTopic {
					publisher.mu.Unlock()
					t.Fatalf("the notice reached the controller's role topic, want the architect or the issue")
				}
				if published.topic == architectTopic(t, "LEGION-1") {
					toArchitect++
				}
			}
			publisher.mu.Unlock()
			wantArchitect := 0
			if !tc.absent {
				wantArchitect = 2
			}
			if toArchitect != wantArchitect {
				t.Fatalf("the notice reached the architect %d times, want %d", toArchitect, wantArchitect)
			}
		})
	}
}
