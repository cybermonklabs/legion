package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A pod no role runs in, kept for its disk, is told to someone (the Legion reviewer's point 1 on
// R6 of #5285). The daemon counts the pod told when it queues the issue's
// architect's workspace-kept notice (store's recordDecline), so the notice must not finish with
// nobody told: where the owning architect will not hold its role again (its claim failed, as the
// root of a production issue's round did on a provider's 429), the notice goes to the project's controller
// instead, once, however often its row runs, and the controller's row publishes it on the
// controller's role topic, once the registered controller session holds that role live, with the
// notice's own words. The same holds where the notice's row runs after
// the architect stopped with its tree, which lingers now (stoppedWithTree, the Legion reviewer's
// point 3 on R6's review fixes): a row that waited on its backoff while the tree finished ends
// there before any publish, and its notice goes to the controller as well. Control: an architect
// that holds its role gets the notice, and nothing goes to the controller.
func TestAKeptPodsNoticeGoesToTheControllerWhenNoArchitectWillHearIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         supervise.ClaimState
		source        supervise.SuspendSource
		lingers       bool
		absent        bool
		failedForward bool
		controller    int
		// ends is whether the first run ends the notice locally (noticeEndedLocally) for settle to
		// finish.
		ends bool
	}{
		{"its_architect_failed", supervise.StateFailed, "", false, true, false, 1, true},
		{"its_tree_lingers_and_its_architect_stopped_with_it", supervise.StateSuspended, "", true, true, false, 1, true},
		{"its_tree_lingers_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, false, false, 1, true},
		{"failed_forward_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, false, true, 1, false},
		{"control:_its_architect_holds_its_role", supervise.StateWorking, "", false, false, false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			const oldSession = "ses_arch"
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
				Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: tc.state, SuspendedBy: tc.source, Session: oldSession,
			}, ""); err != nil {
				t.Fatalf("create the architect claim: %v", err)
			}
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			if tc.source == supervise.SuspendedByProjectRelease {
				publisher.holds(string(token), oldSession)
			}
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			logs := &syncBuffer{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}
			if tc.failedForward {
				// The failed forward is reported after the old publish's row finished.
				report := laneReport{"evt-released", "delivery_failed", architectTopic(t, "LEGION-1"),
					"workspace-kept on LEGION-1", kept, record.OutboxKey(78), oldSession}
				for range 2 {
					if err := runner.rehold(ctx, report.envelope(t)); err != nil {
						t.Fatalf("handle the old session's failed forward: %v", err)
					}
				}
				if got := queuedNotices(t, pool); len(got) != 0 {
					t.Fatalf("notice rows after the old session's failed forward = %v, want no copies", got)
				}
			} else {
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", kept, time.Now()))
				// The row runs twice, as a run whose finish was lost runs again. A first run that ends
				// the notice commits that end with the controller's copy (endUndeliveredNotice), so the
				// repeat observes the end (bare record.ErrNoticeEnded) rather than making it.
				for attempt := range 2 {
					err := runner.notice(ctx, row, kept)
					if tc.ends && attempt > 0 {
						if !errors.Is(err, record.ErrNoticeEnded) || endsLocally(err) {
							t.Fatalf("run the workspace-kept notice again = %v, want the bare record.ErrNoticeEnded of a row that observed its end, not noticeEndedLocally", err)
						}
						continue
					}
					if endsLocally(err) != tc.ends || !tc.ends && err != nil {
						t.Fatalf("run the workspace-kept notice = %v, want it ended locally %v (noticeEndedLocally)", err, tc.ends)
					}
				}
			}
			if tc.source == supervise.SuspendedByProjectRelease {
				if attempts, _ := publisher.snapshot(); attempts != 0 {
					t.Fatalf("published %d times before delivering to the controller, want no publish to the project-released architect's old registration", attempts)
				}
				if !strings.Contains(logs.String(), `because="it stopped with its finished tree"`) {
					t.Fatalf("notice routing log %q, want the controller handoff to name the finished tree", logs.String())
				}
			}
			var queued int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'
				and payload->>'kind' = 'workspace-kept'`).Scan(&queued); err != nil {
				t.Fatalf("count the controller's rows: %v", err)
			}
			if queued != tc.controller {
				t.Fatalf("workspace-kept rows for the controller = %d, want %d", queued, tc.controller)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("drain the outbox: %v", err)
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
			if tc.controller == 0 {
				wantArchitect = 2
			}
			if toController != tc.controller || toArchitect != wantArchitect {
				t.Fatalf("the notice reached the controller %d times and the architect %d times, want %d and %d",
					toController, toArchitect, tc.controller, wantArchitect)
			}
		})
	}
	t.Run("control:_the_boot_will_start_its_architect_for_an_open_retro", func(t *testing.T) {
		root := checkRoot()
		r := newRetroOutboxRig(t, []record.Issue{root})
		_, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByProjectRelease)
		r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
		publisher := &holderPublisher{}
		publisher.holds(string(token), "ses_old")
		r.runner.notices = publisher
		kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "The pod was kept."}
		row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, root.Key, kept, time.Now()))
		if err := r.runner.notice(r.ctx, row, kept); !errors.Is(err, errNoticeWaits) || !errors.Is(err, wait.ErrWaiting) || wait.OnlyRoutine(err) {
			t.Fatalf("notice for the architect the boot will start = %v, want the ordinary notice backoff", err)
		}
		rows := outboxRows(t, r.pool)
		if attempts, _ := publisher.snapshot(); attempts != 0 || rows != 1 {
			t.Fatalf("notice published %d times with %d rows left, want just the waiting row and no publish", attempts, rows)
		}
	})
}
