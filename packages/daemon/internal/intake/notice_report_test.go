package intake

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func reportJSON(t *testing.T, project, id, source, key, senderKey string, at time.Time) []byte {
	t.Helper()
	envelope := map[string]any{
		"event_id":        id,
		"source":          source,
		"source_event_id": "the-message-the-report-is-about",
		"topic":           noticeReportSubject(project),
		"dedupe_key":      key,
		"issued_at":       at.UnixMilli(),
		"payload_summary": "a report from Envoy",
		"payload":         "A holder took a message that you published to the role.",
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

func TestEnvoysReportOfADaemonsNoticeDecodesToANoticeReport(t *testing.T) {
	t.Parallel()
	at := time.UnixMilli(1_800_000_000_000).UTC()
	now := at.Add(time.Minute)
	const architect, controller = "legion-legion-LEGION-1-architect", "legion-legion-controller"
	const subject = "notifications.legion.LEGION.reports"
	for _, row := range []struct {
		name string
		data []byte
		want Fact
	}{
		{"dead letter of a project-scoped role", reportJSON(t, "LEGION", "letter-1", "envoy", "envoy.dead-letter.LEGION."+architect+".7", "legion-outbox:13", at),
			NoticeReport{Kind: NoticeReportExpired, Role: architect, Key: "legion-outbox:13", At: at, Report: "letter-1"}},
		{"receipt of a project-scoped controller", reportJSON(t, "LEGION", "receipt-1", "envoy", "envoy.receipt.LEGION."+controller+".publish.legion-outbox:14:notifications.agent.ses_c", "legion-outbox:14", at),
			NoticeReport{Kind: NoticeReportTaken, Role: controller, Session: "ses_c", Key: "legion-outbox:14", At: at, Report: "receipt-1"}},
		{"bounded receipt of a project release ask", reportJSON(t, "LEGION", "receipt-bounded", "envoy", "envoy.receipt."+architect+".bounded:1800000005000:publish.legion-outbox:15:notifications.agent.ses_a", "legion-outbox:15", at),
			NoticeReport{Kind: NoticeReportTaken, Role: architect, Session: "ses_a", Key: "legion-outbox:15", At: at, Report: "receipt-bounded", TakeBefore: 1_800_000_005_000}},
		{"receipt with a malformed deadline", reportJSON(t, "LEGION", "receipt-malformed", "envoy", "envoy.receipt."+architect+".bounded:invalid:publish.legion-outbox:15:notifications.agent.ses_a", "legion-outbox:15", at), nil},
		{"a receipt without a holder-shaped suffix credits no session", reportJSON(t, "LEGION", "receipt-2", "envoy", "envoy.receipt."+architect+".event:notifications.agent.*", "legion-outbox:14", at),
			NoticeReport{Kind: NoticeReportTaken, Role: architect, Key: "legion-outbox:14", At: at, Report: "receipt-2"}},
		{"legacy role name with a report key", reportJSON(t, "LEGION", "letter-2", "envoy", "envoy.dead-letter."+architect+".7", "legion-outbox:13", at),
			NoticeReport{Kind: NoticeReportExpired, Role: architect, Key: "legion-outbox:13", At: at, Report: "letter-2"}},
		{"foreign role token", reportJSON(t, "LEGION", "letter-3", "envoy", "envoy.dead-letter.OTHER.legion-other-OTHER-1-architect.7", "legion-outbox:13", at), nil},
		{"foreign scope on a local role token", reportJSON(t, "LEGION", "letter-4", "envoy", "envoy.dead-letter.OTHER."+architect+".7", "legion-outbox:13", at), nil},
		{"foreign envelope topic on the local subject", reportJSON(t, "OTHER", "letter-5", "envoy", "envoy.dead-letter.LEGION."+architect+".7", "legion-outbox:13", at), nil},
		{"no source dedupe key", reportJSON(t, "LEGION", "letter-6", "envoy", "envoy.dead-letter."+architect+".7", "", at), nil},
		{"not from Envoy", reportJSON(t, "LEGION", "send-1", "agent", "envoy.receipt."+architect+".m", "legion-outbox:13", at), nil},
		{"not a report key", reportJSON(t, "LEGION", "send-2", "envoy", "publish.something", "legion-outbox:13", at), nil},
		{"no role", reportJSON(t, "LEGION", "letter-7", "envoy", "envoy.dead-letter.", "legion-outbox:13", at), nil},
		{"no report key suffix", reportJSON(t, "LEGION", "letter-8", "envoy", "envoy.dead-letter.LEGION."+architect+".", "legion-outbox:13", at), nil},
		{"future time bounded to intake's clock", reportJSON(t, "LEGION", "letter-late", "envoy", "envoy.dead-letter."+architect+".7", "legion-outbox:13", now.Add(time.Hour)),
			NoticeReport{Kind: NoticeReportExpired, Role: architect, Key: "legion-outbox:13", At: now, Report: "letter-late"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			decoded, err := decodeMessageWithClock(subject, "LEGION", nil, nil, row.data, nil, func() time.Time { return now })
			if err != nil {
				t.Fatalf("decode the report: %v, want no poison", err)
			}
			if decoded.Fact != row.want {
				t.Fatalf("decoded %#v, want %#v", decoded.Fact, row.want)
			}
			if want, report := row.want.(NoticeReport); report {
				if decoded.Source != "envoy" || decoded.EventID != want.Report || decoded.EnvelopeID != want.Report {
					t.Fatalf("decoded identity = %q/%q/%q, want envoy/%s/%s", decoded.Source, decoded.EventID, decoded.EnvelopeID, want.Report, want.Report)
				}
				if key, ok := IssueOf(decoded.Fact); ok {
					t.Errorf("the report names issue %q before its row is read", key)
				}
			}
		})
	}
}

func TestNoticeReportsReopenTheirFreshConsumerAtItsCursor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	const logical = "legion-go-CAPTURE-notice-reports"
	const subject = "notifications.legion.CAPTURE.reports"
	publish(t, js, subject, reportJSON(t, "CAPTURE", "old-report", "envoy", "envoy.dead-letter.CAPTURE.legion-capture-CAPTURE-1-architect.6", "legion-outbox:12", time.Now().UTC()))
	before := openIntake(t, js, pool, spec)
	physical := currentName(t, pool, logical)
	if !isFresh(logical, physical) {
		t.Fatalf("selected %q, want a fresh name of %q", physical, logical)
	}
	before.Close()

	publish(t, js, "notifications.legion.OTHER.reports", []byte(`{"event_id":"foreign"}`))
	sent := publish(t, js, subject, reportJSON(t, "CAPTURE", "report-1", "envoy",
		"envoy.dead-letter.CAPTURE.legion-capture-CAPTURE-1-architect.7", "legion-outbox:13", time.Now().UTC()))
	after := openIntake(t, js, pool, spec)
	defer after.Close()
	if got := currentName(t, pool, logical); got != physical {
		t.Fatalf("restart selected %q, want %q and its saved cursor", got, physical)
	}
	awaitWaiting(t, stream, physical, 1)
	lag := lagNamed(t, after.Lag(testwait.Context(t)), logical)
	if lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
		t.Fatalf("report lag = %+v, want the one local report that arrived while stopped", lag)
	}
	stop := runConsumers(t, after)
	defer stop()
	assertAcknowledgedThrough(t, stream, physical, sent)
	if got := storedStreamSeq(t, pool, logical); got != int64(sent.Sequence) {
		t.Fatalf("report checkpoint = %d, want the local report's sequence %d under %s", got, sent.Sequence, logical)
	}
}
