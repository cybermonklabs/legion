package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAKeptPodsNoticeGoesOnItsIssueWhenNoArchitectWillHearIt(t *testing.T) {
	t.Parallel()
	kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
		Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}
	const oldSession = "ses_arch"
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		source  supervise.SuspendSource
		lingers bool
		absent  bool
		onIssue int
	}{
		{"its_architect_failed", supervise.StateFailed, "", false, true, 1},
		{"its_tree_lingers_and_its_architect_stopped_with_it", supervise.StateSuspended, "", true, true, 1},
		{"its_tree_lingers_after_project_release", supervise.StateSuspended, supervise.SuspendedByProjectRelease, true, false, 1},
		{"control:_its_architect_holds_its_role", supervise.StateWorking, "", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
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
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			outputs := captureNoticeOutputs(t, runner)
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", kept, time.Now()))
			for range 2 {
				if err := runner.notice(ctx, row, kept); err != nil && !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("run the workspace-kept notice: %v", err)
				}
			}
			var controllerRows int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'`).Scan(&controllerRows); err != nil {
				t.Fatalf("count queued controller notices: %v", err)
			}
			if controllerRows != 0 {
				t.Fatalf("controller notices queued = %d, want none: the controller is no relay of a pod's disk", controllerRows)
			}
			for _, body := range outputs.requireCount(t, "LEGION-1", tc.onIssue) {
				if !strings.Contains(body, "workspace-kept") || !strings.Contains(body, kept.Reason) {
					t.Fatalf("the issue received %q, want the workspace-kept notice about pod pod-a", body)
				}
			}
			if tc.source == supervise.SuspendedByProjectRelease {
				if attempts, _ := publisher.snapshot(); attempts != 0 {
					t.Fatalf("published %d times, want no publish to the project-released architect's old registration", attempts)
				}
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("drain the outbox: %v", err)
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
			if tc.onIssue == 0 {
				wantArchitect = 1
			}
			if toArchitect != wantArchitect {
				t.Fatalf("the notice reached the architect %d times, want %d", toArchitect, wantArchitect)
			}
		})
	}
	t.Run("the_old_sessions_copy_dead_letters_after_project_release", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
		locator, err := rt.Spawn(t.Context(), runtime.SpawnSpec{Claim: token, Role: claim.RoleArchitect})
		if err != nil {
			t.Fatalf("mint the architect's locator: %v", err)
		}
		machine, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
			Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Locator: &locator,
			Session: oldSession, SessionFile: t.TempDir() + "/session.jsonl"}, "")
		if err != nil {
			t.Fatalf("create the architect claim: %v", err)
		}
		registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
		publisher := &holderPublisher{}
		publisher.holds(legionController, "ses_controller")
		publisher.holds(string(token), oldSession)
		publisher.holdBy(func() string { return oldSession })
		clock := time.Now().UTC().Truncate(time.Millisecond)
		now := func() time.Time { return clock }
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
		outputs := captureNoticeOutputs(t, runner)
		row := mustOutboxRow(t, "LEGION-1", kept, clock)
		enqueueOutbox(t, pool, records, row)
		row.ID = noticeRowID(t, pool)
		row.CreatedAt = rowCreatedAt(t, pool, row.ID)

		runNoticeRuntime(t, runner)
		topic := architectTopic(t, "LEGION-1")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 {
			t.Fatalf("published %+v before the release, want the one publish to %s", delivered, topic)
		}
		key := capturedNoticeKeyForRow(t, delivered, row, topic)
		outputs.requireCount(t, "LEGION-1", 0)

		if err := machine.Handle(t.Context(), supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByProjectRelease,
			Deadline: time.Now().Add(time.Minute), Reason: "the project release stops it to delete its pod"}); err != nil {
			t.Fatalf("the release's stop of the architect: %v", err)
		}
		testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
		if held := machine.Claim(); !held.ProjectReleased() {
			t.Fatalf("the architect after the release's stop is %s by %q, want it suspended by the project release", held.State, held.SuspendedBy)
		}
		noticeTree(t, pool, records, true)

		for range 2 {
			applyNoticeRuntimeReport(t, runner, intake.NoticeReportExpired, string(token), key)
			runNoticeRuntime(t, runner)
		}
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			t.Fatalf("published %d times, want only the publish from before the release: nothing goes to the project-released architect's old registration", attempts)
		}
		outputs.requireCount(t, "LEGION-1", 1)
		if toController, _ := keptNoticePublishes(t, publisher, kept); toController != 0 {
			t.Fatalf("the notice reached the controller %d times, want none", toController)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the notice's row ended by its fallback and no controller copy", left)
		}
	})
	t.Run("control:_the_boot_will_start_its_architect_for_an_open_retro", func(t *testing.T) {
		root := checkRoot()
		r := newRetroOutboxRig(t, []record.Issue{root})
		_, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByProjectRelease)
		r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
		publisher := &holderPublisher{}
		publisher.holds(string(token), "ses_old")
		r.runner.notices = publisher
		alerts := &pubsubStandin{}
		r.runner.alerts = alertRouteTo(t, &syncBuffer{}, alerts)
		retroKept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "The pod was kept."}
		row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, root.Key, retroKept, time.Now()))
		if err := r.runner.notice(r.ctx, row, retroKept); !errors.Is(err, wait.ErrWaiting) || wait.OnlyRoutine(err) {
			t.Fatalf("notice for the architect the boot will start = %v, want the ordinary notice backoff", err)
		}
		rows := outboxRows(t, r.pool)
		if attempts, _ := publisher.snapshot(); attempts != 0 || rows != 1 {
			t.Fatalf("notice published %d times with %d rows left, want just the waiting row and no publish", attempts, rows)
		}
		if written := r.runner.dispatch.(*outboxDispatch).messages; len(written) != 0 {
			t.Fatalf("messages on %s %q, want none while the boot will start its architect", root.Key, written)
		}
		requireNoFallbackAlerts(t, alerts)
	})
}

func keptNoticePublishes(t *testing.T, publisher *holderPublisher, kept record.Notice) (toController, toArchitect int) {
	t.Helper()
	_, delivered := publisher.snapshot()
	for _, published := range delivered {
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
	return toController, toArchitect
}
