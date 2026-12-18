package intake

import (
	"encoding/json"
	"testing"
	"time"
)

// reportJSON is one envelope on the project's report subject as Envoy stores a report: source, the
// report's dedupe key, the key the sender gave its message (source_dedupe_key, left out where it is
// empty), a text payload, and issued_at at.
func reportJSON(t *testing.T, id, source, key, senderKey string, at time.Time) []byte {
	t.Helper()
	envelope := map[string]any{
		"event_id":        id,
		"source":          source,
		"source_event_id": "the-message-the-report-is-about",
		"topic":           noticeReportSubject("LEGION"),
		"dedupe_key":      key,
		"issued_at":       at.UnixMilli(),
		"payload_summary": "a report from Envoy",
		"payload":         "Session ses_x, which holds role legion-legion-LEGION-1-architect, took a message that you published to the role.",
		"trace_id":        "trace-1",
	}
	if senderKey != "" {
		envelope["source_dedupe_key"] = senderKey
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestEnvoysReportOfADaemonsNoticeDecodesToANoticeReport: a message on the project's report
// subject (noticeReportSubject, notifications.legion.<project>.reports, which only a listener may
// publish) is Envoy's dead letter or receipt of a notice the daemon published, a NoticeReport
// naming the role the copy was kept or forwarded for, the key the daemon published under, and the
// report's time; its payload is text, which no other durable subject's check takes. Anything else
// there is no fact and no poison: a report of another project's role, one with no
// source_dedupe_key (an older listener's), a message of another source, and one under no report
// key. A report dated after the daemon's clock reads as now.
func TestEnvoysReportOfADaemonsNoticeDecodesToANoticeReport(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const architect, controller = "legion-legion-LEGION-1-architect", "legion-legion-controller"
	subject := noticeReportSubject("LEGION")
	if subject != "notifications.legion.LEGION.reports" {
		t.Fatalf("the daemon's report subject is %q, want the project's report subject notifications.legion.LEGION.reports", subject)
	}
	for _, row := range []struct {
		name string
		data []byte
		want Fact
	}{
		{"a dead letter of the recipient's copy", reportJSON(t, "letter-1", "envoy", "envoy.dead-letter."+architect+".7", "legion-outbox:13", at),
			NoticeReport{Kind: NoticeReportExpired, Role: architect, Key: "legion-outbox:13", At: at, Report: "letter-1"}},
		{"a receipt of the controller's copy", reportJSON(t, "receipt-1", "envoy", "envoy.receipt."+controller+".publish.legion-outbox:14.notifications.agent.ses_c", "legion-outbox:14", at),
			NoticeReport{Kind: NoticeReportTaken, Role: controller, Key: "legion-outbox:14", At: at, Report: "receipt-1"}},
		{"control: another project's role", reportJSON(t, "letter-2", "envoy", "envoy.dead-letter.legion-bet-BET-1-architect.7", "legion-outbox:13", at), nil},
		{"control: a report with no source_dedupe_key", reportJSON(t, "letter-3", "envoy", "envoy.dead-letter."+architect+".7", "", at), nil},
		{"control: a message of another source", reportJSON(t, "send-1", "agent", "envoy.receipt."+architect+".m", "legion-outbox:13", at), nil},
		{"control: a message under no report key", reportJSON(t, "send-2", "envoy", "publish.something", "legion-outbox:13", at), nil},
		{"control: a report key that names no role", reportJSON(t, "letter-4", "envoy", "envoy.dead-letter.", "legion-outbox:13", at), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			decoded, err := decodeMessage(subject, "LEGION", nil, nil, row.data, nil)
			if err != nil {
				t.Fatalf("decode the report: %v, want no poison", err)
			}
			if decoded.Fact != row.want {
				t.Fatalf("decoded %#v, want %#v", decoded.Fact, row.want)
			}
		})
	}
	t.Run("a report dated after the daemon's clock reads as now", func(t *testing.T) {
		t.Parallel()
		before := time.Now().UTC()
		decoded, err := decodeMessage(subject, "LEGION", nil, nil,
			reportJSON(t, "letter-late", "envoy", "envoy.dead-letter."+architect+".7", "legion-outbox:13", time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)), nil)
		if err != nil {
			t.Fatalf("decode the report: %v", err)
		}
		report, ok := decoded.Fact.(NoticeReport)
		if !ok || report.At.Before(before) || report.At.After(time.Now().UTC()) {
			t.Fatalf("decoded %#v, want a report dated now", decoded.Fact)
		}
	})
}
