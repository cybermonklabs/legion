//go:build testhooks

package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The ask repair opens no ask of a document a database holds marked deleted: an issue reopened
// once, an ask of a marked document and one of a live document each left withdrawn as an earlier
// release's close leaves one. The repair, run for the issue through its test hook, opens the live
// document's ask and answers it, leaves the marked document's closed, and its candidates name the
// issue no more.
func TestTheAskRepairOpensNoAskOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "RPAR", "A repair and a deleted document", "The spec.\n").Key
	setIssueStatus(t, handler, issue, "done")
	setIssueStatus(t, handler, issue, "backlog")
	design := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("repaired_q", "Which store keeps the repaired records?"))).Artifact
	live := uploadDocument(t, handler, "/api/v1/issues/"+issue, "live.md", documentOf("The live notes",
		askBlockText("control_q", "Which store keeps the control records?"))).Artifact
	awaitSettled(t, database, design.ID, live.ID)
	repaired := requireBlockAsk(t, handler, issue, design.ID, "repaired_q")
	control := requireBlockAsk(t, handler, issue, live.ID, "control_q")
	markDeleted(t, database, design.ID, 1)
	withdrawByHand(t, database, repaired, issue)
	withdrawByHand(t, database, control, issue)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/_test/ask-repair", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/issues/{key}/_test/ask-repair: status=%d body=%s", response.Code, response.Body.String())
	}
	if opened := decodeBody[askRepairHookAnswer](t, response).Opened; !slices.Equal(opened, []string{control}) {
		t.Fatalf("the repair opened %v, want the live document's ask %s alone", opened, control)
	}
	requireAskReads(t, handler, control, "the live document's ask", "open", "")
	requireAskReads(t, handler, repaired, "the marked document's ask", "resolved", model.AskResolutionWithdrawn)
	var candidates []string
	var began time.Time
	if err := database.Pool.QueryRow(context.Background(), issueAskRepairCandidates, nil, nil).Scan(&began, &candidates); err != nil {
		t.Fatalf("list the repair's candidates: %v", err)
	}
	if slices.Contains(candidates, issue) {
		t.Fatalf("the repair's candidates %v name %s, whose one withdrawn ask is the marked document's", candidates, issue)
	}
}
