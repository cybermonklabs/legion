package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAnExceptionForAnUnsupportedNoticeDoesNotRehold(t *testing.T) {
	t.Parallel()
	runner := outbox{dispatchProject: "LEGION", project: "legion"}
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{"pull-request-missing", true},
		{"resting-root", false},
		{"retro-held", false},
		{"unsupported-notice", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			notice, ok, err := runner.exceptionNotice(t.Context(), listenerwire.RoleLaneException{
				OriginalTopic:  "notifications.role.LEGION.legion-legion-legion-1-architect",
				DedupeKey:      "legion-outbox:9",
				PayloadSummary: tc.kind + " on LEGION-1",
				Payload:        `{"kind":"` + tc.kind + `","reason":"no pull request"}`,
			})
			if err != nil {
				t.Fatalf("read the exception for %q: %v", tc.kind, err)
			}
			if ok != tc.want {
				t.Fatalf("accepted notice %q for re-hold = %t, want %t", tc.kind, ok, tc.want)
			}
			if ok && (notice.key != "legion-outbox:9" || notice.issue != "LEGION-1" || string(notice.notice.Kind) != tc.kind) {
				t.Fatalf("read notice %+v, want %s for LEGION-1 under legion-outbox:9", notice, tc.kind)
			}
		})
	}
}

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
