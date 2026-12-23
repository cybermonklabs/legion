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

func TestAKeptPodsNoticeIsWrittenOnTheIssueWhenNoArchitectWillHearIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         supervise.ClaimState
		source        supervise.SuspendSource
		lingers       bool
		absent        bool
		failedForward bool
		written       int
	}{
		{"its_architect_failed", supervise.StateFailed, "", false, true, false, 1},
		{"its_tree_lingers_and_its_architect_stopped_with_it", supervise.StateSuspended, "", true, true, false, 1},
		{"its_tree_lingers_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, false, false, 1},
		{"failed_forward_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, false, true, 1},
		{"control:_its_architect_holds_its_role", supervise.StateWorking, "", false, false, false, 0},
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
				for range 2 {
					if err := runner.notice(ctx, row, kept); err != nil {
						t.Fatalf("run the workspace-kept notice: %v", err)
					}
				}
			}
			if tc.source == supervise.SuspendedByProjectRelease {
				if attempts, _ := publisher.snapshot(); attempts != 0 {
					t.Fatalf("published %d times, want no publish to the project-released architect's old registration", attempts)
				}
				if !strings.Contains(logs.String(), `because="it stopped with its finished tree"`) {
					t.Fatalf("notice routing log %q, want the issue fallback to name the finished tree", logs.String())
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
			if n := count(`select count(*) from outbox where kind = 'controller_notice'`); n != 0 {
				t.Fatalf("controller notices queued = %d, want none: the controller is no relay of a pod's disk", n)
			}
			toArchitect := 0
			_, delivered := publisher.snapshot()
			for _, published := range delivered {
				if published.topic == controllerRoleTopic {
					t.Fatalf("the notice reached the controller's role topic, want the architect or the issue")
				}
				notice, ok := published.payload.(record.Notice)
				if !ok || notice.Kind != record.WorkspaceKeptNotice || notice.Reason != kept.Reason {
					continue
				}
				if published.topic != architectTopic(t, "LEGION-1") {
					t.Fatalf("the notice reached %s, want the issue's architect", published.topic)
				}
				toArchitect++
			}
			wantArchitect := 0
			if tc.written == 0 {
				wantArchitect = 2
			}
			if toArchitect != wantArchitect {
				t.Fatalf("the notice reached the architect %d times, want %d", toArchitect, wantArchitect)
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
