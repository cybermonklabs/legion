package api

// rls_ask_anchor_scope_test.go holds why an ask event's scope_artifact_id needs no mask: an issue's
// ask is anchored only to a document of its own issue (loadAnchorArtifact, issueAnchorArtifactQuery),
// so the document an ask's scope names is one every reader of the ask already sees.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnIssueAskAnchoredToAnotherIssuesDocumentIsRefusedAsAMissingOne: alice owns PUBA and PRIV,
// and PRIV is private, so bob, a full member no access list names, sees PUBA alone. PUBA-1's and
// PRIV-1's specs both hold the words "quiet harbor". An ask on PUBA-1 anchored to that quote in
// PRIV-1's spec is refused as an ask anchored to a document no row holds is refused, 404, for
// alice, who sees PRIV-1's spec, and for bob, who does not, and it stores no ask. The control: the
// same ask anchored to PUBA-1's own spec is taken (201), and its anchor names that spec.
func TestAnIssueAskAnchoredToAnotherIssuesDocumentIsRefusedAsAMissingOne(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	const spec = "# Spec\n\nThe quiet harbor.\n"
	own := qmCreateIssue(t, handler, database, "PUBA", "The asking issue", spec)
	other := qmCreateIssue(t, handler, database, "PRIV", "The other issue", spec)
	makeRLSPrivate(t, database, deps.Events, "PRIV")
	if hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+other.Key, nil, "bob"); hidden.Code != http.StatusNotFound {
		t.Fatalf("bob reads %s %d once PRIV is private, want 404: the row proves nothing", other.Key, hidden.Code)
	}

	ask := func(login, question, document string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+own.Key+"/asks", map[string]any{
			"question": question,
			"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			"anchor":   map[string]string{"artifact": document, "quote": "quiet harbor"},
		}, login)
	}
	stored := func(question string) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where question = $1`, question).Scan(&count); err != nil {
			t.Fatalf("count the asks that ask %q: %v", question, err)
		}
		return count
	}

	for _, login := range []string{"alice", "bob"} {
		missing := ask(login, "Anchored nowhere, by "+login+"?", uuid.NewString())
		if missing.Code != http.StatusNotFound {
			t.Fatalf("%s's ask on %s anchored to a document no row holds: status=%d body=%s, want 404: the row proves nothing",
				login, own.Key, missing.Code, missing.Body.String())
		}
		question := "Anchored in " + other.Key + "'s spec, by " + login + "?"
		refused := ask(login, question, other.PrimaryArtifactID)
		if refused.Code != missing.Code || responseCode(t, refused) != responseCode(t, missing) {
			t.Errorf("%s's ask on %s anchored to %s's spec: status=%d body=%s, want what an anchor to a document no row holds answers: status=%d body=%s",
				login, own.Key, other.Key, refused.Code, refused.Body.String(), missing.Code, missing.Body.String())
		}
		if count := stored(question); count != 0 {
			t.Errorf("%s's refused ask on %s anchored to %s's spec stored %d asks, want none", login, own.Key, other.Key, count)
		}

		taken := ask(login, "Anchored in "+own.Key+"'s spec, by "+login+"?", own.PrimaryArtifactID)
		if taken.Code != http.StatusCreated {
			t.Errorf("control: %s's ask on %s anchored to its own spec: status=%d body=%s, want 201", login, own.Key, taken.Code, taken.Body.String())
			continue
		}
		if anchor := decodeBody[model.Ask](t, taken).Anchor; anchor == nil || anchor.ArtifactID != own.PrimaryArtifactID {
			t.Errorf("control: %s's ask on %s anchored to its own spec stored the anchor %+v, want one naming %s", login, own.Key, anchor, own.PrimaryArtifactID)
		}
	}
}
