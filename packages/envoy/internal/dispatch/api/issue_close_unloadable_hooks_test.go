//go:build testhooks

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestClosingAnIssueWithAnUnloadableDocumentWithdrawsItsAsksAndReopeningRestoresThem(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, pastTheRun)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closing beside an unloadable document", "Context\n")
	uploaded := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "Notes\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	plainAsk := createSessionAsk(t, f.handler, issue.Key, "Which region?")

	if corrupted := makeDocumentUnloadable(t, f, notes); corrupted != 1 {
		t.Fatalf("the notes hold %d stored updates, want the upload's one", corrupted)
	}

	handled := handledIssueWakes(t, f, issue.Key)
	closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	awaitIssueWake(t, f, issue.Key, handled)
	requireWithdrawn(t, f.handler, issue.Key, plainAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})
	handled = handledIssueWakes(t, f, issue.Key)
	reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen beside the unloadable notes: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	awaitIssueWake(t, f, issue.Key, handled)
	if got := readBlockAsk(t, f.handler, plainAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the reopen = %s %#v, want open with no record", plainAsk, got.State, got.Resolution)
	}

	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	if repair := repairNow(t, f); repair.Withdrawn != 1 {
		t.Fatalf("repair of the closed issue = %+v, want its plain ask withdrawn", repair)
	}
	requireWithdrawn(t, f.handler, issue.Key, plainAsk, closer)
	reopenWithoutRestoring(t, f, issue.Key, "todo", repairActor("session-older-reopener"))
	if repair := repairNow(t, f); repair.Restored != 1 {
		t.Fatalf("repair of the reopened issue = %+v, want its plain ask restored", repair)
	}
	if got := readBlockAsk(t, f.handler, plainAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the repair's restoration = %s %#v, want open with no record", plainAsk, got.State, got.Resolution)
	}
}
