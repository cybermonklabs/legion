package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestQueuedLegacyHeldNoticeIsDeliveredAsHistorical(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		reason     string
		controller bool
		historical bool
	}{
		{"failed claim to architect", "", false, true},
		{"escalation to architect", "escalated", false, true},
		{"escalation to controller", "escalated", true, true},
		{"stopped task to architect", "task-stopped", false, false},
		{"children hold to architect", "children", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			publisher := &holderPublisher{}
			if tc.controller {
				registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
				publisher.holds(legionController, "ses_controller")
			}
			original := record.Notice{Kind: "held", Role: claim.RoleTester, Phase: phase.Testing, Reason: tc.reason, Summary: "original task details"}
			if tc.reason == "escalated" {
				original.Escalation = "original escalation words, exactly"
			}
			var payload record.OutboxPayload = original
			if tc.controller {
				payload = record.ControllerNotice(original)
			}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", payload, time.Now()))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute queued notice: %v", err)
			}
			_, sent := publisher.snapshot()
			if len(sent) != 1 {
				t.Fatalf("published %d notices, want one", len(sent))
			}
			notice, ok := sent[0].payload.(record.Notice)
			if !ok || notice.Kind != "held" || notice.Escalation != original.Escalation || !strings.Contains(notice.Summary, original.Summary) {
				t.Fatalf("published payload %#v does not preserve the original notice", sent[0].payload)
			}
			if tc.historical {
				if sent[0].message != "earlier hold on LEGION-1 (historical)" || !strings.Contains(notice.Summary, "may no longer apply") || !strings.Contains(notice.Summary, "current") {
					t.Fatalf("published historical notice summary %q, payload %+v", sent[0].message, notice)
				}
			} else if sent[0].message != "held on LEGION-1" || notice.Summary != original.Summary {
				t.Fatalf("published current notice summary %q, payload %+v", sent[0].message, notice)
			}
			var unchanged bool
			if err := pool.QueryRow(context.Background(), `select payload = $2::jsonb from outbox where id = $1`, row.ID, row.Payload).Scan(&unchanged); err != nil || !unchanged {
				t.Fatalf("stored payload changed: equal=%t err=%v", unchanged, err)
			}
		})
	}
}
