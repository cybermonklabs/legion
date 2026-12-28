package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAKeptPodsNoticeStaysOnItsIssueWhenNoArchitectWillHearIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         supervise.ClaimState
		released      bool
		lingers       bool
		absent        bool
		failedForward bool
		issuePosts    int
	}{
		{"its_architect_failed", supervise.StateFailed, false, false, true, false, 1},
		{"its_tree_lingers_and_its_architect_stopped_with_it", supervise.StateQueued, false, true, true, false, 1},
		{"its_tree_lingers_after_project_release", supervise.StateQueued, true, true, false, false, 1},
		{"failed_forward_after_project_release", supervise.StateQueued, true, true, false, true, 1},
		{"control:_its_architect_holds_its_role", supervise.StateWorking, false, false, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			base, dispatchToken := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, base)
			if issue != "LEGION-1" {
				t.Fatalf("scratch Dispatch created %s, want the issue the daemon's fixture holds", issue)
			}
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			const oldSession = "ses_arch"
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
				Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: tc.state, ProjectReleaseStopped: tc.released, Session: oldSession,
			}); err != nil {
				t.Fatalf("create the architect claim: %v", err)
			}
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			if tc.released {
				publisher.holds(string(token), oldSession)
			}
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			logs := &syncBuffer{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				dispatch:   dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(dispatchToken, nil)),
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon kept pod pod-a. See dispatch://agent/ses_controller.\n```"}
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
			if tc.released {
				if attempts, _ := publisher.snapshot(); attempts != 0 {
					t.Fatalf("published %d times, want no publish to the project-released architect's old registration", attempts)
				}
				if !strings.Contains(logs.String(), `because="it stopped with its finished tree"`) {
					t.Fatalf("notice routing log %q, want the issue fallback to name the finished tree", logs.String())
				}
			}
			var queued int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'
				and payload->>'kind' = 'workspace-kept'`).Scan(&queued); err != nil {
				t.Fatalf("count the controller's rows: %v", err)
			}
			if queued != 0 {
				t.Fatalf("workspace-kept rows for the controller = %d, want none", queued)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("drain the outbox: %v", err)
			}
			var comments []struct {
				ID string `json:"id"`
			}
			dispatchCall(t, base, http.MethodGet, "/api/v1/issues/"+issue+"/comments", nil, &comments)
			if len(comments) != tc.issuePosts {
				t.Fatalf("%s holds %d comments, want %d workspace fallback posts", issue, len(comments), tc.issuePosts)
			}
			for _, comment := range comments {
				var answer struct {
					Comment struct {
						Mentions   []json.RawMessage `json:"mentions"`
						Deliveries []json.RawMessage `json:"deliveries"`
					} `json:"comment"`
				}
				dispatchCall(t, base, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, &answer)
				if len(answer.Comment.Mentions) != 0 || len(answer.Comment.Deliveries) != 0 {
					t.Fatalf("fallback created mentions or deliveries: %+v", answer.Comment)
				}
			}
			for _, event := range postEvents(t, base, dispatchToken, issue) {
				if event.Type == "comment.delivery" {
					t.Fatal("the workspace fallback caused a mention delivery")
				}
				if event.Type == "comment.created" &&
					(event.Actor.Kind != "session" || event.Actor.ID != "legion-daemon:LEGION" ||
						!strings.Contains(event.Payload.Body, "Architect of LEGION-1") ||
						!strings.Contains(event.Payload.Body, "\n\n    The daemon kept pod pod-a.")) {
					t.Fatalf("issue got a fallback without the architect address and literal notice: %+v", event)
				}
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
			if tc.issuePosts == 0 {
				wantArchitect = 2
			}
			if toController != 0 || toArchitect != wantArchitect {
				t.Fatalf("the notice reached the controller %d times and the architect %d times, want zero and %d",
					toController, toArchitect, wantArchitect)
			}
		})
	}
	t.Run("control:_the_boot_will_start_its_architect_for_an_open_retro", func(t *testing.T) {
		root := checkRoot()
		r := newRetroOutboxRig(t, []record.Issue{root})
		_, token := releaseStoppedClaimOf(r, root, claim.RoleArchitect)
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
