package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// its ask, every other row none.
func (seed threadTypeSeed) wantTypes() map[string][2]string {
	return map[string][2]string{
		seed.question: {"ask", "question"},
		seed.approval: {"ask", "approval"},
		seed.decision: {"ask", "decision"},
		seed.comment:  {"comment", ""},
		seed.message:  {"message", ""},
		seed.agent:    {"agent", ""},
	}
}

// threadRowsOf reads alice's threads in one state through the /api/v1 or the /api/v2 read.
func threadRowsOf(t *testing.T, handler http.Handler, route, state string) []model.MyReplyRow {
	t.Helper()
	target := route + "?kind=reply,agent&state=" + state
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if route == "/api/v2/me/threads" {
		return decodeBody[struct {
			Items []model.MyReplyRow `json:"items"`
		}](t, response).Items
	}
	return decodeBody[model.MyRepliesResponse](t, response).Rows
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

// A list the Inbox narrows by type - the /replies address, Comment and Message - holds no ask's
// thread, so its Mark all read and its Select all's dismissal by the narrowing take none: the ask
// threads the list hides stay unread and in the Inbox. A narrowing to one ask type takes that
// type's threads alone, and the Dismissed view's restore by the narrowing puts back only the
// types it names.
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

	if marked := markedThrough(t, seed.handler, "alice", time.Now(), replies); marked != 2 {
		t.Fatalf("Mark all read under Comment and Message marked %d threads, want the comment and the message thread", marked)
	}
	if got, want := unread(), sorted(seed.question, seed.approval, seed.decision, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Comment and Message, unread = %v, want the three ask threads and the agent thread %v", got, want)
	}
	if marked := markedThrough(t, seed.handler, "alice", time.Now(), map[string]any{"type": []string{"decision"}}); marked != 1 {
		t.Fatalf("Mark all read under Decision marked %d threads, want the decision's", marked)
	}
	if got, want := unread(), sorted(seed.question, seed.approval, seed.agent); !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under Decision, unread = %v, want %v", got, want)
	}

	if dismissed := dismissThrough(t, seed.handler, "alice", time.Now(), replies); dismissed != 2 {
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

	restore := map[string]any{"type": []string{"message"}, "restore": true}
	if restored := dismissThrough(t, seed.handler, "alice", time.Now(), restore); restored != 1 {
		t.Fatalf("a restore under Message put back %d threads, want the message thread", restored)
	}
	if got, want := threadsInState(t, seed.handler, "alice", myRepliesStateDismissed), []string{seed.comment}; !slices.Equal(got, want) {
		t.Fatalf("after the restore under Message, the Dismissed view holds %v, want the comment thread %v", got, want)
	}
}
