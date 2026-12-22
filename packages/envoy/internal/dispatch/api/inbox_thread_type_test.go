package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// threadTypeSeed is one of alice's Inbox threads of each item a thread starts from, each holding
// a write by somebody else that she has not read: the threads of a question, an approval request
// and an ask written as a document's ask block, a comment thread, an issue message thread and a
// direct message thread with an agent session. The issues are bob's, so no open ask among them
// waits on alice, which would list it in Waiting on you rather than as her thread.
type threadTypeSeed struct {
	*ownDismissFixture
	question, approval, decision, comment, message, agent string
}

func seedThreadTypes(t *testing.T) threadTypeSeed {
	t.Helper()
	f := newOwnDismissFixture(t)
	seed := threadTypeSeed{ownDismissFixture: f}
	seed.question = f.createAsk(t, "bob", "v1").ID
	f.seedAskWithReaderThread(t, f.issue, seed.question)

	reviewed := createInteractionIssue(t, f.handler, "TYPE", "A reviewed spec", "A spec")
	assignIssue(t, f.handler, reviewed.Key, "bob")
	seed.approval = requestApproval(t, f.handler, reviewed.PrimaryArtifactID).ID
	f.seedAskWithReaderThread(t, reviewed.Key, seed.approval)

	// An ask written as an ask block names its block and the document the block is in, which is
	// what the Inbox draws as a decision (isDecisionAsk in the web app).
	seed.decision = f.createAsk(t, "bob", "v1").ID
	seedExec(t, f.database, "attach the ask to an ask block",
		`update asks set block_id = 'ask-1', block_artifact_id = $2 where id = $1`,
		seed.decision, reviewed.PrimaryArtifactID)
	f.seedAskWithReaderThread(t, f.issue, seed.decision)

	comments := "/api/v1/issues/" + f.issue + "/comments"
	root := ownDismissComment(t, f.handler, comments, map[string]any{"body": "Ready to merge?"}, "alice")
	ownDismissComment(t, f.handler, comments, map[string]any{"body": "Checks passed.", "reply_to": root.ID}, "bob")
	seed.comment = root.ID

	messages := "/api/v1/issues/" + f.issue + "/messages"
	message := ownDismissMessage(t, f.handler, messages, map[string]any{"body": "Is the deploy window open?"}, "alice")
	ownDismissMessage(t, f.handler, messages, map[string]any{"body": "Until six.", "in_reply_to": message.ID}, "bob")
	seed.message = message.ID

	agent, _ := agentThread(t, f.handler, "btw", "Can you look at the build?", "Looking now.")
	seed.agent = agent.ID
	return seed
}

// wantTypes is each thread's kind and the ask type its row carries: an ask's thread the type of
// its ask, every other row none. An issue message's thread is a comment's: the mirror writes the
// comment of each moved post, and its thread row carries the comment's kind.
func (seed threadTypeSeed) wantTypes() map[string][2]string {
	return map[string][2]string{
		seed.question: {"ask", "question"},
		seed.approval: {"ask", "approval"},
		seed.decision: {"ask", "decision"},
		seed.comment:  {"comment", ""},
		seed.message:  {"comment", ""},
		seed.agent:    {"agent", ""},
	}
}

// threadRowsOf reads alice's threads in one state through the /api/v1 or the /api/v2 read.
func threadRowsOf(t *testing.T, handler http.Handler, route, state string) []displaymodel.MyReplyRow {
	t.Helper()
	target := route + "?kind=reply,agent&state=" + state
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if route == "/api/v2/me/threads" {
		return decodeBody[struct {
			Items []displaymodel.MyReplyRow `json:"items"`
		}](t, response).Items
	}
	return decodeBody[displaymodel.MyRepliesResponse](t, response).Rows
}

// A thread row carries the item its thread starts from - its kind, and on an ask's thread the
// ask's type - in the Inbox and in the Dismissed view, through both reads.
func TestAThreadRowCarriesTheTypeOfTheItemItsThreadStartsFrom(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	want := seed.wantTypes()
	read := func(state string) {
		t.Helper()
		for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
			got := map[string][2]string{}
			for _, row := range threadRowsOf(t, seed.handler, route, state) {
				got[row.ThreadID] = [2]string{row.Kind, row.AskType}
			}
			for thread, types := range want {
				if got[thread] != types {
					t.Errorf("%s?state=%s: thread %s is %q with ask type %q, want %q with %q",
						route, state, thread, got[thread][0], got[thread][1], types[0], types[1])
				}
			}
		}
	}
	read(myRepliesStateInbox)
	rows := []string{inboxDismissAgentPrefix + seed.agent}
	for _, thread := range []string{seed.question, seed.approval, seed.decision, seed.comment, seed.message} {
		rows = append(rows, inboxDismissReplyPrefix+thread)
	}
	if got := dismissRows(t, seed.handler, seed.database, "alice", rows...); got != len(rows) {
		t.Fatalf("dismissed %d threads, want %d", got, len(rows))
	}
	read(myRepliesStateDismissed)
}

