package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestANoticeOfAPodNoPathCanReadGoesToTheArchitectAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		absent    bool
		architect string
		delivered bool
		written   int
	}{
		{name: "its_architect_holds_its_role", state: supervise.StateWorking, architect: store.NoReaderDelivered, delivered: true},
		{name: "its_architect_will_not_hold_its_role_again", state: supervise.StateFailed, absent: true,
			architect: "not delivered: written on its issue", written: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", tc.state)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			clock := time.Now().UTC().Truncate(time.Microsecond)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: func() time.Time { return clock },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			outputs := captureNoticeOutputs(t, runner)

			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
			architect := record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
			architectRow := mustOutboxRow(t, "LEGION-1", architect, clock)
			if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: clock, Role: claim.RoleArchitect,
				Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
					Evidence:  []string{"architect: the shim refused workspace-work in a response frame"},
					Architect: store.IdleReleaseRow{Kind: string(architectRow.Kind), Payload: architectRow.Payload}}}); err != nil || !told {
				t.Fatalf("record the read of pod-a = %t, %v; want its notice queued", told, err)
			}
			count := func(query string) int {
				t.Helper()
				var n int
				if err := pool.QueryRow(ctx, query).Scan(&n); err != nil {
					t.Fatalf("count %q: %v", query, err)
				}
				return n
			}
			const controllerRows = `select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'workspace-no-reader'`
			if n := count(controllerRows); n != 0 {
				t.Fatalf("the read queued %d controller rows of workspace-no-reader, want none: the architect alone is told", n)
			}
			observed := func() store.NoReaderObservation {
				t.Helper()
				read, err := st.WorkspaceReleaseRecords(ctx, "legion", "LEGION-1")
				if err != nil || len(read.Observations) != 1 {
					t.Fatalf("the records of LEGION-1 = %+v, %v; want the one observation of pod-a", read, err)
				}
				return read.Observations[0]
			}
			ids := observed()
			if ids.Controller != (store.NoReaderDelivery{}) {
				t.Fatalf("the observation names a controller row %+v, want none", ids.Controller)
			}
			architectRow.ID, architectRow.LeaseToken = ids.Architect.OutboxID, leaseOutboxRow(t, pool, ids.Architect.OutboxID)
			architectRow.CreatedAt = rowCreatedAt(t, pool, architectRow.ID)

			err = runner.notice(ctx, architectRow, architect)
			if tc.delivered {
				if !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the architect's row = %v, want it held for Envoy's receipt", err)
				}
				if early := observed(); early.Architect.Outcome != "" || !early.Architect.DeliveredAt.IsZero() {
					t.Fatalf("the architect's record before Envoy's receipt = %+v, want no outcome: Envoy only stored the publish", early.Architect)
				}
				_, accepted := publisher.snapshot()
				if len(accepted) != 1 || accepted[0].topic != architectTopic(t, "LEGION-1") {
					t.Fatalf("accepted publishes %+v, want the architect's notice alone", accepted)
				}
				sessionsTakeDelivered(t, runner, accepted, clock)
				if err := runner.notice(ctx, architectRow, architect); err != nil {
					t.Fatalf("run the architect's row after Envoy's receipt: %v", err)
				}
			} else if err != nil {
				t.Fatalf("run the architect's row: %v", err)
			}
			if err := runner.notice(ctx, architectRow, architect); err != nil {
				t.Fatalf("rerun the architect's ended notice: %v", err)
			}
			got := observed()
			if !strings.HasPrefix(got.Architect.Outcome, tc.architect) || got.Architect.DeliveredAt.IsZero() == tc.delivered ||
				(tc.delivered && !got.Architect.DeliveredAt.Equal(clock)) {
				t.Fatalf("the architect's record after its row = %+v, want the outcome %q, with a moment of delivery only where it was delivered", got.Architect, tc.architect)
			}
			if n := count(controllerRows); n != 0 {
				t.Fatalf("the architect's row queued %d controller rows, want none", n)
			}
			for _, message := range outputs.requireCount(t, "LEGION-1", tc.written) {
				if !strings.Contains(message, string(record.WorkspaceNoReaderNotice)) || !strings.Contains(message, reason) {
					t.Fatalf("fallback message = %q, want the words of the workspace-no-reader notice", message)
				}
			}
			attempts, accepted := publisher.snapshot()
			wantPublishes := 0
			if tc.delivered {
				wantPublishes = 1
			}
			if attempts != wantPublishes || len(accepted) != wantPublishes {
				t.Fatalf("architect notice attempts = %d, accepted = %+v; want %d before the legacy row runs", attempts, accepted, wantPublishes)
			}

			controller := record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}
			controllerRow := mustOutboxRow(t, "LEGION-1", controller, clock)
			if err := pool.QueryRow(ctx, `with copied as (
					insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
					values ($1, 'LEGION-1', $2, 0, now(), '', '') returning id)
				update workspace_no_reader_observations set controller_outbox_id = (select id from copied)
				where issue = 'LEGION-1' and pod_uid = 'pod-a' returning controller_outbox_id`,
				string(controllerRow.Kind), string(controllerRow.Payload)).Scan(&controllerRow.ID); err != nil {
				t.Fatalf("queue the controller's copy as an earlier release did: %v", err)
			}
			controllerRow.LeaseToken = leaseOutboxRow(t, pool, controllerRow.ID)
			controllerRow.CreatedAt = rowCreatedAt(t, pool, controllerRow.ID)
			if err := runner.controllerNotice(ctx, controllerRow, controller); err != nil {
				t.Fatalf("end the legacy controller row even with a live controller: %v", err)
			}
			if err := runner.finish(ctx, controllerRow); err != nil {
				t.Fatalf("finish the settled legacy controller row: %v", err)
			}
			if now, sent := publisher.snapshot(); now != attempts {
				t.Fatalf("legacy controller row made %d extra publishes (%+v), want none", now-attempts, sent)
			}
			done := observed()
			if done.Controller.OutboxID != controllerRow.ID || done.Controller.Queued ||
				done.Controller.Outcome != "not delivered: kept for the issue architect" || !done.Controller.DeliveredAt.IsZero() {
				t.Fatalf("legacy controller bookkeeping = %+v, want row %d ended without delivery and kept for the issue architect", done.Controller, controllerRow.ID)
			}
			if done.Architect != got.Architect {
				t.Fatalf("the architect's record after the controller's row = %+v, want it as the architect's row left it: %+v", done.Architect, got.Architect)
			}
			outputs.requireCount(t, "LEGION-1", tc.written)
		})
	}

	t.Run("retries_the_outcome_without_repeating_the_fallback", func(t *testing.T) {
		ctx := context.Background()
		const issue = "LEGION-1"
		listener := &coreListener{}
		listener.refuse(architectTopic(t, issue), notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "too large"})
		rig := newNoReaderRig(t, false, listener)
		registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
		listener.holds(legionController, "ses_controller")
		outputs := captureNoticeOutputs(t, rig.runner)
		row := record.OutboxRow{ID: rig.row, Issue: issue, Kind: record.OutboxKindNotice}
		outputs.requireCount(t, issue, 0)

		if _, err := rig.pool.Exec(ctx, `alter table workspace_no_reader_observations
			add constraint reject_notice_outcome check (architect_outcome is null)`); err != nil {
			t.Fatalf("inject the outcome write failure: %v", err)
		}
		if err := rig.runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the notice with the outcome writer blocked: %v", err)
		}
		outputs.requireCount(t, issue, 1)
		if sent := listener.to(architectTopic(t, issue)); len(sent) != 1 || sent[0].key != rowKey(t, rig.pool, row.ID) {
			t.Fatalf("Envoy saw %+v, want the one refused publish under the live row's key", sent)
		}
		if copies, queued := listener.to(controllerRoleTopic), outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindControllerNotice); len(copies) != 0 || queued != 0 {
			t.Fatalf("the first attempt published %+v to the controller and queued %d controller rows, want neither", copies, queued)
		}
		rig.wantOutcome(t, "after the failed observation write", "", time.Time{})
		var attempts int
		var due time.Time
		var lastError, lease string
		if err := rig.pool.QueryRow(ctx, `select attempts, next_at, last_error, lease_token
			from outbox where id = $1`, row.ID).Scan(&attempts, &due, &lastError, &lease); err != nil {
			t.Fatalf("read the notice scheduled for retry: %v", err)
		}
		if attempts != 1 || !due.After(rig.clock) || lease != "" || !strings.Contains(lastError, "reject_notice_outcome") {
			t.Fatalf("notice was not rescheduled after the observation write failed: attempts=%d, due=%s, lease=%q, error=%q",
				attempts, due, lease, lastError)
		}

		if _, err := rig.pool.Exec(ctx, `alter table workspace_no_reader_observations drop constraint reject_notice_outcome`); err != nil {
			t.Fatalf("allow the next outcome write: %v", err)
		}
		rig.clock = due.UTC()
		if err := rig.runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the notice at its retry time: %v", err)
		}
		rig.wantOutcome(t, "after the retry", "not delivered: written on its issue", time.Time{})
		if _, queued := outboxRowOf(t, rig.pool, row.ID); queued {
			t.Fatal("the notice is still queued after its observation settled")
		}
		outputs.requireCount(t, issue, 1)
		if sent := listener.to(architectTopic(t, issue)); len(sent) != 1 {
			t.Fatalf("Envoy saw %+v after the outcome retry, want only the first attempt", sent)
		}
		if copies, queued := listener.to(controllerRoleTopic), outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindControllerNotice); len(copies) != 0 || queued != 0 {
			t.Fatalf("the outcome retry published %+v to the controller and queued %d controller rows, want neither", copies, queued)
		}
	})
}
