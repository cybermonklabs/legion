package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnOldNoticeReportCannotRequeueARetiredNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind string
		want int
	}{
		{"pull-request-missing", 1},
		{"workspace-kept", 0},
		{"workspace-taken", 0},
		{"workspace-no-reader", 0},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			ctx := context.Background()
			base, dispatchToken := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, base)
			if issue != "LEGION-1" {
				t.Fatalf("scratch Dispatch created %s, want the issue the daemon's fixture holds", issue)
			}
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
				supervisor: sup, project: "legion", now: time.Now}
			report := laneReport{eventID: "evt-exception", reason: "delivery_failed",
				topic: architectTopic(t, "LEGION-1"), summary: tc.kind + " on LEGION-1",
				payload: record.Notice{Kind: record.NoticeKind(tc.kind), Role: "architect", Reason: "Notice text"},
				key:     "legion-outbox:7", recipient: "ses_live"}
			for range 2 {
				if err := runner.rehold(ctx, report.envelope(t)); err != nil {
					t.Fatalf("handle failed forward: %v", err)
				}
			}
			if got := queuedRows(t, pool); len(got) != tc.want {
				t.Fatalf("outbox rows after two reports = %v, want %d", got, tc.want)
			}
		})
	}
}
