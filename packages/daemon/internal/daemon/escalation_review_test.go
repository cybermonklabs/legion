package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheDaemonRefusesToAskAPersonForAnArchitect(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"direct", "held"} {
		t.Run(mode, func(t *testing.T) {
			r := newEscalationRig(t)
			issue := retroRunningTree()
			if mode == "held" {
				issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Implementing}
			}
			grant := r.architect(issue)
			var answer string
			if mode == "direct" {
				answer = r.direct(grant, escalationRequestID, "person", http.StatusBadRequest).Body.String()
			} else {
				answer = r.post("/legion/v1/phase/retry", map[string]string{
					"grantId": grant, "issue": issue.Key, "decision": "escalate", "to": "person", "requestId": escalationRequestID,
				}, http.StatusBadRequest).Body.String()
			}
			if !strings.Contains(answer, "open a Dispatch ask") {
				t.Errorf("person refusal = %s; want guidance to open an architect-owned Dispatch ask", answer)
			}
			if rows := outboxRows(t, r.runner.pool); rows != 0 {
				t.Fatalf("attempt to ask a person queued %d rows; want none", rows)
			}
		})
	}
}

func TestAHeldEscalationDeduplicatesTheCallRatherThanTheHold(t *testing.T) {
	t.Parallel()
	board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
	r := newEscalationRigOn(t, board)
	root := retroRunningTree()
	r.architect(root)
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-209", &root.Key, "V"
	child.Phase, child.Hold = phase.Held, &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
	board.record(root)
	board.record(child)
	grant := r.architect(child)
	call := func(id, reason string) {
		t.Helper()
		r.post("/legion/v1/phase/retry", map[string]string{
			"grantId": grant, "issue": child.Key, "decision": "escalate", "to": "parent", "requestId": id, "reason": reason,
		}, http.StatusAccepted)
	}
	call(escalationRequestID, "the runner has no network access")
	call(escalationRequestID, "the runner has no network access")
	call("e07dc401-c0ae-4d7d-8e65-6d7cd0ae2f9f", "the replacement runner has no workspace")
	var parentRows []record.Notice
	for _, row := range r.rows(record.OutboxKindNotice) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		if notice := payload.(record.Notice); notice.Kind == record.ParentEscalationNotice {
			parentRows = append(parentRows, notice)
		}
	}
	if len(parentRows) != 2 || !strings.Contains(parentRows[0].Reason, "the runner has no network access") ||
		!strings.Contains(parentRows[1].Reason, "the replacement runner has no workspace") {
		t.Fatalf("got parent notices %+v; want one for each call with distinct evidence", parentRows)
	}
	r.assertNoControllerCopy()
}
