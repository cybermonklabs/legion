package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestANoReaderNoticeRecordsItsArchitectDeliveryWithoutAControllerCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		state               supervise.ClaimState
		absent              bool
		architect           string
		delivered           bool
		controllerDelivered bool
	}{
		{name: "its_architect_holds_its_role", state: supervise.StateWorking, architect: store.NoReaderDelivered, delivered: true},
		{name: "its_architect_will_not_hold_its_role_again", state: supervise.StateFailed, absent: true, controllerDelivered: true,
			architect: "not delivered: its architect legion-legion-legion-1-architect will not hold its role again"},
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
				supervisor: sup, project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

			st, err := store.Open(ctx, pool.Config().ConnString())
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
					Architect: store.IdleReleaseRow{Kind: string(architectRow.Kind), Payload: architectRow.Payload},
					Operator: recordPodFaultOnDecline(record.OperatorFault{Kind: "workspace-no-reader", Issue: "LEGION-1",
						Dedupe: "workspace-no-reader/LEGION-1/pod-a", Evidence: record.ControllerNotice(architect), OpenedAt: clock})}}); err != nil || !told {
				t.Fatalf("record the read of pod-a = %t, %v; want its architect notice and fault", told, err)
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

			if err := runner.notice(ctx, architectRow, architect); err != nil {
				t.Fatalf("run the architect's row: %v", err)
			}
			got := observed()
			if !strings.HasPrefix(got.Architect.Outcome, tc.architect) || got.Architect.DeliveredAt.IsZero() == tc.delivered ||
				(tc.delivered && !got.Architect.DeliveredAt.Equal(clock)) {
				t.Fatalf("the architect's record after its row = %+v, want the outcome %q, with a moment of delivery only where it was delivered", got.Architect, tc.architect)
			}
			if got.Controller != (store.NoReaderDelivery{}) {
				t.Fatalf("the controller's record after the architect's row = %+v, want none", got.Controller)
			}
			wantPodFault(t, pool, "LEGION-1", "workspace-no-reader", record.WorkspaceNoReaderNotice, "pod-a")

			// Seed the row and receipt an older daemon could leave after publishing but before
			// finishing the row. The operator fault already exists beside that row.
			legacy := datedOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}, clock.Add(-time.Minute))
			enqueueOutbox(t, pool, records, legacy)
			if err := pool.QueryRow(ctx, `select id from outbox
				where issue = $1 and kind = 'controller_notice' and payload->>'kind' = 'workspace-no-reader'`, legacy.Issue).Scan(&legacy.ID); err != nil {
				t.Fatalf("read the queued legacy controller row: %v", err)
			}
			var previousOutcome *string
			var deliveredAt *time.Time
			wantOutcome := "not delivered: recorded as an operator fault"
			if tc.controllerDelivered {
				wantOutcome = store.NoReaderDelivered
				previousOutcome = &wantOutcome
				deliveredAt = new(legacy.CreatedAt)
			}
			if _, err := pool.Exec(ctx, `update workspace_no_reader_observations
				set controller_outbox_id = $1, controller_outcome = $2, controller_delivered_at = $3
				where issue = 'LEGION-1' and pod_uid = 'pod-a'`, legacy.ID, previousOutcome, deliveredAt); err != nil {
				t.Fatal(err)
			}
			if tag, err := pool.Exec(ctx, `update operator_faults set notice_row = $1
				where issue = 'LEGION-1' and kind = 'workspace-no-reader'`, legacy.ID); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("link the operator fault to legacy row %d: %d rows, %v", legacy.ID, tag.RowsAffected(), err)
			}
			before := observed().Controller
			if !before.Queued || before.OutboxID != legacy.ID ||
				(previousOutcome == nil && before.Outcome != "") ||
				(previousOutcome != nil && before.Outcome != *previousOutcome) {
				t.Fatalf("legacy controller receipt before settlement = %+v, want the seeded row %d and its original outcome", before, legacy.ID)
			}
			publisher.holds(legionController, "ses_controller")
			attempted, _ := publisher.snapshot()
			if err := runner.runRow(ctx, legacy); err != nil {
				t.Fatalf("run legacy controller row %d: %v", legacy.ID, err)
			}
			if queued, ok := outboxRowOf(t, pool, legacy.ID); ok {
				t.Fatalf("legacy controller row did not settle: %+v", queued)
			}
			if after, _ := publisher.snapshot(); after != attempted {
				t.Fatalf("legacy row made %d delivery attempts, want none", after-attempted)
			}
			done := observed()
			wantReceipt := store.NoReaderDelivery{OutboxID: legacy.ID, Outcome: wantOutcome}
			if deliveredAt != nil {
				if !done.Controller.DeliveredAt.Equal(*deliveredAt) {
					t.Fatalf("historical delivery time = %s, want %s", done.Controller.DeliveredAt, *deliveredAt)
				}
				wantReceipt.DeliveredAt = done.Controller.DeliveredAt
			}
			if done.Controller != wantReceipt || done.Architect != got.Architect {
				t.Fatalf("historical settlement = %+v, want controller receipt %+v and unchanged architect receipt %+v",
					done, wantReceipt, got.Architect)
			}
			var faults int
			if err := pool.QueryRow(ctx, `select count(*) from operator_faults where issue = $1 and kind = 'workspace-no-reader'`,
				legacy.Issue).Scan(&faults); err != nil || faults != 1 {
				t.Fatalf("legacy settlement left %d workspace-no-reader faults, want the original linked fault alone: %v", faults, err)
			}
		})
	}
}
