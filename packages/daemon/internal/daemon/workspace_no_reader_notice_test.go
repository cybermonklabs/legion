package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The two notices of a pod no path can read each write how they ended on the store's record of
// that read, since the outbox deletes a row it finishes and the record is what says who was told.
// The store records the read of LEGION-1's pod pod-a with its two rows, as the workspace check does
// (store.IdleReleaseDecline.NoReader), and each row then runs through its own executor:
//
//   - its_architect_holds_its_role: the architect's row publishes to the architect's role topic and,
//     at Envoy's receipt that its session took it, writes delivered, with the moment, on the
//     architect's record alone; the controller's row,
//     while no registered controller holds its role, waits and writes nothing; once the controller
//     holds it live, it publishes and writes delivered on the controller's record alone;
//   - its_architect_will_not_hold_its_role_again: the architect failed and no start of it is
//     queued, so the architect's row is written on its issue with one alert and writes that
//     outcome, with no moment, and no copy of it goes to the controller, whose own row is the
//     controller's word.
//
// A record of the controller's row on the architect's side, a delivered outcome for a row that
// ended undelivered, or an outcome for a row that waits fails the case.
func TestANoticeOfAPodNoPathCanReadRecordsHowItEndedForEachRecipient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		// absent is whether the architect's role topic has no live holder.
		absent bool
		// architect is the outcome the architect's row writes, and delivered whether it writes the
		// moment of a delivery.
		architect string
		delivered bool
	}{
		{name: "its_architect_holds_its_role", state: supervise.StateWorking, architect: store.NoReaderDelivered, delivered: true},
		{name: "its_architect_will_not_hold_its_role_again", state: supervise.StateFailed, absent: true,
			architect: "not delivered: written on its issue"},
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
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			clock := time.Now().UTC().Truncate(time.Microsecond)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: func() time.Time { return clock }, dispatch: &postingDispatch{t: t},
				alerts: alertRouteTo(t, &syncBuffer{}, &pubsubStandin{}), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
			architect := record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
			controller := record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}
			architectRow, controllerRow := mustOutboxRow(t, "LEGION-1", architect, clock), mustOutboxRow(t, "LEGION-1", controller, clock)
			if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: clock, Role: claim.RoleArchitect,
				Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
					Evidence:   []string{"architect: the shim refused workspace-work in a response frame"},
					Architect:  store.IdleReleaseRow{Kind: string(architectRow.Kind), Payload: architectRow.Payload},
					Controller: store.IdleReleaseRow{Kind: string(controllerRow.Kind), Payload: controllerRow.Payload}}}); err != nil || !told {
				t.Fatalf("record the read of pod-a = %t, %v; want its two notices queued", told, err)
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
			architectRow.ID, architectRow.LeaseToken = ids.Architect.OutboxID, leaseOutboxRow(t, pool, ids.Architect.OutboxID)
			controllerRow.ID, controllerRow.LeaseToken = ids.Controller.OutboxID, leaseOutboxRow(t, pool, ids.Controller.OutboxID)
			architectRow.CreatedAt = rowCreatedAt(t, pool, architectRow.ID)
			controllerRow.CreatedAt = rowCreatedAt(t, pool, controllerRow.ID)

			// A publish its holder answered 200 holder leaves its notice held for Envoy's receipt,
			// so the row waits, and the architect's record holds no outcome yet: Envoy only stored
			// the publish. The core ends the notice as reached at Envoy's receipt that the session
			// took it, and the row's next run writes the record then.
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
			got := observed()
			if !strings.HasPrefix(got.Architect.Outcome, tc.architect) || got.Architect.DeliveredAt.IsZero() == tc.delivered ||
				(tc.delivered && !got.Architect.DeliveredAt.Equal(clock)) {
				t.Fatalf("the architect's record after its row = %+v, want the outcome %q, with a moment of delivery only where it was delivered", got.Architect, tc.architect)
			}
			if got.Controller.Outcome != "" || !got.Controller.DeliveredAt.IsZero() {
				t.Fatalf("the controller's record after the architect's row = %+v, want none: the architect's row writes the architect's record alone", got.Controller)
			}
			var copies int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'
				and payload->>'kind' = 'workspace-no-reader'`).Scan(&copies); err != nil {
				t.Fatalf("count the controller's rows: %v", err)
			}
			if copies != 1 {
				t.Fatalf("the controller's workspace-no-reader rows = %d, want its own one alone: the architect's notice is no disk notice", copies)
			}

			if err := runner.controllerNotice(ctx, controllerRow, controller); err == nil {
				t.Fatal("the controller's row ran while no controller holds its role, want it to wait")
			}
			if got := observed(); got.Controller.Outcome != "" || !got.Controller.Queued {
				t.Fatalf("the controller's record while its row waits = %+v, want no outcome and the row queued", got.Controller)
			}
			publisher.holds(legionController, "ses_controller")
			clock = clock.Add(time.Minute)
			if err := runner.controllerNotice(ctx, controllerRow, controller); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the controller's row once the controller holds its role = %v, want it held for Envoy's receipt", err)
			}
			// The controller's session took it: the receipt ends the notice, and the row's next run
			// writes the record, since a publish its holder answered 200 holder ends on the receipt
			// alone.
			_, accepted := publisher.snapshot()
			if len(accepted) == 0 {
				t.Fatal("Envoy stored no controller notice")
			}
			if last := accepted[len(accepted)-1]; last.topic != controllerRoleTopic || last.key != rowKey(t, runner.pool, controllerRow.ID) {
				t.Fatalf("the newly accepted publish %+v is not the controller's own notice", last)
			}
			sessionsTakeDelivered(t, runner, accepted, clock)
			if err := runner.controllerNotice(ctx, controllerRow, controller); err != nil {
				t.Fatalf("run the controller's row after Envoy's receipt: %v", err)
			}
			done := observed()
			if done.Controller.Outcome != store.NoReaderDelivered || !done.Controller.DeliveredAt.Equal(clock) {
				t.Fatalf("the controller's record after its row = %+v, want delivered at %s", done.Controller, clock)
			}
			if done.Architect != got.Architect {
				t.Fatalf("the architect's record after the controller's row = %+v, want it as the architect's row left it: %+v", done.Architect, got.Architect)
			}
		})
	}
}
