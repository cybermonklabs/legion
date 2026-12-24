package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnEscalationDeduplicatesTheCallRatherThanTheIssue(t *testing.T) {
	t.Parallel()
	board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
	r := newEscalationRigOn(t, board)
	root := retroRunningTree()
	r.architect(root)
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-209", &root.Key, "V"
	board.record(root)
	board.record(child)
	grant := r.architect(child)
	call := func(id, reason string) {
		t.Helper()
		r.post("/legion/v1/escalations", map[string]string{
			"grantId": grant, "requestId": id, "reason": reason,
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
