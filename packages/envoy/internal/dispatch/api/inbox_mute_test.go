package api

// POST /api/v1/me/inbox/mute, and the two triggers that keep a muted thread out (migrations
// 20261216230250 and 20261216230251): what a press changes, what a later write by somebody else
// and the person's own reply leave, what a restore ends, what the route refuses, and what PATCH
// /api/v2/me/marks reads and writes of a muted thread. The plain dismissal's own rows are
// api/inbox_dismiss_test.go's, and the windows a mute can be caught in are at the end of this
// file.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// inboxMuteRoute is the route a Mute press posts to.
const inboxMuteRoute = "/api/v1/me/inbox/mute"

// postInboxMute is one POST /api/v1/me/inbox/mute as login.
func postInboxMute(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, inboxMuteRoute, body, login)
}

// muteBody is one named Mute's body, which is a named dismissal's (dismissBody): the rows named,
// with what the page drew in each.
func muteBody(t *testing.T, database *store.Store, login string, rows []string) map[string]any {
	t.Helper()
	return dismissBody(t, database, login, rows)
}

// muteRows is one Mute of the rows named, and how many threads it answers it changed.
func muteRows(t *testing.T, handler http.Handler, database *store.Store, login string, rows ...string) int {
	t.Helper()
	response := postInboxMute(t, handler, login, muteBody(t, database, login, rows))
	if response.Code != http.StatusOK {
		t.Fatalf("mute %v: status=%d body=%s", rows, response.Code, response.Body.String())
	}
	return dismissedBy(t, response)
}

