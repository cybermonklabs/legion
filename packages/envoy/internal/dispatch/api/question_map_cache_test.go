package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestASourcesQuestionMapIsKeptByTheBrowserForAMinute: a page reads the question map of an ask's,
// a comment's or a message's text once, when the text mounts, and then reads the map of the
// document that text belongs to (`kind=artifact`), which is the read an event refreshes. A page
// loaded from a build before cybermonklabs/legion#6273 reads every source map it holds again on
// each document version and each ask event anywhere, so a source read answers
// `Cache-Control: private, max-age=60` and the browser answers those repeats from its own cache for
// a minute. The answer depends on who asks - a caller who may not see the document is answered 404,
// and the map leaves out the asks the caller may not see - so a cached source map says
// `Vary: Cookie`, and a person who signs in after another on the same browser is never handed the
// other's map. The document read carries no cache header, so a new question block reaches the page
// on the event that announces it, and neither does a refusal, which no browser keeps.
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
		variesOnCookie         bool
	}{
		{"ask", blockAsk, "private, max-age=60", true},
		{"comment", comment, "private, max-age=60", true},
		{"message", message, "private, max-age=60", true},
		{"artifact", issue.PrimaryArtifactID, "", false},
	} {
		answer := dispatchRequest(t, handler, http.MethodGet,
			"/api/v1/references/questions?kind="+read.kind+"&id="+read.id, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("the question map of %s %s: status=%d body=%s, want 200", read.kind, read.id, answer.Code, answer.Body.String())
		}
		if got := answer.Header().Get("Cache-Control"); got != read.cacheControl {
			t.Errorf("the question map of %s %s: Cache-Control=%q, want %q", read.kind, read.id, got, read.cacheControl)
		}
		if got := variesOnCookie(answer.Header()); got != read.variesOnCookie {
			t.Errorf("the question map of %s %s: Vary=%q names Cookie=%v, want %v", read.kind, read.id, answer.Header().Values("Vary"), got, read.variesOnCookie)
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
	if variesOnCookie(refused.Header()) {
		t.Errorf("the 404 of a message on no document: Vary=%q names Cookie, want it not named", refused.Header().Values("Vary"))
	}
}

// variesOnCookie reports whether a Vary field line of header names Cookie, however many lines
// the answer spells its Vary over.
func variesOnCookie(header http.Header) bool {
	for _, line := range header.Values("Vary") {
		for field := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.TrimSpace(field), "Cookie") {
				return true
			}
		}
	}
	return false
}