// The two routes that narrow the Inbox's list writes by the thread types its Type filter draws:
// Mark all read's, and the dismissal's by the list's narrowing.
const (
	inboxReadByTypeRoute    = "/api/v1/me/inbox/read-by-type"
	inboxDismissByTypeRoute = "/api/v1/me/inbox/dismiss-by-type"
)

// writeByType is one write of route through at, from login, narrowed by narrowing: mark names the
// body's read mark, read_through or dismiss_through.
func writeByType(
	t *testing.T, handler http.Handler, route, mark, login string, at time.Time, narrowing map[string]any,
) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{mark: at.UTC().Format(time.RFC3339Nano)}
	for name, value := range narrowing {
		body[name] = value
	}
	response := dispatchRequest(t, handler, http.MethodPost, route, body, login)
	if response.Code != http.StatusOK {
		t.Fatalf("POST %s %#v: status=%d body=%s", route, body, response.Code, response.Body.String())
	}
	return response
}

// markedByType is one Mark all read by type, and how many threads it answers it marked.
func markedByType(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	return markedBy(t, writeByType(t, handler, inboxReadByTypeRoute, "read_through", login, at, narrowing))
}

// dismissedByType is one dismissal by type, and how many threads it answers it changed.
func dismissedByType(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	return dismissedBy(t, writeByType(t, handler, inboxDismissByTypeRoute, "dismiss_through", login, at, narrowing))
}

// A list the Inbox narrows by type - the /replies address, Comment and Message - holds no ask's
// thread, so its Mark all read and its Select all's dismissal by the narrowing take none: the ask
// threads the list hides stay unread and in the Inbox. A narrowing to one ask type takes that
// type's threads alone, and the Dismissed view's restore by the narrowing puts back only the
// types it names. A message route's post is a comment, so the issue message's thread is a
// comment's, and the type message, which the routes still take, names no thread. Both go through
// the routes by type: the routes by kind take no type (api/server.go, decodeJSON), so a build that
// serves no route by type answers 404 rather than writing every kind.
func TestAWriteNarrowedByTypeTakesOnlyTheThreadsOfThoseTypes(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	replies := map[string]any{"type": []string{"comment", "message"}}
	unread := func() []string {
		t.Helper()
		return unreadThreads(t, seed.handler, "alice")
	}
	sorted := func(threads ...string) []string {
		slices.Sort(threads)
		return threads
	}

	if marked := markedByType(t, seed.handler, "alice", time.Now(), replies); marked != 2 {
		t.Fatalf("Mark all read under Comment and Message marked %d threads, want the comment and the message thread", marked)
	}
	if got, want := unread(), sorted(seed.question, seed.approval, seed.decision, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Comment and Message, unread = %v, want the three ask threads and the agent thread %v", got, want)
	}
	if marked := markedByType(t, seed.handler, "alice", time.Now(), map[string]any{"type": []string{"decision"}}); marked != 1 {
		t.Fatalf("Mark all read under Decision marked %d threads, want the decision's", marked)
	}
	if got, want := unread(), sorted(seed.question, seed.approval, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Decision, unread = %v, want %v", got, want)
	}

	if dismissed := dismissedByType(t, seed.handler, "alice", time.Now(), replies); dismissed != 2 {
		t.Fatalf("a dismissal under Comment and Message took %d threads, want the comment and the message thread", dismissed)
	}
	if got, want := threadsInState(t, seed.handler, "alice", myRepliesStateInbox),
		sorted(seed.question, seed.approval, seed.decision, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under Comment and Message, the Inbox holds %v, want the ask threads and the agent thread %v", got, want)
	}
	if got, want := threadsInState(t, seed.handler, "alice", myRepliesStateDismissed),
		sorted(seed.comment, seed.message); !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under Comment and Message, the Dismissed view holds %v, want %v", got, want)
	}

	restoreMessages := map[string]any{"type": []string{"message"}, "restore": true}
	if restored := dismissedByType(t, seed.handler, "alice", time.Now(), restoreMessages); restored != 0 {
		t.Fatalf("a restore under Message put back %d threads, want none: no thread is a message's", restored)
	}
	if dismissed := dismissedByType(t, seed.handler, "alice", time.Now(), map[string]any{"type": []string{"decision"}}); dismissed != 1 {
		t.Fatalf("a dismissal under Decision took %d threads, want the decision's", dismissed)
	}
	restore := map[string]any{"type": []string{"comment"}, "restore": true}
	if restored := dismissedByType(t, seed.handler, "alice", time.Now(), restore); restored != 2 {
		t.Fatalf("a restore under Comment put back %d threads, want the comment and the message thread", restored)
	}
	if got, want := threadsInState(t, seed.handler, "alice", myRepliesStateDismissed), []string{seed.decision}; !slices.Equal(got, want) {
		t.Fatalf("after the restore under Comment, the Dismissed view holds %v, want the decision's thread %v", got, want)
	}
}

