package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The words follow the architect that reads them. How the agent works that caused the notice does not count.
func TestANoticeNamesTheWayOfTheArchitectThatReadsIt(t *testing.T) {
	const tool = "send the claim and this notice to the controller with the legion tool's escalate"
	for name, tc := range map[string]struct {
		byCommand claim.Role
		want      string
	}{
		"the architect alone works by command": {claim.RoleArchitect, "`envoy send --message-file - notifications.role." + legionController + "`"},
		"the worker alone works by command":    {claim.RoleImplementer, tool},
	} {
		t.Run(name, func(t *testing.T) {
			pool, records := isolatedOutboxPool(t), record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.TaskByCommand = func(c supervise.Claim) bool { return c.Role == tc.byCommand }
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer,
				Reason: "Architect: if the role stays stuck, " + tool + ". "}, time.Now()))
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run the notices: %v", err)
			}
			_, delivered := publisher.snapshot()
			if len(delivered) != 1 {
				t.Fatalf("delivered %d notices, want one: %+v", len(delivered), delivered)
			}
			notice, ok := delivered[0].payload.(record.Notice)
			if !ok || !strings.Contains(notice.Reason, tc.want) || strings.Contains(notice.Reason, tool) != (tc.want == tool) {
				t.Errorf("the architect was told %q, want %q", notice.Reason, tc.want)
			}
		})
	}
}
