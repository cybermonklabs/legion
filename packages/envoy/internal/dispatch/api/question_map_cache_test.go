package api

import (
	"net/http"
	"testing"
)

// TestASourcesQuestionMapIsKeptByTheBrowserForAMinute: a page reads the question map of an ask's,
// a comment's or a message's text once, when the text mounts, and then reads the map of the
// document that text belongs to (`kind=artifact`), which is the read an event refreshes. A page
// loaded from a build before cybermonklabs/legion#6273 reads every source map it holds again on
// each document version and each ask event anywhere, so a source read answers
// `Cache-Control: private, max-age=60` and the browser answers those repeats from its own cache for
// a minute. The document read carries no cache header, so a new question block reaches the page on
// the event that announces it, and neither does a refusal, which no browser keeps.
func TestASourcesQuestionMapIsKeptByTheBrowserForAMinute(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "QMC", "A spec with a question", "# Spec\n\nA passage.")
	// The settlement the create path queues would write the spec over the version seeded below;
	// TestTheQuestionMapRouteAnswersEverySourceKind says why.
	awaitSettled(t, database, issue.PrimaryArtifactID)
	seedExec(t, database, "a version declaring a question block", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n")
	blockAsk := chosenID("fa000001", 1)
	seedExec(t, database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, idPrefixAuthor, issue.PrimaryArtifactID)
	seedAskOpenedEvent(t, database, issue.Key, blockAsk)
	comment := chosenID("fc000001", 1)
	seedExec(t, database, "a comment of the issue", `
		insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A remark.')
	`, comment, issue.Key, idPrefixAuthor)
	message := chosenID("fd000001", 1)
	seedExec(t, database, "a message of the issue", `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A note.')
	`, message, issue.Key, idPrefixAuthor)

	for _, read := range []struct {
		kind, id, cacheControl string
	}{
		{"ask", blockAsk, "private, max-age=60"},
		{"comment", comment, "private, max-age=60"},
		{"message", message, "private, max-age=60"},
		{"artifact", issue.PrimaryArtifactID, ""},
	} {
		answer := dispatchRequest(t, handler, http.MethodGet,
			"/api/v1/references/questions?kind="+read.kind+"&id="+read.id, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("the question map of %s %s: status=%d body=%s, want 200", read.kind, read.id, answer.Code, answer.Body.String())
		}
		if got := answer.Header().Get("Cache-Control"); got != read.cacheControl {
			t.Errorf("the question map of %s %s: Cache-Control=%q, want %q", read.kind, read.id, got, read.cacheControl)
		}
	}

	direct := chosenID("fe000001", 1)
	seedExec(t, database, "a direct message", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Where is the dashboard?', 'session:s1')
	`, direct, idPrefixAuthor)
	refused := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references/questions?kind=message&id="+direct, nil, "alice")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("the question map of a message on no document: status=%d body=%s, want 404", refused.Code, refused.Body.String())
	}
	if got := refused.Header().Get("Cache-Control"); got != "" {
		t.Errorf("the 404 of a message on no document: Cache-Control=%q, want none", got)
	}
}