// threadMute is what the caller's own row stores of one Reply thread's dismissal: the mark, nil
// while the thread is in the Inbox, and whether it is a mute.
func threadMute(t *testing.T, database *store.Store, login, thread string) (*time.Time, bool) {
	t.Helper()
	var at *time.Time
	var muted bool
	if err := database.Pool.QueryRow(context.Background(), `
		select dismissed_at, muted from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&at, &muted); err != nil {
		t.Fatalf("read %s's dismissal of %s: %v", login, thread, err)
	}
	return at, muted
}

// agentThreadMute is the same of one Agent thread, read off the caller's dismissal row of its
// root: nil and false where there is none.
func agentThreadMute(t *testing.T, database *store.Store, login, root string) (*time.Time, bool) {
	t.Helper()
	var at *time.Time
	var muted bool
	if err := database.Pool.QueryRow(context.Background(), `
		select max(dismissed_at), coalesce(bool_or(muted), false)
		from user_agent_thread_dismissed where login = $1 and message_id = $2
	`, login, root).Scan(&at, &muted); err != nil {
		t.Fatalf("read %s's dismissal of the agent thread %s: %v", login, root, err)
	}
	return at, muted
}

// muteSeed is seedInboxRead's Inbox with a Reply thread of each kind but the comment thread it
// already has: the thread of an ask Alice asked and Bob answered, and an issue message of Alice's
// that a session answered. Both are unread for Alice, as every thread of the seed is.
type muteSeed struct {
	inboxReadSeed
	ask, message string
}

func seedMute(t *testing.T) muteSeed {
	t.Helper()
	seed := muteSeed{inboxReadSeed: seedInboxRead(t)}
	asked := dispatchRequest(t, seed.handler, http.MethodPost, "/api/v1/issues/"+seed.firstIssue+"/asks",
		map[string]any{"question": "Which region?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("alice asks: status=%d body=%s", asked.Code, asked.Body.String())
	}
	seed.ask = decodeBody[model.Ask](t, asked).ID
	if answered := dispatchRequest(t, seed.handler, http.MethodPost, "/api/v1/asks/"+seed.ask+"/answer",
		map[string]any{"text": "eu-west-1."}, "bob"); answered.Code != http.StatusOK {
		t.Fatalf("bob answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	seed.message = createIssueMessage(t, seed.handler, seed.firstIssue, map[string]any{"body": "Status?"}, "alice").ID
	sessionMessageReply(t, seed.handler, seed.firstIssue, seed.message, "Green.")
	return seed
}

// sessionMessageReply is a session's reply in an issue message thread, under parent.
func sessionMessageReply(t *testing.T, handler http.Handler, issue, parent, body string) model.Message {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"body": body, "in_reply_to": parent, "actor": sessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("session message reply under %s: status=%d body=%s", parent, response.Code, response.Body.String())
	}
	return decodeBody[model.Message](t, response)
}

// sessionAgentReply is s1's reply in the seed's Agent thread, through the route a session answers
// a direct message with.
func sessionAgentReply(t *testing.T, handler http.Handler, root, body string) model.Message {
	t.Helper()
	replied := replyTo(t, handler, root, body)
	if replied.Code != http.StatusCreated {
		t.Fatalf("s1's reply under %s: status=%d body=%s", root, replied.Code, replied.Body.String())
	}
	return decodeBody[model.Message](t, replied)
}

// writeBySomebodyElse writes once in each of the seed's four threads as somebody other than Alice
// - a session's reply in the comment thread, in the ask's thread and in the issue message thread,
// and s1's reply in the Agent thread - and answers each write's id by its thread. round tells one
// call's writes from another's, since a session's retry of the same text writes nothing.
func (seed muteSeed) writeBySomebodyElse(t *testing.T, round int) map[string]string {
	t.Helper()
	body := fmt.Sprintf("Still going, round %d.", round)
	comments := "/api/v1/issues/" + seed.firstIssue + "/comments"
	return map[string]string{
		seed.first:   sessionComment(t, seed.handler, comments, map[string]any{"body": body, "reply_to": seed.first}).ID,
		seed.ask:     sessionComment(t, seed.handler, comments, map[string]any{"body": body, "ask_id": seed.ask}).ID,
		seed.message: sessionMessageReply(t, seed.handler, seed.firstIssue, seed.message, body).ID,
		seed.agent:   sessionAgentReply(t, seed.handler, seed.agent, body).ID,
	}
}

// requireMutedOut is where a muted thread stands however many writes by somebody else land in it:
// out of the Inbox, in no unread list, and in the Dismissed view as a muted row with nothing
// unread. It answers each thread's Dismissed row.
func requireMutedOut(t *testing.T, handler http.Handler, threads ...string) map[string]displaymodel.MyReplyRow {
	t.Helper()
	inbox := threadsInState(t, handler, "alice", myRepliesStateInbox)
	unread := unreadThreads(t, handler, "alice")
	away := getMyReplies(t, handler, "alice", "?kind=reply,agent&state="+myRepliesStateDismissed)
	rows := map[string]displaymodel.MyReplyRow{}
	for _, thread := range threads {
		if slices.Contains(inbox, thread) {
			t.Fatalf("state=inbox = %#v, want the muted thread %s left out", inbox, thread)
		}
		if slices.Contains(unread, thread) {
			t.Fatalf("state=unread = %#v, want the muted thread %s left out", unread, thread)
		}
		row := replyRow(t, away, thread)
		if !row.Muted || row.Unread || row.UnreadCount != 0 || row.DismissedAt == nil {
			t.Fatalf("the Dismissed view's row for %s = muted %t, unread %t, unread_count %d, dismissed_at %v; want it muted with nothing unread",
				thread, row.Muted, row.Unread, row.UnreadCount, row.DismissedAt)
		}
		rows[thread] = row
	}
	return rows
}

// A Mute takes each kind of thread out of the Inbox, and no write by somebody else brings one
// back: after one write in each and after several, every thread stays dismissed under the mark
// the Mute wrote, read, out of every unread list and out of the Agents page's count, while the
// Dismissed view draws each write as it lands - the row's reply is the newest write and the
// Reply row's version counts every one of them. That is user_threads_record keeping a muted
// row's mark and moving its read mark (20261216230250) and the Agent trigger keeping a mute's
// mark and marking the reply read by id (20261216230251).
func TestMuteKeepsEachKindOfThreadOutWhileSomebodyElseWrites(t *testing.T) {
	t.Parallel()
	seed := seedMute(t)
	handler, database := seed.handler, seed.database
	replies := []string{seed.first, seed.ask, seed.message}
	threads := append(slices.Clone(replies), seed.agent)
	rows := []string{inboxDismissAgentPrefix + seed.agent}
	for _, thread := range replies {
		rows = append(rows, inboxDismissReplyPrefix+thread)
	}
	unread := unreadThreads(t, handler, "alice")
	for _, thread := range threads {
		if !slices.Contains(unread, thread) {
			t.Fatalf("state=unread = %#v before the mute, want %s unread", unread, thread)
		}
	}

	if muted := muteRows(t, handler, database, "alice", rows...); muted != 4 {
		t.Fatalf("muted = %d, want the three Reply threads and the Agent thread", muted)
	}
	marks := map[string]time.Time{}
	versions := map[string]int64{}
	for _, thread := range replies {
		at, muted := threadMute(t, database, "alice", thread)
		if at == nil || !muted {
			t.Fatalf("thread %s carries dismissal %v, muted %t after the mute, want a muted dismissal", thread, at, muted)
		}
		marks[thread], versions[thread] = *at, threadRowWrites(t, database, "alice", thread).version
	}
	at, muted := agentThreadMute(t, database, "alice", seed.agent)
	if at == nil || !muted {
		t.Fatalf("the agent thread carries dismissal %v, muted %t after the mute, want a muted dismissal", at, muted)
	}
	marks[seed.agent] = *at
	requireMutedOut(t, handler, threads...)

	const writes = 3
	for round := 1; round <= writes; round++ {
		written := seed.writeBySomebodyElse(t, round)
		drawn := requireMutedOut(t, handler, threads...)
		for _, thread := range threads {
			if reply := drawn[thread].Reply.ID; reply != written[thread] {
				t.Fatalf("round %d: the Dismissed view draws %s's reply as %s, want the write %s that just landed", round, thread, reply, written[thread])
			}
		}
		for _, thread := range replies {
			if at, muted := threadMute(t, database, "alice", thread); at == nil || !at.Equal(marks[thread]) || !muted {
				t.Fatalf("round %d: thread %s carries dismissal %v, muted %t, want the mute's own mark %s", round, thread, at, muted, marks[thread])
			}
		}
		if at, muted := agentThreadMute(t, database, "alice", seed.agent); at == nil || !at.Equal(marks[seed.agent]) || !muted {
			t.Fatalf("round %d: the agent thread carries dismissal %v, muted %t, want the mute's own mark %s", round, at, muted, marks[seed.agent])
		}
		if state := unreadReplies(t, handler, "alice", "s1"); state.UnreadReplies != 0 {
			t.Fatalf("round %d: the Agents page counts %d unread replies from s1, want the muted thread's replies read", round, state.UnreadReplies)
		}
	}
	for _, thread := range replies {
		if version := threadRowWrites(t, database, "alice", thread).version; version != versions[thread]+writes {
			t.Fatalf("thread %s holds version %d after %d writes by somebody else, want %d", thread, version, writes, versions[thread]+writes)
		}
	}
}

// Move to Inbox ends a mute with the dismissal, on both kinds of row, by name and by the list's
// narrowing alike, so the thread is an ordinary one again: back in the Inbox with no mute on any
// list row, and a plain dismissal of it then ends at the next write by somebody else, which
// brings it back unread.
func TestARestoreEndsTheMute(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	rows := []string{inboxDismissReplyPrefix + seed.first, inboxDismissAgentPrefix + seed.agent}
	if muted := muteRows(t, handler, database, "alice", append(rows, inboxDismissReplyPrefix+seed.second)...); muted != 3 {
		t.Fatalf("muted = %d, want three threads", muted)
	}

	if restored := restoreRows(t, handler, "alice", rows...); restored != 2 {
		t.Fatalf("restored = %d, want both named threads", restored)
	}
	response := postInboxDismiss(t, handler, "alice", map[string]any{
		"dismiss_through": databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
		"project":         []string{"TEST"},
		"restore":         true,
	})
	if response.Code != http.StatusOK || dismissedBy(t, response) != 1 {
		t.Fatalf("restore TEST: status=%d body=%s, want the one thread still muted there", response.Code, response.Body.String())
	}
	for _, thread := range []string{seed.first, seed.second} {
		if at, muted := threadMute(t, database, "alice", thread); at != nil || muted {
			t.Fatalf("thread %s carries dismissal %v, muted %t after the restore, want neither", thread, at, muted)
		}
	}
	if at, muted := agentThreadMute(t, database, "alice", seed.agent); at != nil || muted {
		t.Fatalf("the agent thread carries dismissal %v, muted %t after the restore, want neither", at, muted)
	}
	inbox := getMyReplies(t, handler, "alice", "?kind=reply,agent&state="+myRepliesStateInbox)
	for _, thread := range []string{seed.first, seed.second, seed.agent} {
		if row := replyRow(t, inbox, thread); row.Muted || row.DismissedAt != nil {
			t.Fatalf("the Inbox's row for %s = muted %t, dismissed_at %v, want a row in the Inbox with no mute", thread, row.Muted, row.DismissedAt)
		}
	}

	if dismissed := dismissRows(t, handler, database, "alice", rows...); dismissed != 2 {
		t.Fatalf("dismissed = %d, want both threads", dismissed)
	}
	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "One more thing.", "reply_to": seed.first})
	sessionAgentReply(t, handler, seed.agent, "And another thing.")
	unread := unreadThreads(t, handler, "alice")
	for _, thread := range []string{seed.first, seed.agent} {
		if !slices.Contains(unread, thread) {
			t.Fatalf("state=unread = %#v, want %s back unread: its mute ended with the restore", unread, thread)
		}
	}
}

// The person's own reply in a muted thread - a comment in the Reply thread, a reply under the
// Agent row - leaves it muted, as it leaves any dismissed thread dismissed, so the next write by
// somebody else still finds it muted and leaves it out.
func TestTheCallersOwnReplyLeavesAMutedThreadMuted(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	if muted := muteRows(t, handler, database, "alice",
		inboxDismissReplyPrefix+seed.first, inboxDismissAgentPrefix+seed.agent); muted != 2 {
		t.Fatalf("muted = %d, want both threads", muted)
	}
	createThreadComment(t, handler, seed.firstIssue, map[string]any{"body": "Still mine.", "reply_to": seed.first}, "alice")
	writeAgentReply(t, database.Pool, seed.agentReply, "user", "alice", databaseNow(t, database.Pool))
	if at, muted := threadMute(t, database, "alice", seed.first); at == nil || !muted {
		t.Fatalf("thread %s carries dismissal %v, muted %t after the caller's own reply, want it muted", seed.first, at, muted)
	}
	if at, muted := agentThreadMute(t, database, "alice", seed.agent); at == nil || !muted {
		t.Fatalf("the agent thread carries dismissal %v, muted %t after the caller's own reply, want it muted", at, muted)
	}
	requireMutedOut(t, handler, seed.first, seed.agent)

	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "One more thing.", "reply_to": seed.first})
	sessionAgentReply(t, handler, seed.agent, "And another thing.")
	requireMutedOut(t, handler, seed.first, seed.agent)
}

// A Mute pressed in the Dismissed view mutes the dismissal each row already has: the thread keeps
// its mark, and so its place in that view, and gains the mute, which a write by somebody else
// then leaves standing. Both rows are changed and neither is taken out of the Inbox again. A
// second Mute of the same rows, and a plain dismissal of them, change nothing, append nothing and
// leave both muted. The Mute that changed them appends the events a dismissal does, one per
// project and one per session, on which the person's other tabs refetch and draw the rows Muted;
// the presses that changed nothing append none.
func TestMuteOfADismissedThreadMutesItWhereItStands(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	rows := []string{inboxDismissReplyPrefix + seed.first, inboxDismissAgentPrefix + seed.agent}
	if dismissed := dismissRows(t, handler, database, "alice", rows...); dismissed != 2 {
		t.Fatalf("dismissed = %d, want both threads", dismissed)
	}
	replyMark, _ := threadMute(t, database, "alice", seed.first)
	agentMark, _ := agentThreadMute(t, database, "alice", seed.agent)
	if replyMark == nil || agentMark == nil {
		t.Fatalf("the dismissal wrote marks %v and %v, want both", replyMark, agentMark)
	}
	if away := getMyReplies(t, handler, "alice", "?kind=reply,agent&state="+myRepliesStateDismissed); replyRow(t, away, seed.first).Muted ||
		replyRow(t, away, seed.agent).Muted {
		t.Fatalf("the Dismissed view draws a plain dismissal as muted: %#v", away.Rows)
	}

	threadEvents, agentEvents := countEvents(t, database, "user_thread_state.updated"), countEvents(t, database, "user_agent_state.updated")
	if muted := muteRows(t, handler, database, "alice", rows...); muted != 2 {
		t.Fatalf("muted = %d, want both dismissed threads changed", muted)
	}
	if threads, agents := countEvents(t, database, "user_thread_state.updated")-threadEvents,
		countEvents(t, database, "user_agent_state.updated")-agentEvents; threads != 1 || agents != 1 {
		t.Fatalf("the mute of two dismissed threads appended %d thread and %d agent state events, want one of each for other tabs to refetch on",
			threads, agents)
	}
	if at, muted := threadMute(t, database, "alice", seed.first); at == nil || !at.Equal(*replyMark) || !muted {
		t.Fatalf("thread %s carries dismissal %v, muted %t, want its own mark %s muted", seed.first, at, muted, replyMark)
	}
	if at, muted := agentThreadMute(t, database, "alice", seed.agent); at == nil || !at.Equal(*agentMark) || !muted {
		t.Fatalf("the agent thread carries dismissal %v, muted %t, want its own mark %s muted", at, muted, agentMark)
	}
	requireMutedOut(t, handler, seed.first, seed.agent)

	events := countEvents(t, database, "user_thread_state.updated") + countEvents(t, database, "user_agent_state.updated")
	if again := muteRows(t, handler, database, "alice", rows...); again != 0 {
		t.Fatalf("a second mute changed %d, want 0", again)
	}
	if again := dismissRows(t, handler, database, "alice", rows...); again != 0 {
		t.Fatalf("a dismissal of muted threads changed %d, want 0", again)
	}
	if after := countEvents(t, database, "user_thread_state.updated") + countEvents(t, database, "user_agent_state.updated"); after != events {
		t.Fatalf("presses that changed nothing appended %d events, want none", after-events)
	}

	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "One more thing.", "reply_to": seed.first})
	sessionAgentReply(t, handler, seed.agent, "And another thing.")
	requireMutedOut(t, handler, seed.first, seed.agent)
}

// A Mute is held to what the page drew, as a dismissal is: a page that drew each thread before a
// write by somebody else landed in it mutes neither, and both stay in the Inbox, unread, since a
// mute outlasts every later write and would otherwise bury that one for good.
func TestMuteLeavesAThreadWrittenInSinceThePageDrewIt(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	body := muteBody(t, database, "alice", []string{inboxDismissReplyPrefix + seed.first, inboxDismissAgentPrefix + seed.agent})
	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "Since.", "reply_to": seed.first})
	sessionAgentReply(t, handler, seed.agent, "Since then.")

	response := postInboxMute(t, handler, "alice", body)
	dismissChangedNothingAndLeftTheThread(t, handler, response, seed.first, threadDismissal(t, database, "alice", seed.first),
		"the page drew the comment thread before the session wrote in it")
	threadLeftUnreadInTheInbox(t, handler, seed.agent, agentThreadDismissal(t, database, "alice", seed.agent))
}

// A mute names its rows: under the list's narrowing, with a bare mark, with nothing named at all,
// with an Ask row, or naming rows without what the page drew in them, POST /api/v1/me/inbox/mute
// is 400 INVALID_QUERY, and nothing is written.
func TestMuteRefusesTheNarrowingAndARowWithoutWhatThePageDrew(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	now := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	row := inboxDismissReplyPrefix + seed.first
	for name, body := range map[string]map[string]any{
		"under the narrowing":        {"dismiss_through": now, "project": []string{"TEST"}},
		"with a mark alone":          {"dismiss_through": now},
		"naming nothing":             {},
		"an empty list":              {"threads": []string{}},
		"an Ask row":                 {"threads": []string{inboxDismissAskPrefix + seed.first}},
		"rows without seen_replies":  {"threads": []string{row}},
		"seen_replies naming no row": {"threads": []string{row}, "seen_replies": map[string]any{}},
	} {
		t.Run(name, func(t *testing.T) {
			response := postInboxMute(t, handler, "alice", body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) {
				t.Fatalf("status=%d body=%s, want 400 INVALID_QUERY", response.Code, response.Body.String())
			}
		})
	}
	if away := threadsInState(t, handler, "alice", myRepliesStateDismissed); len(away) != 0 {
		t.Fatalf("state=dismissed = %#v after refused mutes, want nothing", away)
	}
}

// A body carrying restore true meant to end a mute: POST /api/v1/me/inbox/mute refuses it by name,
// with where Move to Inbox is, and writes nothing, rather than muting the rows it names.
func TestMuteRefusesRestoreByName(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	body := muteBody(t, database, "alice", []string{inboxDismissReplyPrefix + seed.first})
	body["restore"] = true
	response := postInboxMute(t, handler, "alice", body)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) ||
		!strings.Contains(response.Body.String(), "a mute takes no restore") ||
		!strings.Contains(response.Body.String(), "POST /api/v1/me/inbox/dismiss with restore") {
		t.Fatalf("status=%d body=%s, want 400 INVALID_QUERY naming restore and Move to Inbox", response.Code, response.Body.String())
	}
	if at, muted := threadMute(t, database, "alice", seed.first); at != nil || muted {
		t.Fatalf("thread %s carries dismissal %v, muted %t after a refused mute, want neither", seed.first, at, muted)
	}
}

// A row a mute names without what the page drew in it is refused in a mute's words, and the same
// row on the dismiss route in a dismissal's.
func TestTheSeenRepliesRefusalNamesTheRoutesWrite(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler := seed.handler
	row := inboxDismissReplyPrefix + seed.first
	body := map[string]any{"threads": []string{row}}
	for route, want := range map[string]string{
		inboxMuteRoute:             "seen_replies leaves " + row + " out: a mute carries",
		"/api/v1/me/inbox/dismiss": "seen_replies leaves " + row + " out: a dismissal carries",
	} {
		response := dispatchRequest(t, handler, http.MethodPost, route, body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), want) {
			t.Fatalf("%s: status=%d body=%s, want 400 saying %q", route, response.Code, response.Body.String(), want)
		}
	}
}

// The dismiss route writes no mute, whatever its body carries: a Mute is a route of its own, so a
// build that does not know it answers 404 rather than a plain dismissal the page would call a mute
// (cmd/dispatch/README.md, "Two builds at once"). A dismissal of a thread whose body carries
// mute is a plain one, which the next write by somebody else ends.
func TestTheDismissRouteWritesNoMute(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{inboxDismissReplyPrefix + seed.first})
	body["mute"] = true
	if response := postInboxDismiss(t, handler, "alice", body); response.Code != http.StatusOK || dismissedBy(t, response) != 1 {
		t.Fatalf("dismiss: status=%d body=%s, want the thread dismissed", response.Code, response.Body.String())
	}
	if at, muted := threadMute(t, database, "alice", seed.first); at == nil || muted {
		t.Fatalf("thread %s carries dismissal %v, muted %t, want a plain dismissal", seed.first, at, muted)
	}
}

// Every row of every state carries muted, false where the row's dismissal is no mute or it has
// none, on GET /api/v1/me/replies and GET /api/v2/me/threads alike, both kinds of row.
func TestEveryListRowCarriesMuted(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	if muted := muteRows(t, handler, database, "alice",
		inboxDismissReplyPrefix+seed.first, inboxDismissAgentPrefix+seed.agent); muted != 2 {
		t.Fatalf("muted = %d, want both threads", muted)
	}
	if dismissed := dismissRows(t, handler, database, "alice", inboxDismissReplyPrefix+seed.second); dismissed != 1 {
		t.Fatalf("dismissed = %d, want the one thread", dismissed)
	}
	want := map[string]bool{seed.first: true, seed.agent: true, seed.second: false, seed.other: false, seed.document: false}
	for _, path := range []string{"/api/v1/me/replies?kind=reply,agent&state=", "/api/v2/me/threads?kind=reply,agent&state="} {
		read := map[string]bool{}
		for _, state := range []string{myRepliesStateUnread, myRepliesStateInbox, myRepliesStateDismissed} {
			response := dispatchRequest(t, handler, http.MethodGet, path+state, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s%s: status=%d body=%s", path, state, response.Code, response.Body.String())
			}
			var page struct {
				Rows  []map[string]json.RawMessage `json:"rows"`
				Items []map[string]json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatalf("decode GET %s%s: %v", path, state, err)
			}
			for _, row := range slices.Concat(page.Rows, page.Items) {
				var thread string
				var muted bool
				if err := json.Unmarshal(row["thread_id"], &thread); err != nil {
					t.Fatalf("GET %s%s: a row with no thread id: %v", path, state, err)
				}
				raw, carried := row["muted"]
				if !carried || json.Unmarshal(raw, &muted) != nil {
					t.Fatalf("GET %s%s: the row of %s carries muted %q, want a boolean", path, state, thread, raw)
				}
				if muted && state != myRepliesStateDismissed {
					t.Fatalf("GET %s%s: the row of %s is muted outside the Dismissed view", path, state, thread)
				}
				read[thread] = muted
			}
		}
		for thread, muted := range want {
			if got, listed := read[thread]; !listed || got != muted {
				t.Fatalf("GET %s: thread %s listed %t with muted %t, want it listed with muted %t", path, thread, listed, got, muted)
			}
		}
	}
}

// PATCH /api/v2/me/marks writes no mute, and keeps one: the marks read back the mute POST
// /api/v1/me/inbox/mute wrote on a thread and a message, a dismissal of either through the marks
// leaves it muted, so a write by somebody else still leaves both out, and dismissed false ends
// the mute with the dismissal.
func TestV2MarksReadAMuteKeepItUnderADismissalAndEndItOnARestore(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	mark := func(t *testing.T, kind, id string) markV2 {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/"+kind+"/"+id, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the %s mark on %s: status=%d body=%s", kind, id, response.Code, response.Body.String())
		}
		return decodeBody[markV2](t, response)
	}

	if muted := muteRows(t, handler, database, "alice",
		inboxDismissReplyPrefix+seed.first, inboxDismissAgentPrefix+seed.agent); muted != 2 {
		t.Fatalf("muted = %d, want both threads", muted)
	}
	drawn := seenRepliesOf(t, database, "alice", []string{inboxDismissReplyPrefix + seed.first, inboxDismissAgentPrefix + seed.agent})
	version := drawn[inboxDismissReplyPrefix+seed.first].(map[string]any)["version"]
	agent := drawn[inboxDismissAgentPrefix+seed.agent].(map[string]any)
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
		{"kind": "thread", "id": seed.first, "dismissed": true, "version": version},
		{"kind": "message", "id": seed.agent, "dismissed": true,
			"newest_reply": agent["newest_reply"], "unread_replies": agent["unread_replies"]},
	}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("dismiss both: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, kind := range []string{"thread", "message"} {
		id := map[string]string{"thread": seed.first, "message": seed.agent}[kind]
		if read := mark(t, kind, id); read.Muted == nil || !*read.Muted || read.Dismissed == nil || !*read.Dismissed {
			t.Fatalf("the %s mark on %s = %+v, want it dismissed and muted", kind, id, read)
		}
	}
	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "One more thing.", "reply_to": seed.first})
	sessionAgentReply(t, handler, seed.agent, "And another thing.")
	requireMutedOut(t, handler, seed.first, seed.agent)

	for _, kind := range []string{"thread", "message"} {
		id := map[string]string{"thread": seed.first, "message": seed.agent}[kind]
		restored := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/"+kind+"/"+id,
			map[string]any{"dismissed": false}, "alice")
		if restored.Code != http.StatusOK {
			t.Fatalf("restore the %s mark on %s: status=%d body=%s", kind, id, restored.Code, restored.Body.String())
		}
		if read := decodeBody[markV2](t, restored); read.Muted == nil || *read.Muted || read.Dismissed == nil || *read.Dismissed {
			t.Fatalf("the %s mark on %s after the restore = %+v, want it in the Inbox with no mute", kind, id, read)
		}
	}
}

// The person's own answer to an ask whose thread they muted, and their own decline of it, move
// the thread's dismissal to the close (ownReplyDismissal) and leave the mute where it stands, so
// a write by somebody else in the closed ask's thread afterwards keeps it out of the Inbox and out
// of every unread list, as it does before the close.
func TestTheCallersOwnAnswerOrDeclineLeavesAMutedAskThreadMuted(t *testing.T) {
	t.Parallel()
	for name, shut := range map[string]func(t *testing.T, f *ownDismissFixture, ask string){
		"answer": func(t *testing.T, f *ownDismissFixture, ask string) {
			answerAskForChange(t, f.handler, ask, "alice", "Ship", nil)
		},
		"decline": func(t *testing.T, f *ownDismissFixture, ask string) {
			response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+ask+"/decline",
				map[string]any{"note": "Not mine to answer."}, "alice")
			requireOwnWriteStatus(t, response, http.StatusOK)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newOwnDismissFixture(t)
			ask := f.createAsk(t, "bob", "v1").ID
			f.seedAskWithReaderThread(t, f.issue, ask)
			if muted := muteRows(t, f.handler, f.database, "alice", inboxDismissReplyPrefix+ask); muted != 1 {
				t.Fatalf("muted = %d, want the ask's thread", muted)
			}
			shut(t, f, ask)
			if at, muted := threadMute(t, f.database, "alice", ask); at == nil || !muted {
				t.Fatalf("the ask's thread carries dismissal %v, muted %t after alice's own %s, want it muted", at, muted, name)
			}
			requireMutedOut(t, f.handler, ask)
			sessionComment(t, f.handler, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Closed, noted.", "ask_id": ask})
			requireMutedOut(t, f.handler, ask)
		})
	}
}

// Each person's row of a thread is their own: in one thread Alice muted and Bob plainly
// dismissed, a write by Carol brings it back to Bob's Inbox, unread, and leaves it out of Alice's.
func TestAWriteInAThreadBringsBackAPlainDismissalAndLeavesAnotherPersonsMute(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	comments := "/api/v1/issues/" + seed.firstIssue + "/comments"
	createThreadComment(t, handler, seed.firstIssue, map[string]any{"body": "I can review.", "reply_to": seed.first}, "bob")
	sessionComment(t, handler, comments, map[string]any{"body": "Thanks both.", "reply_to": seed.first})
	if !slices.Contains(threadsInState(t, handler, "bob", myRepliesStateInbox), seed.first) {
		t.Fatalf("setup: bob's Inbox does not list %s", seed.first)
	}
	row := inboxDismissReplyPrefix + seed.first
	if muted := muteRows(t, handler, database, "alice", row); muted != 1 {
		t.Fatalf("alice muted %d, want the thread", muted)
	}
	if dismissed := dismissRows(t, handler, database, "bob", row); dismissed != 1 {
		t.Fatalf("bob dismissed %d, want the thread", dismissed)
	}

	createThreadComment(t, handler, seed.firstIssue, map[string]any{"body": "Shipped.", "reply_to": seed.first}, "carol")
	requireMutedOut(t, handler, seed.first)
	if at, muted := threadMute(t, database, "bob", seed.first); at != nil || muted {
		t.Fatalf("bob's row carries dismissal %v, muted %t after carol's write, want it back in his Inbox", at, muted)
	}
	if !slices.Contains(threadsInState(t, handler, "bob", myRepliesStateInbox), seed.first) {
		t.Fatalf("bob's Inbox does not list %s after carol's write, which ends his plain dismissal", seed.first)
	}
	if !slices.Contains(unreadThreads(t, handler, "bob"), seed.first) {
		t.Fatalf("bob's unread list does not list %s after carol's write", seed.first)
	}
}

// The Agent trigger of a mute (migration 20261216230251) marks a session's reply read under the
// session it derives from the root's target, and every Go read of those marks derives it with
// agentSessionOf: the two must agree on every target a root can carry, or the reply the mute
// keeps out counts unread on the Agents page for ever. A session id of every character class a
// route allows (model.ParseRoute) - upper and lower case, digit, '_' and '-' - and a reply two
// deep, which the trigger walks up to the root for.
func TestAMutedAgentThreadsReplyIsMarkedReadUnderTheSessionGoReadsOffTheRoot(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	const session = "Mixed_Case-7"
	var root string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values (null, jsonb_build_object('kind', 'user', 'id', 'alice'), 'Status?', 'session:' || $1::text)
		returning id::text
	`, session).Scan(&root); err != nil {
		t.Fatalf("write alice's message to %s: %v", session, err)
	}
	first := writeAgentReply(t, database.Pool, root, "session", session, databaseNow(t, database.Pool))
	if muted := muteRows(t, handler, database, "alice", inboxDismissAgentPrefix+root); muted != 1 {
		t.Fatalf("muted = %d, want the thread", muted)
	}
	reply := writeAgentReply(t, database.Pool, first, "session", session, databaseNow(t, database.Pool))

	var marked, derived string
	if err := database.Pool.QueryRow(context.Background(), `
		select r.session_id, (select `+agentSessionOf("m.target")+` from messages m where m.id = $3::uuid)
		from user_agent_reply_read r where r.login = $1 and r.reply_id = $2::uuid
	`, "alice", reply, root).Scan(&marked, &derived); err != nil {
		t.Fatalf("read the mark the trigger wrote for %s: %v", reply, err)
	}
	if marked != derived || marked != session {
		t.Fatalf("the trigger marked the reply read under session %q, agentSessionOf reads %q off the root, the root went to %q",
			marked, derived, session)
	}
	requireMutedOut(t, handler, root)
	if state := unreadReplies(t, handler, "alice", session); state.UnreadReplies != 0 {
		t.Fatalf("the Agents page counts %d unread replies from %s, want the muted thread's reply read", state.UnreadReplies, session)
	}
}

