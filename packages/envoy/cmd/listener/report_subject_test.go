package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// receiptReports is the report subject of the rows' daemon (receiptDaemon), where the listener
// stores its receipts and the dead letters of its kept copies (bus.LegionReportSubject).
var receiptReports = bus.LegionReportSubject(strings.TrimPrefix(receiptDaemon, "legion-daemon:"))

// reportsOn is every envelope the stream holds on subject, in stream order.
func reportsOn(t *testing.T, client *bus.Client, subject string) []contracts.Envelope {
	t.Helper()
	stored, err := readStored(testwait.Context(t), client, subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	found := make([]contracts.Envelope, 0, len(stored))
	for _, message := range stored {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the message at %d on %s: %v", message.Sequence, subject, err)
		}
		found = append(found, item)
	}
	return found
}

// TestIsLegionReportSubjectNamesEveryReportSubjectAndNoOther: the publish route's test of a
// report subject (bus.IsLegionReportSubject) names a project's report subject, whatever its one
// token, a wildcard included, and no other subject: the wake and state subjects, a report subject
// with a token after it, and one whose token is empty or holds a dot.
func TestIsLegionReportSubjectNamesEveryReportSubjectAndNoOther(t *testing.T) {
	t.Parallel()
	if got := bus.LegionReportSubject("EXAMPLE"); got != "notifications.legion.EXAMPLE.reports" {
		t.Fatalf("LegionReportSubject(EXAMPLE) = %q, want notifications.legion.EXAMPLE.reports", got)
	}
	for _, subject := range []string{"notifications.legion.EXAMPLE.reports", "notifications.legion.acme.reports", "notifications.legion.*.reports"} {
		if !bus.IsLegionReportSubject(subject) {
			t.Errorf("IsLegionReportSubject(%q) = false, want true: the listener stores the receipts and dead letters of a daemon's role messages there", subject)
		}
	}
	for _, subject := range []string{"notifications.legion.reports", "notifications.legion..reports", "notifications.legion.a.b.reports",
		"notifications.legion.acme.reports.more", "notifications.legion.acme.wake", "notifications.legion.acme.state", "notifications.agent.legion-daemon:EXAMPLE"} {
		if bus.IsLegionReportSubject(subject) {
			t.Errorf("IsLegionReportSubject(%q) = true, want false: it is no report subject", subject)
		}
	}
}

// Security[untrusted-input]: the publish route refuses each project's report subject to every
// caller, under source envoy or none, and with a space after it: the listener stores there the
// receipts and dead letters of the role messages that project's daemon publishes under its own
// session, and a caller of this route chooses every field of the envelope, source envoy included.
// The stream then holds nothing on the subject. The control is the daemon's state lane, which the
// route takes.
func TestThePublishRouteRefusesEveryReportSubject(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	publish := func(topic, source string) *httptest.ResponseRecorder {
		fields := map[string]any{"topic": topic, "message": "a forged receipt"}
		if source != "" {
			fields["source"] = source
		}
		recorder, _ := publishThrough(d, messageJSON(t, fields, nil))
		return recorder
	}
	for _, subject := range []string{"notifications.legion.EXAMPLE.reports", "notifications.legion.acme.reports", "notifications.legion.*.reports"} {
		for _, topic := range []string{subject, subject + " "} {
			for _, source := range []string{"envoy", ""} {
				what := fmt.Sprintf("a publish to %q under source %q", topic, source)
				refused := publish(topic, source)
				refusal := requireRefusalNaming(t, what, refused.Code, refused.Body.String(), http.StatusBadRequest, "topic")
				if !strings.Contains(refusal.Error, "cannot publish to "+subject+";") {
					t.Errorf("%s was refused %q, want the refusal to name %s", what, refusal.Error, subject)
				}
			}
		}
		if held := reportsOn(t, client, subject); len(held) != 0 {
			t.Fatalf("after the refusals the stream holds %+v on %s, want nothing", held, subject)
		}
	}
	const stateLane = "notifications.legion.acme.state"
	if taken := publish(stateLane, "envoy"); taken.Code != http.StatusOK {
		t.Fatalf("a publish to %s: status %d body %s; want 200, the control", stateLane, taken.Code, taken.Body.String())
	}
}
