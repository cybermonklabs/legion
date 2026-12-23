package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A role lane's name has two forms while every reader takes both (dispatch://INFRA-3862): the old
// form names the role alone, notifications.role.<role>, and the new one its project first,
// notifications.role.<PROJECT>.<role>. The listener reports a failed forward on the lane's own
// name under notifications.envoy.exceptions., so the daemon hears and reads a report of either.

// A report on an architect's lane in the new form is this daemon's only under its own Dispatch
// project: the same role token under another project, or under no project, is another lane's, and
// changes nothing, as a report of another project's architect in the old form changes nothing.
//
// Negative control, run when this was written: drop the project check from exceptionNotice; the
// rows under OTHER and under _ queue the notice.
func TestANewFormReportOnAnotherProjectsLaneChangesNothing(t *testing.T) {
	t.Parallel()
	notice := record.Notice{Kind: "pull-request-missing", Role: "architect", Reason: "no pull request"}
	for _, topic := range []string{
		"notifications.role.OTHER.legion-legion-legion-1-architect",
		"notifications.role._.legion-legion-legion-1-architect",
		"notifications.role.LEGION.legion-other-legion-1-architect",
	} {
		t.Run(topic, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			report := laneReport{"evt-exception", "delivery_failed", topic, "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}
			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			if got := queuedNotices(t, pool); len(got) != 0 {
				t.Fatalf("queued %v, want nothing", got)
			}
		})
	}
}

// A report on the lane of a role whose name ends in `-architect`, as a role of an owner's plan may
// be named, is no architect's in either form of the lane's name: its token ends as an architect's
// does, but the agent it names is `x-architect` (claim.Token.Cut), so the report changes nothing.
//
// Negative control, run when this was written: read the token as an architect's by its last word,
// `-architect`, in exceptionNotice; both rows queue the notice again.
func TestAReportOnTheLaneOfARoleNamedLikeAnArchitectChangesNothing(t *testing.T) {
	t.Parallel()
	notice := record.Notice{Kind: "pull-request-missing", Role: "architect", Reason: "no pull request"}
	for _, topic := range []string{
		"notifications.role.LEGION.legion-legion-legion-1-x-architect",
		"notifications.role.legion-legion-legion-1-x-architect",
	} {
		t.Run(topic, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			report := laneReport{"evt-exception", "delivery_failed", topic, "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}
			if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
			if got := queuedNotices(t, pool); len(got) != 0 {
				t.Fatalf("queued %v, want nothing", got)
			}
		})
	}
}
