package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// forgetListAnswersPath is the list answers' forget hook at its /api/v1 path.
const forgetListAnswersPath = "/api/v1/artifacts/_test/list-answers/forget"

// Two rows of the browser harness that each start from one corpus put back by SQL, and each add
// as many events to the same issue, read that issue's activity feed at the one created_at and the
// one last_seq its validator hashes (eventFeedETag). The second read is then written the bytes the
// first read kept, which hold the first row's event and not its own; after the forget hook, the
// same read is made again and holds the second row's event alone.
//
// The restore here puts back what the feed is made of - the issue's events and its last_seq - by
// SQL, as the harness's restore puts back every table (packages/dispatch/e2e/corpus-snapshot.ts);
// the first row's comment row stays, which no read of the feed reads. The read before the forget
// is the control: without it, the stale bytes this hook exists for are never shown to be there.
func TestARestoredIssuesFeedIsReadFreshOnlyOnceItsKeptAnswersAreForgotten(t *testing.T) {
	t.Parallel()
	// A settlement of the issue's spec appends events of its own; a delay no test run reaches
	// keeps the two rows' event counts the same.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RESTOR", "A feed put back by SQL", "")
	feed := "/api/v1/issues/" + issue.Key + "/events"
	before := issueLastSeq(t, database, issue.Key)

	const first, second = "The first row's comment", "The second row's comment"
	createReferenceAPIComment(t, handler, issue.Key, first)
	firstRead := listRead(t, handler, feed, listReadOptions{trees: true})
	firstETag := listETagOf(t, firstRead, "the first row's read of the feed")
	if !strings.Contains(firstRead.Body.String(), first) {
		t.Fatalf("the first row's read of the feed answers %s, want %q in it", firstRead.Body.String(), first)
	}
	firstSeq := issueLastSeq(t, database, issue.Key)

	for _, statement := range []string{
		`delete from events where issue_key = $1 and seq > $2`,
		`update issues set last_seq = $2 where key = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, issue.Key, before); err != nil {
			t.Fatalf("put the feed back to sequence %d (%s): %v", before, statement, err)
		}
	}

	createReferenceAPIComment(t, handler, issue.Key, second)
	if seq := issueLastSeq(t, database, issue.Key); seq != firstSeq {
		t.Fatalf("the two rows' feeds stand at sequences %d and %d: this case needs the one sequence", firstSeq, seq)
	}

	answered := served.listAnswers.answered()
	stale := listRead(t, handler, feed, listReadOptions{trees: true})
	if got := listETagOf(t, stale, "the second row's read before the forget"); got != firstETag {
		t.Fatalf("the second row's read answers the ETag %s, want the %s of the first row's: the two histories no longer meet", got, firstETag)
	}
	if body := stale.Body.String(); !strings.Contains(body, first) || strings.Contains(body, second) {
		t.Fatalf("the second row's read before the forget answers %s, want the first row's kept bytes: %q in it and %q not", body, first, second)
	}
	if written := served.listAnswers.answered() - answered; written != 1 {
		t.Errorf("the cache wrote %d answers over the read before the forget, want the 1 it kept", written)
	}

	if response := dispatchRequest(t, handler, http.MethodPost, forgetListAnswersPath, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the forget hook: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	answered = served.listAnswers.answered()
	fresh := listRead(t, handler, feed, listReadOptions{trees: true})
	listETagOf(t, fresh, "the second row's read after the forget")
	if body := fresh.Body.String(); !strings.Contains(body, second) || strings.Contains(body, first) {
		t.Errorf("the second row's read after the forget answers %s, want its own event: %q in it and %q not", body, second, first)
	}
	if written := served.listAnswers.answered() - answered; written != 0 {
		t.Errorf("the cache wrote %d answers over the read after the forget, want none: it was to keep nothing", written)
	}
}

// The list answers' forget hook is a test hook: a server without Deps.TestHooksEnabled mounts it
// at neither its /api/v1 path nor its /api/v2/_test path.
func TestTheListAnswersForgetHookIsGatedByTestHooksEnabled(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, path := range []string{forgetListAnswersPath, testHookV2Pattern(forgetListAnswersPath)} {
		if response := dispatchRequest(t, handler, http.MethodPost, path, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("POST %s without TestHooksEnabled: status=%d, want %d", path, response.Code, http.StatusNotFound)
		}
	}
}