// The windows a Mute of an Agent thread can be caught in, made as the dismissal's own are
// (api/inbox_dismiss_race_test.go), with the same gates and the same lock: the root, which the
// Mute takes `for update` and the session's reply `for key share` in its trigger.

// The Mute first: it holds the Agent root when a session's reply arrives, so the reply waits
// there, and once the Mute commits the reply's trigger finds a muted mark, which it keeps,
// marking the reply read. Where a plain dismissal gives the thread back on that reply
// (TestADismissHoldingTheAgentRootGivesTheThreadBackOnTheReply), the Mute keeps it out, read.
func TestAMuteHoldingTheAgentRootKeepsTheThreadOutOnTheReply(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := muteBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	held := holdGateThread(t, database, seed.document)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxMute(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.tx, inboxReadLockThreads)
	replied := make(chan *httptest.ResponseRecorder, 1)
	go func() { replied <- replyTo(t, handler, seed.agent, "And another thing.") }()
	awaitWaitersBehind(t, held.tx, 2, "the mute and the reply to queue behind the gate row", "the gate row", func() {
		select {
		case response := <-answered:
			t.Fatalf("the mute answered %d %s before the reply queued behind it", response.Code, response.Body.String())
		case reply := <-replied:
			t.Fatalf("the reply answered %d %s without queuing at the root the mute holds", reply.Code, reply.Body.String())
		default:
		}
	})
	held.release()

	response := testwait.Receive(t, "the mute to answer", answered)
	if reply := testwait.Receive(t, "the reply to answer", replied); reply.Code != http.StatusCreated {
		t.Fatalf("the reply answered %d %s", reply.Code, reply.Body.String())
	}
	if response.Code != http.StatusOK || dismissedBy(t, response) != 2 {
		t.Fatalf("the mute answered %d %s, want both threads muted", response.Code, response.Body.String())
	}
	requireMutedOut(t, handler, seed.document, seed.agent)
	if state := unreadReplies(t, handler, "alice", "s1"); state.UnreadReplies != 0 {
		t.Fatalf("the Agents page counts %d unread replies from s1, want the reply the mute's mark kept read", state.UnreadReplies)
	}
}

// The reply first: written and not committed when the Mute reaches the root, so the Mute waits
// there, and the check that follows reads a reply the page never drew. The root is dropped and no
// mark is written, so the thread stays in the Inbox, unread, as it does for a dismissal
// (TestDismissLeavesAnAgentThreadWhoseReplyCommitsAsItWrites): a mute would bury that reply for
// good.
func TestMuteLeavesAnAgentThreadWhoseReplyCommitsAsItWrites(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := muteBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.document))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxMute(t, handler, "alice", body) }()
	muting := storetest.WaitForStatementBehind(t, database, held.tx, store.OwnersLockShared)
	replying := holdSessionReply(t, database, seed.agentReply)
	held.release()
	if answer, early := storetest.WaitForQueuedBehind(t, replying.tx, muting, answered); early {
		t.Fatalf("the mute answered %d %s without ever waiting at the agent thread's root, so its check read a snapshot the reply is not in",
			answer.Code, answer.Body.String())
	}
	replying.commit(t)

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the mute to answer", answered), 1, seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent))
	if _, muted := threadMute(t, database, "alice", seed.document); !muted {
		t.Fatal("the gate thread carries no mute, so the request wrote a plain dismissal")
	}
}
