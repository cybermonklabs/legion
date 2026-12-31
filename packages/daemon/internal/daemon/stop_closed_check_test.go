package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAStoppedIssuesProductionCheckCanRunAfterItCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		close            bool
		boundBeforeClose bool
	}{
		{name: "the stopped issue stays open"},
		{name: "the stopped issue closes", close: true},
		{name: "the stopped issue closes after its bound was consumed", close: true, boundBeforeClose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-571"
			rig := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			rig.runningRoot(key, gcStopped, "Y4")
			rig.board.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": "in_progress", "rank": "Y4",
				"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcStopped})
			issue := readIssue(t, rig.pool, key)
			check := openCheck(*issue, "a1b2c3d4")
			check.Generation = issue.Generation
			check.LookOpen = false
			check.BoundAt = check.OpenedAt.Add(30 * time.Minute)
			putProductionCheck(t, rig.pool, rig.records, check)

			stop := rig.localMove("backlog", gcPerson, "")
			notice := rig.notices(gcPerson, string(record.StopBacklog), stop.Revision, key)[0]
			rig.readWithAdmission(notice)
			if got := readIssue(t, rig.pool, key); got.Phase != phase.Done || got.Status != "in_progress" || got.StoppedBy != gcStopped {
				t.Fatalf("after its stop notice %s is at %s/%s, stopped by %q. Want its work ended while Dispatch still shows it open", key, got.Phase, got.Status, got.StoppedBy)
			}
			if got := readCheckOpenedAt(t, rig.pool, rig.records, check); !got.Open() || got.LookOpen || got.Looks != 1 {
				t.Fatalf("check after the stop notice = %+v, want the open check waiting after look 1", got)
			}
			runner := &outbox{pool: rig.pool, dispatchProject: "LEGION", records: rig.records, handlers: []intake.Handler{rig.engine},
				log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			runBound := func() {
				row := mustOutboxRow(t, key, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt)
				row.ID = 62
				if err := runner.execute(t.Context(), row); err != nil {
					t.Fatalf("run the production check's bound: %v", err)
				}
			}
			if tc.boundBeforeClose {
				runBound()
				if got := readCheckOpenedAt(t, rig.pool, rig.records, check); !got.Open() || got.LookOpen || got.Looks != 1 {
					t.Fatalf("check after its bound while stopped = %+v, want it still waiting after look 1", got)
				}
			}
			if tc.close {
				rig.board.setStatus(key, "done")
				closed := rig.board.store(key, "issue.closed", gcPerson, map[string]any{"key": key, "title": key, "status": "done", "rank": "Y4",
					"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcStopped})
				rig.readWithAdmission(closed)
				if got := readIssue(t, rig.pool, key); got.Phase != phase.Done || got.Status != "done" || !check.CanRunIn(*got) {
					t.Fatalf("after the close read %s is at %s/%s in generation %d. Want a closed issue still owing its production check from generation %d", key, got.Phase, got.Status, got.Generation, check.Generation)
				}
			}
			rig.readWithAdmission(stop)

			if !tc.boundBeforeClose {
				runBound()
			}
			got := readCheckOpenedAt(t, rig.pool, rig.records, check)
			starts := 0
			for _, start := range startRequestsOf(t, rig.pool, key) {
				if start.CheckLook == 2 && start.CheckOpenedAt.Equal(check.OpenedAt) {
					starts++
				}
			}
			if !tc.close {
				if !got.Open() || got.LookOpen || got.Looks != 1 || starts != 0 {
					t.Fatalf("check at its bound while the stopped issue is open = %+v with %d starts of look 2, want it still waiting", got, starts)
				}
				return
			}
			if !got.Open() || !got.LookOpen || got.Looks != 2 || !got.Last || starts != 1 {
				issue := readIssue(t, rig.pool, key)
				t.Fatalf("check at its bound after the stopped issue closed (stopped by %q) = %+v with %d starts of look 2, want its second and final look open with one start", issue.StoppedBy, got, starts)
			}

			var start record.OutboxRow
			if err := rig.pool.QueryRow(t.Context(), `select id, kind, issue, payload from outbox
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'checkLook' = '2'`, key).
				Scan(&start.ID, &start.Kind, &start.Issue, &start.Payload); err != nil {
				t.Fatalf("read look 2's queued start: %v", err)
			}
			sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
			runner.supervisor, runner.tokens, runner.project, runner.stateDir = sup, outboxTokens{}, "legion", t.TempDir()
			runner.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
			}}
			if err := runner.execute(t.Context(), start); err != nil {
				t.Fatalf("run look 2's queued start: %v", err)
			}
			machine, found := sup.Machine(mustClaimToken(t, key, check.Role))
			if !found {
				t.Fatal("the closed issue's production check did not create its worker")
			}
			claim := machine.Claim()
			if claim.LastStartRow != start.ID || len(runtime.CallsOf("Spawn")) != 1 {
				t.Fatalf("the check worker has start row %d and %d spawns, want queued row %d and one spawn",
					claim.LastStartRow, len(runtime.CallsOf("Spawn")), start.ID)
			}
			if got := readIssue(t, rig.pool, key); got.StoppedBy != gcStopped {
				t.Fatalf("the check worker started with stop source %q, want the workflow still stopped by %q", got.StoppedBy, gcStopped)
			}
		})
	}
}

func TestBootRecoversAnOverdueCheckOfAnIssueThatClosedWhileStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		last         bool
	}{
		{name: "stopped and still open", status: "in_progress"},
		{name: "closed after its bound", status: "done"},
		{name: "closed after its last look ended while parked", status: "done", last: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, records, issue := isolatedOutboxPool(t), record.NewStore(), checkRoot()
			issue.Status, issue.DispatchStatus = tc.status, tc.status
			putOutboxIssue(t, pool, records, issue)
			if _, err := pool.Exec(t.Context(), `update issues set stopped_by = $2 where key = $1`, issue.Key, gcStopped); err != nil {
				t.Fatal(err)
			}
			check := openCheck(issue, "a1b2c3d4")
			check.Generation, check.LookOpen = issue.Generation, false
			bootAt := check.BoundAt.Add(time.Second)
			if tc.last {
				check.Last, check.LastWakeKind, check.LastWakeDetail = true, "bound", "the look reached its bound"
				bootAt = check.BoundAt.Add(-time.Second)
			}
			putProductionCheck(t, pool, records, check)

			bootOpenChecks(t, pool, records, bootAt, issue.Key)
			got := readCheckOpenedAt(t, pool, records, check)
			starts := startRequestsOf(t, pool, issue.Key)
			if tc.status == "in_progress" {
				if !got.Open() || got.LookOpen || got.Looks != 1 || len(starts) != 0 {
					t.Fatalf("after boot a check of the stopped open issue is %+v with %d starts, want look 1 still waiting", got, len(starts))
				}
			} else if !got.Open() || !got.LookOpen || got.Looks != 2 || !got.Last || len(starts) != 1 || starts[0].CheckLook != 2 {
				t.Fatalf("after boot the check of the closed issue is %+v with %d starts, want the final look open with one start", got, len(starts))
			}
		})
	}
}
