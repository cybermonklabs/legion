package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPreventedByAppendedWhileItsChecksDocumentIsRetiredIsNotLeftStanding retires the document of
// a check of another issue in a transaction held open, appends a prevented_by from a risk to that
// check through the pointer route meanwhile, and then commits the retirement. A retired document's
// checks are run by nobody, so no prevented_by may point at one (spec requirement r-constraint-risk):
// whichever write commits second must see the other, and the risk must hold no prevented_by to the
// check once both are done. The pointer route takes the check document's owner lock before reading
// its retirement. Without that lock, the append could read the document standing while retirement
// reads no tuple, and both writes could commit with a tuple pointing at a retired check.
func TestAPreventedByAppendedWhileItsChecksDocumentIsRetiredIsNotLeftStanding(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	ctx := context.Background()
	premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	written := rig.post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A job runs twice.", "early_warning": "Two drainers.", "prevention": "One drainer.",
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", written.Code, written.Body.String())
	}
	risk := decodeBody[riskWritten](t, written)
	document := rig.otherIssueDocumentID
	appendHandler, appendPID := oneConnectionHandler(t, rig.deps)
	appending := rig.reasoningRig
	appending.handler = appendHandler

	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := docs.RetireDocument(ctx, tx, testRetirements, document, model.Actor{Kind: "user", ID: "alice"},
		"The test retires the document that holds the check."); err != nil {
		t.Fatalf("retire %s: %v", document, err)
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- appending.post(nodePath(risk.Address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": "append", "to": rig.otherIssueCheck,
		}, "alice")
	}()
	// The append's own backend, not a settlement or another session queued behind the retirement,
	// is the one whose queue entry shows the append was held by the retirement's transaction.
	// WaitForQueuedBehind counts any lock that transaction holds, so it does not name which one.
	appended, early := storetest.WaitForQueuedBehind(t, tx, appendPID, answered)
	if early {
		t.Errorf("the append to %s answered %d %s while the retirement of its check's document was still open, want it held behind the retirement until its commit",
			rig.otherIssueCheck, appended.Code, appended.Body.String())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	if appended == nil {
		appended = testwait.Receive(t, "the append to "+rig.otherIssueCheck+" to answer after the retirement's commit", answered)
	}
	t.Logf("the append to %s while its document was being retired: status=%d body=%s",
		rig.otherIssueCheck, appended.Code, appended.Body.String())

	if held := rig.current(graphstore.KindRisk, risk.ID, graphstore.TuplePreventedBy); len(held) != 0 {
		t.Errorf("after the retirement of %s committed, the risk %s is prevented by %v, a check of a retired document "+
			"(the append answered %d)", document, risk.Address, held, appended.Code)
	}
}
