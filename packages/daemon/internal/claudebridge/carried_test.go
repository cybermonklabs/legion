package claudebridge

import (
	"encoding/json"
	"testing"
)

// The turn an inbox line that names an answered task's delivery (InboxDelivery.Carried) starts is
// reported with that delivery as Carried, so a refusal of that turn alone takes the task back at
// the daemon (supervise's askTakeBack). The next turn, started by a line of another input that
// names nothing, reports no Carried. Its plant (prs1-plant-bridge-carried.patch, run off-box): the
// bridge does not keep the line's delivery for its turn, under which the first report names none.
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
