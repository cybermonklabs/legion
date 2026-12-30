package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// rehold reads the listener's exception envelope with encoding/json into the three members it
// needs (event_id, source and payload), so the `role` field an envelope may carry (the role a
// message Dispatch's API sent for a route to a role was sent for) and the `holder_epoch` a role
// frame carries are ignored: each report is answered as the same report without them. A report from
// another source and one naming a reason this daemon does not know are refused naming the event, a
// report of a publish the listener refused for want of a holder is logged at debug, and a report of
// a forward that failed queues one copy of its notice.
func TestReholdReadsAnExceptionEnvelopeThatCarriesTheRoleFieldAsWithoutIt(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect}
	topic := architectTopic(t, "LEGION-1")
	report := func(reason string) laneReport {
		return laneReport{"evt-role-field", reason, topic, "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}
	}
	for _, tc := range []struct {
		name    string
		report  laneReport
		source  string
		wantErr string
		wantLog string
		queues  []string
	}{
		{name: "a report from another source", report: report("delivery_failed"), source: "agent", wantErr: `envelope "evt-role-field" from source "agent"`},
		{name: "a reason this daemon does not know", report: report("a_later_reason"), wantErr: `exception evt-role-field names reason "a_later_reason"`},
		{name: "a publish the listener refused for want of a holder", report: report("unclaimed"), wantLog: "outbox notice not re-held: the listener refused its publish"},
		{name: "a forward that failed", report: report("delivery_failed"),
			queues: []string{`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "resends": 1, "resend_of": 7}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(extra map[string]any) (refusal, logged string, queued []string) {
				var lines bytes.Buffer
				log := slog.New(slog.NewTextHandler(&lines, &slog.HandlerOptions{
					Level: slog.LevelDebug,
					ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
						if attr.Key == slog.TimeKey && len(groups) == 0 {
							return slog.Attr{}
						}
						return attr
					},
				}))
				pool, records := isolatedOutboxPool(t), record.NewStore()
				noticeTree(t, pool, records, false)
				keptNoticeKey(t, pool, 7, time.Now().Add(-time.Minute))
				runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
				var envelope map[string]any
				if err := json.Unmarshal(tc.report.envelope(t), &envelope); err != nil {
					t.Fatalf("read the report's envelope: %v", err)
				}
				if tc.source != "" {
					envelope["source"] = tc.source
				}
				for key, value := range extra {
					envelope[key] = value
				}
				data, err := json.Marshal(envelope)
				if err != nil {
					t.Fatalf("encode the report's envelope: %v", err)
				}
				if err := runner.rehold(context.Background(), data); err != nil {
					refusal = err.Error()
				}
				return refusal, lines.String(), queuedNotices(t, pool)
			}

			refusal, logged, queued := read(nil)
			if !strings.Contains(refusal, tc.wantErr) || (tc.wantErr == "" && refusal != "") {
				t.Fatalf("rehold of the envelope without the field = %q, want a refusal naming %q", refusal, tc.wantErr)
			}
			if !strings.Contains(logged, tc.wantLog) {
				t.Fatalf("rehold of the envelope without the field logged %q, want %q", logged, tc.wantLog)
			}
			if !slices.Equal(queued, tc.queues) {
				t.Fatalf("rehold of the envelope without the field queued %v, want %v", queued, tc.queues)
			}
			for field, extra := range map[string]map[string]any{
				"role":         {"role": "legion-legion-legion-1-architect"},
				"holder_epoch": {"holder_epoch": int64(1794992400000000)},
			} {
				refusalWith, loggedWith, queuedWith := read(extra)
				if refusalWith != refusal || loggedWith != logged || !slices.Equal(queuedWith, queued) {
					t.Fatalf("rehold of the envelope with %s = %q, logging %q and queuing %v; want %q, logging %q and queuing %v, as without it",
						field, refusalWith, loggedWith, queuedWith, refusal, logged, queued)
				}
			}
		})
	}
}