// A write narrowed to one ask type takes the threads of that type's asks and no other ask's: Mark
// all read under Question marks the question's thread and leaves the approval's and the decision's,
// Mark all read under Approval then marks the approval's, and a dismissal under Approval takes the
// approval's thread alone out of the Inbox.
func TestAWriteNarrowedByAnAskTypeTakesThatTypesThreadsAlone(t *testing.T) {
	t.Parallel()
	seed := seedThreadTypes(t)
	sorted := func(threads ...string) []string {
		slices.Sort(threads)
		return threads
	}
	question := map[string]any{"type": []string{"question"}}
	approval := map[string]any{"type": []string{"approval"}}

	if marked := markedByType(t, seed.handler, "alice", time.Now(), question); marked != 1 {
		t.Fatalf("Mark all read under Question marked %d threads, want the question's", marked)
	}
	if got, want := unreadThreads(t, seed.handler, "alice"),
		sorted(seed.approval, seed.decision, seed.comment, seed.message, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Question, unread = %v, want every thread but the question's %v", got, want)
	}
	if marked := markedByType(t, seed.handler, "alice", time.Now(), approval); marked != 1 {
		t.Fatalf("Mark all read under Approval marked %d threads, want the approval's", marked)
	}
	if got, want := unreadThreads(t, seed.handler, "alice"),
		sorted(seed.decision, seed.comment, seed.message, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Approval, unread = %v, want %v", got, want)
	}

	if dismissed := dismissedByType(t, seed.handler, "alice", time.Now(), approval); dismissed != 1 {
		t.Fatalf("a dismissal under Approval took %d threads, want the approval's", dismissed)
	}
	if got, want := threadsInState(t, seed.handler, "alice", myRepliesStateDismissed), []string{seed.approval}; !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under Approval, the Dismissed view holds %v, want the approval's thread %v", got, want)
	}
}

// Each route by type refuses, by status and code, a body that names no type - none at all, an empty
// list - and a type the Inbox draws no thread row as: reply, which is a kind, and the empty one. Each
// needs its read mark, and a session, for whom the Inbox is nobody's, is refused.
func TestAWriteByTypeRefusesWhatItCannotNarrow(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for route, mark := range map[string]string{
		inboxReadByTypeRoute:    "read_through",
		inboxDismissByTypeRoute: "dismiss_through",
	} {
		for name, refusal := range map[string]struct {
			body map[string]any
			code string
		}{
			"no mark":      {map[string]any{"type": []string{"comment"}}, "INVALID_STATE"},
			"no type":      {map[string]any{mark: now}, "INVALID_QUERY"},
			"empty list":   {map[string]any{mark: now, "type": []string{}}, "INVALID_QUERY"},
			"a kind":       {map[string]any{mark: now, "type": []string{"reply"}}, "INVALID_QUERY"},
			"empty type":   {map[string]any{mark: now, "type": []string{""}}, "INVALID_QUERY"},
			"unknown type": {map[string]any{mark: now, "type": []string{"comment", "ask"}}, "INVALID_QUERY"},
		} {
			t.Run(route+" "+name, func(t *testing.T) {
				response := dispatchRequest(t, handler, http.MethodPost, route, refusal.body, "alice")
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refusal.code+`"`) {
					t.Fatalf("status=%d body=%s, want 400 %s", response.Code, response.Body.String(), refusal.code)
				}
			})
		}
		bearer := sessionRequest(t, handler, http.MethodPost, route, map[string]any{mark: now, "type": []string{"comment"}})
		if bearer.Code != http.StatusForbidden {
			t.Fatalf("a session's POST %s: status=%d body=%s, want 403", route, bearer.Code, bearer.Body.String())
		}
	}
}
