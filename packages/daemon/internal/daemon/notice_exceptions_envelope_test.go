package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rehold reads the listener's exception envelope with encoding/json into the three members it
// needs (event_id, source and payload), so the `role` field an envelope may carry (the role a
// message Dispatch's API sent for a route to a role was sent for) and the holder epoch a role
// frame carries - `holder_epoch` alone, or beside the `holder_generation` a role lease's writer
// adds (the pair) - are ignored: each report is answered as the same report without them, and
// rehold orders no epochs. No row reaches the outbox's database: a report from another source is
// refused naming the event, one naming a reason this daemon does not know is logged with that
// reason, and a report of a publish the listener refused for want of a holder is logged at debug.
func TestReholdReadsAnExceptionEnvelopeThatCarriesTheRoleFieldAsWithoutIt(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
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
	}{
		{name: "a report from another source", report: report("delivery_failed"), source: "agent", wantErr: `envelope "evt-role-field" from source "agent"`},
		{name: "a reason this daemon does not know", report: report("a_later_reason"), wantLog: "reason=a_later_reason"},
		{name: "a publish the listener refused for want of a holder", report: report("unclaimed"), wantLog: "outbox notice not re-held: the listener refused its publish"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(extra map[string]any) (refusal, logged string) {
				var lines bytes.Buffer
				log := slog.New(slog.NewTextHandler(&lines, &slog.HandlerOptions{
					Level: slog.LevelDebug,
					// The time differs between two reads; everything else the line says must not.
					ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
						if attr.Key == slog.TimeKey && len(groups) == 0 {
							return slog.Attr{}
						}
						return attr
					},
				}))
				runner := &outbox{log: log, dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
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
				return refusal, lines.String()
			}

			refusal, logged := read(nil)
			if !strings.Contains(refusal, tc.wantErr) || (tc.wantErr == "" && refusal != "") {
				t.Fatalf("rehold of the envelope without the field = %q, want a refusal naming %q", refusal, tc.wantErr)
			}
			if !strings.Contains(logged, tc.wantLog) {
				t.Fatalf("rehold of the envelope without the field logged %q, want %q", logged, tc.wantLog)
			}
			for field, extra := range map[string]map[string]any{
				"role":                            {"role": "legion-legion-legion-1-architect"},
				"the holder epoch alone":          {"holder_epoch": int64(1794992400000000)},
				"the holder epoch and generation": {"holder_epoch": int64(1794992400000000), "holder_generation": 3},
			} {
				refusalWith, loggedWith := read(extra)
				if refusalWith != refusal || loggedWith != logged {
					t.Fatalf("rehold of the envelope with %s = %q, logging %q; want %q, logging %q, as without it", field, refusalWith, loggedWith, refusal, logged)
				}
			}
		})
	}
}
