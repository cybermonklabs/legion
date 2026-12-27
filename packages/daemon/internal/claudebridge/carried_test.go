package claudebridge

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestATurnAnInboxLineStartedReportsTheDeliveryItCarried(t *testing.T) {
	t.Parallel()
	r := newReportingRig(t, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(map[string]string{
		"id": "asked", "content": "background-first failure runs-529 completed", "carried": "outbox:42",
	})
	r.expect("agent_start", nil)
	r.release("background")
	if report := r.reported(); !report.Unprompted || report.Sequence != 1 || report.Outcome != claim.TurnRefused ||
		report.HTTPStatus != 529 || report.Carried != "" || !strings.Contains(report.Message, "background-provider-failure") {
		t.Fatalf("the unrelated failure report = %+v, want the background refusal with no carried delivery", report)
	}
	r.release("own")
	inbox.deliveryAnswer("asked", "", "")
	r.untilTurnEnds()
	if report := r.reported(); !report.Unprompted || report.Sequence != 2 || report.Outcome != claim.TurnRefused ||
		report.HTTPStatus != 529 || report.Carried != "outbox:42" {
		t.Fatalf("the task's failure report = %+v, want its refusal with carried delivery outbox:42", report)
	}
	if input := r.recorded(); strings.Contains(input, "outbox:42") {
		t.Fatalf("the recovered delivery ID reached Claude Code stdin: %s", input)
	}

	inbox.person("another", "person-message", "api-error-529 unrelated input")
	r.expect("agent_start", nil)
	inbox.deliveryAnswer("another", "", "")
	r.untilTurnEnds()
	if report := r.reported(); !report.Unprompted || report.Sequence != 3 || report.Outcome != claim.TurnRefused ||
		report.HTTPStatus != 529 || report.Carried != "" {
		t.Fatalf("the user's failure report = %+v, want an unprompted refusal without a carried delivery", report)
	}
}

func TestCarriedDeliveryFollowsTheNativeResultSelectedForTheTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, firstCarried, nextCarried string
		wantCarried                     string
	}{
		{name: "queued_recovery_owns_its_refusal", nextCarried: "outbox:42", wantCarried: "outbox:42"},
		{name: "queued_user_does_not_inherit_the_recovery_id", firstCarried: "outbox:42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReportingRig(t, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(map[string]string{"id": "first", "content": "wait first-result", "carried": tc.firstCarried})
			r.expect("agent_start", nil)
			inbox.writeLine(map[string]string{"id": "next", "content": "api-error-529 last input", "carried": tc.nextCarried})
			r.logged("Envoy delivery next waits for the next step")
			r.release("first-result")
			inbox.deliveryAnswer("first", "", "")
			inbox.deliveryAnswer("next", "", "")
			r.untilTurnEnds()
			if report := r.reported(); !report.Unprompted || report.Sequence != 1 || report.Outcome != claim.TurnRefused ||
				report.HTTPStatus != 529 || report.Carried != tc.wantCarried {
				t.Fatalf("the turn report = %+v, want the last input's refusal with carried %q", report, tc.wantCarried)
			}
		})
	}
}
