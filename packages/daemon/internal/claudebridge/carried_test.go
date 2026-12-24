package claudebridge

import (
	"encoding/json"
	"testing"
)

func TestATurnAnInboxLineStartedReportsTheDeliveryItCarried(t *testing.T) {
	b := identityBridge()
	reports := identityReports(t, b)
	for _, tc := range []struct {
		id, carried string
	}{
		{"asked", "outbox:42"},
		{"another", ""},
	} {
		answer := make(chan InboxAnswer, 2)
		b.deliver(delivery{id: tc.id, content: "same text", carried: tc.carried, answer: answer})
		var in struct {
			UUID string `json:"uuid"`
		}
		if len(b.toClaude.pending) == 0 {
			t.Fatalf("the line %s wrote nothing to Claude Code", tc.id)
		}
		if err := json.Unmarshal(b.toClaude.pending[len(b.toClaude.pending)-1].data, &in); err != nil {
			t.Fatal(err)
		}
		identityEcho(b, in.UUID)
		identityAnswer(t, answer, true)
		identityOwnResult(b, in.UUID)
		report := identityReport(t, reports)
		if !report.Unprompted || report.Carried != tc.carried {
			t.Fatalf("the turn the line %s started is reported %+v, want unprompted and carried %q", tc.id, report, tc.carried)
		}
	}
}
