package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAKeptPodsNoticeBecomesAFaultWhenNoArchitectWillHearIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		lingers bool
		absent  bool
		faults  int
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
			if tc.lingers {
				reported := reportedNotice{issue: row.Issue, notice: kept, row: row.ID, createdAt: row.CreatedAt,
					architect: mustClaimToken(t, row.Issue, claim.RoleArchitect)}
				if err := runner.reholdNotice(ctx, reported, "the listener could not forward the disk notice", "ses_arch"); err != nil {
					t.Fatal(err)
				}
			}
			// The row runs twice, as a run whose finish was lost runs again.
			for range 2 {
				if err := runner.notice(ctx, row, kept); err != nil {
					t.Fatalf("run the workspace-kept notice: %v", err)
				}
			}
			wantNoPodControllerRow(t, pool, "LEGION-1", record.WorkspaceKeptNotice)
			if tc.faults == 1 {
				want := []string{kept.Reason, "did not reach architect"}
				if tc.lingers {
					want = append(want, "the listener could not forward the disk notice")
				}
				wantPodFault(t, pool, "LEGION-1", "workspace-kept", record.WorkspaceKeptNotice, want...)
				var marks int
				if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'workspace-kept-controller' and event_id = $1`,
					record.OutboxKey(row.ID)).Scan(&marks); err != nil || marks != 1 {
					t.Fatalf("processed marks for the original disk notice = %d, %v; want one", marks, err)
				}
			} else {
				wantNoPodFault(t, pool, "LEGION-1")
			}
			publisher.mu.Lock()
			defer publisher.mu.Unlock()
			toController, toArchitect := 0, 0
			for _, published := range publisher.delivered {
				notice, ok := published.payload.(record.Notice)
				if !ok || notice.Kind != record.WorkspaceKeptNotice || notice.Reason != kept.Reason {
					continue
				}
				switch published.topic {
				case controllerRoleTopic:
					toController++
				case architectTopic(t, "LEGION-1"):
					toArchitect++
				}
			}
			wantArchitect := 0
			if !tc.absent {
				wantArchitect = 2
			}
			if toController != 0 || toArchitect != wantArchitect {
				t.Fatalf("the notice reached the controller %d times and the architect %d times, want 0 and %d",
					toController, toArchitect, wantArchitect)
			}
		})
	}
}
