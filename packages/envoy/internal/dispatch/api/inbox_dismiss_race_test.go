package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func agentThreadDismissal(t *testing.T, database *store.Store, login, rootID string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select max(dismissed_at) from user_agent_thread_dismissed where login = $1 and message_id = $2
	`, login, rootID).Scan(&at); err != nil {
		t.Fatalf("read %s's dismissal of the agent thread %s: %v", login, rootID, err)
	}
	return at
}

const writeAgentReplyInsert = `
		insert into messages (issue_key, author, body, in_reply_to, target, created_at)
		select null, jsonb_build_object('kind', $2::text, 'id', $3::text), 'Written at ' || $4::text,
		       parent.id, parent.target, $4::text::timestamptz
		from messages parent where parent.id = $1
		returning id::text`

func writeAgentReply(t *testing.T, into queryer, parent, kind, id string, at time.Time) string {
	t.Helper()
	var written string
	if err := into.QueryRow(context.Background(), writeAgentReplyInsert,
		parent, kind, id, at.UTC().Format(time.RFC3339Nano)).Scan(&written); err != nil {
		t.Fatalf("write a %s reply under %s: %v", kind, parent, err)
	}
	return written
}

func writeAgentReplyBehind(into queryer, parent, kind, id string, at time.Time) <-chan error {
	written := make(chan error, 1)
	go func() {
		var reply string
		written <- into.QueryRow(context.Background(), writeAgentReplyInsert,
			parent, kind, id, at.UTC().Format(time.RFC3339Nano)).Scan(&reply)
	}()
	return written
}

func writeThreadReply(t *testing.T, into queryer, issue, thread, kind, id string, at time.Time) string {
	t.Helper()
	var written string
	if err := into.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, reply_to, created_at)
		values ($1, jsonb_build_object('kind', $3::text, 'id', $4::text), 'Written at ' || $5::text,
		        $2, $5::text::timestamptz)
		returning id::text
	`, issue, thread, kind, id, at.UTC().Format(time.RFC3339Nano)).Scan(&written); err != nil {
		t.Fatalf("write a %s comment in %s: %v", kind, thread, err)
	}
	return written
}

func databaseNow(t *testing.T, into queryer) time.Time {
	t.Helper()
	var at time.Time
	if err := into.QueryRow(context.Background(), `select now()`).Scan(&at); err != nil {
		t.Fatalf("read the transaction's own now(): %v", err)
	}
	return at
}

func awaitWaitersBehind(t *testing.T, holder pgx.Tx, want int, what, behind string, answeredEarly func()) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		answeredEarly()
		waiters, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatalf("count the backends queued behind %s: %v", behind, err)
		}
		return fmt.Sprintf("%d backends queued behind %s", waiters, behind), waiters >= want
	})
}

func TestADismissedAgentThreadComesBackOnASessionReplyWhateverItsTime(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	if dismissed := dismissRows(t, handler, database, "alice", inboxDismissAgentPrefix+seed.agent); dismissed != 1 {
		t.Fatalf("dismissed = %d, want the agent thread", dismissed)
	}
	mark := agentThreadDismissal(t, database, "alice", seed.agent)
	if mark == nil {
		t.Fatal("the dismissal wrote no mark on the agent thread")
	}

	writeAgentReply(t, database.Pool, seed.agent, "user", "alice", mark.Add(time.Minute))
	if at := agentThreadDismissal(t, database, "alice", seed.agent); at == nil {
		t.Fatal("the agent thread's mark is gone after a reply of the caller's own")
	}
	if away := threadsInState(t, handler, "alice", myRepliesStateDismissed); !slices.Contains(away, seed.agent) {
		t.Fatalf("state=dismissed = %#v, want the agent thread still there", away)
	}
	if inbox := threadsInState(t, handler, "alice", myRepliesStateInbox); slices.Contains(inbox, seed.agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread still out of it", inbox)
	}

	writeAgentReply(t, database.Pool, seed.agentReply, "session", "s1", mark.Add(-time.Minute))
	if at := agentThreadDismissal(t, database, "alice", seed.agent); at != nil {
		t.Fatalf("the agent thread still carries the mark %s after a session replied in it", at)
	}
	if inbox := threadsInState(t, handler, "alice", myRepliesStateInbox); !slices.Contains(inbox, seed.agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread back", inbox)
	}
	if away := threadsInState(t, handler, "alice", myRepliesStateDismissed); slices.Contains(away, seed.agent) {
		t.Fatalf("state=dismissed = %#v, want the agent thread gone from it", away)
	}
	if unread := unreadThreads(t, handler, "alice"); !slices.Contains(unread, seed.agent) {
		t.Fatalf("state=unread = %#v, want the agent thread unread again", unread)
	}
}

func threadArtifact(t *testing.T, database *store.Store, login, thread string) string {
	t.Helper()
	var artifact string
	if err := database.Pool.QueryRow(context.Background(), `
		select artifact_id::text from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&artifact); err != nil {
		t.Fatalf("read the document %s's thread %s hangs under: %v", login, thread, err)
	}
	return artifact
}

func holdGateDocument(t *testing.T, database *store.Store, document string) gateHold {
	t.Helper()
	hold := beginGateHold(t, database, "the gate document's owner")
	if err := store.LockOwner(context.Background(), hold.tx, store.ArtifactOwner(document)); err != nil {
		t.Fatalf("hold the gate document's owner: %v", err)
	}
	return hold
}

func threadLeftUnreadInTheInbox(t *testing.T, handler http.Handler, thread string, at *time.Time) {
	t.Helper()
	if at != nil {
		t.Fatalf("thread %s carries the dismissal %s, past a reply nobody has read", thread, at)
	}
	if inbox := threadsInState(t, handler, "alice", myRepliesStateInbox); !slices.Contains(inbox, thread) {
		t.Fatalf("state=inbox = %#v, want the thread replied to while the dismiss ran", inbox)
	}
	if away := threadsInState(t, handler, "alice", myRepliesStateDismissed); slices.Contains(away, thread) {
		t.Fatalf("state=dismissed = %#v, want the thread replied to while the dismiss ran left out of it", away)
	}
	if unread := unreadThreads(t, handler, "alice"); !slices.Contains(unread, thread) {
		t.Fatalf("state=unread = %#v, want the thread replied to while the dismiss ran unread", unread)
	}
}

func dismissRanAndLeftTheThread(
	t *testing.T, seed inboxReadSeed, response *httptest.ResponseRecorder,
	dismissed int, thread string, mark *time.Time,
) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the dismiss answered %d %s", response.Code, response.Body.String())
	}
	if changed := dismissedBy(t, response); changed != dismissed {
		t.Fatalf("dismissed = %d, want %d: the threads this window leaves the dismiss free to write",
			changed, dismissed)
	}
	if at := threadDismissal(t, seed.database, "alice", seed.document); at == nil {
		t.Fatal("the document thread carries no mark, so the dismiss wrote nothing at all")
	}
	threadLeftUnreadInTheInbox(t, seed.handler, thread, mark)
}

func dismissChangedNothing(t *testing.T, response *httptest.ResponseRecorder, why string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the dismiss answered %d %s", response.Code, response.Body.String())
	}
	if dismissed := dismissedBy(t, response); dismissed != 0 {
		t.Fatalf("dismissed = %d, want none: %s", dismissed, why)
	}
}

func dismissChangedNothingAndLeftTheThread(
	t *testing.T, handler http.Handler, response *httptest.ResponseRecorder,
	thread string, mark *time.Time, why string,
) {
	t.Helper()
	dismissChangedNothing(t, response, why)
	threadLeftUnreadInTheInbox(t, handler, thread, mark)
}

func TestDismissLeavesAThreadRepliedToWhileItRan(t *testing.T) {
	t.Parallel()
	type window struct {
		body      func(t *testing.T, seed inboxReadSeed) map[string]any
		write     func(t *testing.T, seed inboxReadSeed)
		thread    func(seed inboxReadSeed) string
		mark      func(t *testing.T, seed inboxReadSeed) *time.Time
		dismissed int
	}
	replyThread := window{
		write: func(t *testing.T, seed inboxReadSeed) {
			sessionComment(t, seed.handler, "/api/v1/issues/"+seed.firstIssue+"/comments",
				map[string]any{"body": "One more thing.", "reply_to": seed.first})
		},
		thread: func(seed inboxReadSeed) string { return seed.first },
		mark: func(t *testing.T, seed inboxReadSeed) *time.Time {
			return threadDismissal(t, seed.database, "alice", seed.first)
		},
	}
	named, filtered := replyThread, replyThread
	named.body = func(t *testing.T, seed inboxReadSeed) map[string]any {
		return dismissBody(t, seed.database, "alice", []string{
			inboxDismissReplyPrefix + seed.document, inboxDismissReplyPrefix + seed.first,
		})
	}
	named.dismissed = 1
	filtered.body = func(t *testing.T, seed inboxReadSeed) map[string]any {
		return map[string]any{
			"dismiss_through": databaseNow(t, seed.database.Pool).UTC().Format(time.RFC3339Nano),
			"kind":            []string{myReplyKindReply},
		}
	}
	filtered.dismissed = 3
	for name, row := range map[string]window{
		"a named reply dismiss":    named,
		"a filtered reply dismiss": filtered,
		"an agent dismiss": {
			body: func(t *testing.T, seed inboxReadSeed) map[string]any {
				return dismissBody(t, seed.database, "alice", []string{
					inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
				})
			},
			write: func(t *testing.T, seed inboxReadSeed) {
				replied := replyTo(t, seed.handler, seed.agent, "And another thing.")
				if replied.Code != http.StatusCreated {
					t.Fatalf("reply to the agent thread: status=%d body=%s", replied.Code, replied.Body.String())
				}
			},
			thread: func(seed inboxReadSeed) string { return seed.agent },
			mark: func(t *testing.T, seed inboxReadSeed) *time.Time {
				return agentThreadDismissal(t, seed.database, "alice", seed.agent)
			},
			dismissed: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := seedHeldInboxRead(t)
			database := seed.database
			body := row.body(t, seed)
			held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.document))
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- postInboxDismiss(t, seed.handler, "alice", body) }()
			storetest.WaitForStatementBehind(t, database, held.tx, store.OwnersLockShared)
			row.write(t, seed)
			held.release()
			dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), row.dismissed, row.thread(seed), row.mark(t, seed))
		})
	}
}

func TestAnAgentThreadThatOneTryLeavesOutStaysInWhatThePressFound(t *testing.T) {
	t.Parallel()
	find := func() inboxReadThreads {
		read := inboxReadThreads{
			agentRoots: []string{"replied to", "still"}, replies: []string{"r1", "r2"}, sessions: []string{"s1", "s2"},
			roots:        map[string]string{"r1": "replied to", "r2": "still"},
			rootSessions: map[string]string{"replied to": "s1", "still": "s2"},
			rootVersions: map[string]string{"replied to": "r1", "still": "r2"},
		}
		read.drawnUnread = read.replies
		return read
	}
	found := find()
	try := found.forOneTry()
	try.keepAgentRoots(map[string]struct{}{"still": {}})
	if !slices.Equal(try.agentRoots, []string{"still"}) || !slices.Equal(try.replies, []string{"r2"}) {
		t.Errorf("the try keeps the threads %q and the replies %q, want the one that nobody replied to", try.agentRoots, try.replies)
	}
	if want := find(); !reflect.DeepEqual(found, want) {
		t.Errorf("after the try the press holds %+v, want what it found: %+v", found, want)
	}
}

func TestARestoreThatWaitsBehindAnotherWriteKeepsANewerDismissal(t *testing.T) {
	t.Parallel()
	for name, restore := range map[string]struct {
		method, route string
		body          func(through time.Time) map[string]any
		restored      func(*testing.T, *httptest.ResponseRecorder) int
	}{
		"up to a time": {
			method: http.MethodPost, route: "/api/v1/me/inbox/dismiss",
			body: func(through time.Time) map[string]any {
				return map[string]any{"dismiss_through": through.UTC().Format(time.RFC3339Nano), "restore": true}
			},
			restored: dismissedBy,
		},
		"of everything": {
			method: http.MethodPatch, route: "/api/v2/me/marks",
			body: func(time.Time) map[string]any { return map[string]any{"set": map[string]any{"dismissed": false}} },
			restored: func(t *testing.T, response *httptest.ResponseRecorder) int {
				return decodeBody[markUpdatesV2](t, response).Updated
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := seedHeldInboxRead(t)
			handler, database := seed.handler, seed.database
			if dismissed := dismissRows(t, handler, database, "alice",
				inboxDismissReplyPrefix+seed.first, inboxDismissAgentPrefix+seed.agent); dismissed != 2 {
				t.Fatalf("dismissed = %d, want the reply thread and the agent thread", dismissed)
			}
			through := databaseNow(t, database.Pool)
			newer := through.Add(time.Minute)
			response := pressBehindAnotherWrite(t, seed, func(held pgx.Tx) {
				for _, dismissal := range []string{
					`update user_threads set dismissed_at = $1 where login = 'alice' and thread_id = $2`,
					`update user_agent_thread_dismissed set dismissed_at = $1 where login = 'alice' and message_id = $2`,
				} {
					thread := seed.first
					if strings.Contains(dismissal, "agent") {
						thread = seed.agent
					}
					if _, err := held.Exec(context.Background(), dismissal, newer, thread); err != nil {
						t.Fatalf("dismiss the thread %s again: %v", thread, err)
					}
				}
			}, func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, restore.method, restore.route, restore.body(through), "alice")
			})
			if restored := restore.restored(t, response); restored != 0 {
				t.Errorf("the restore changed %d threads, want none: both were dismissed again after the press", restored)
			}
			for what, at := range map[string]*time.Time{
				"reply": threadDismissal(t, database, "alice", seed.first),
				"agent": agentThreadDismissal(t, database, "alice", seed.agent),
			} {
				if at == nil || !at.Equal(newer) {
					t.Errorf("the %s thread is dismissed at %v, want the newer dismissal at %s", what, at, newer)
				}
			}
		})
	}
}

func holdSessionReply(t *testing.T, database *store.Store, parent string) gateHold {
	t.Helper()
	hold := beginGateHold(t, database, "the reply this test holds")
	writeAgentReply(t, hold.tx, parent, "session", "s1", databaseNow(t, hold.tx))
	return hold
}

func TestDismissLeavesAnAgentThreadWhoseReplyCommitsAsItWrites(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.document))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	dismissing := storetest.WaitForStatementBehind(t, database, held.tx, store.OwnersLockShared)
	replying := holdSessionReply(t, database, seed.agentReply)
	held.release()
	awaitInboxRowAttempt(t, seed.trace, inboxDismissLockAgentRoots)
	if queued, err := storetest.QueuedBehind(context.Background(), replying.tx, dismissing); err != nil || queued {
		t.Fatalf("the dismiss's backend waits for the held root: %t, error: %v; want a nonblocking attempt", queued, err)
	}
	replying.commit(t)

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), 1, seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent))
}

func TestADismissHoldingTheAgentRootGivesTheThreadBackOnTheReply(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	held := holdGateThread(t, database)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.tx, inboxReadLockThreads+" nowait")
	replied := make(chan *httptest.ResponseRecorder, 1)
	go func() { replied <- replyTo(t, handler, seed.agent, "And another thing.") }()
	awaitWaitersBehind(t, held.tx, 2, "the dismiss and the reply to queue behind the gate row", "the gate row", func() {
		select {
		case response := <-answered:
			t.Fatalf("the dismiss answered %d %s before the reply queued behind it", response.Code, response.Body.String())
		case reply := <-replied:
			t.Fatalf("the reply answered %d %s without queuing at the root the dismiss holds", reply.Code, reply.Body.String())
		default:
		}
	})
	held.release()

	response := testwait.Receive(t, "the dismiss to answer", answered)
	if reply := testwait.Receive(t, "the reply to answer", replied); reply.Code != http.StatusCreated {
		t.Fatalf("the reply answered %d %s", reply.Code, reply.Body.String())
	}
	dismissRanAndLeftTheThread(t, seed, response, 2, seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent))
}

func TestAPersonsOwnAgentReplyAndADismissOfItsRootNeitherWaitsOnTheOther(t *testing.T) {
	t.Parallel()
	notAnswered := func(t *testing.T, dismiss, reply <-chan *httptest.ResponseRecorder) func() {
		return func() {
			select {
			case response := <-dismiss:
				t.Fatalf("Dismiss answered %d %s before both requests queued", response.Code, response.Body.String())
			case response := <-reply:
				t.Fatalf("the own reply answered %d %s before it queued", response.Code, response.Body.String())
			default:
			}
		}
	}
	t.Run("the dismiss holds the root first", func(t *testing.T) {
		seed := seedHeldInboxRead(t)
		body := dismissBody(t, seed.database, "alice", []string{
			inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
		})
		held := holdGateThread(t, seed.database)
		dismiss := make(chan *httptest.ResponseRecorder, 1)
		go func() { dismiss <- postInboxDismiss(t, seed.handler, "alice", body) }()
		storetest.WaitForStatementBehind(t, seed.database, held.tx, inboxReadLockThreads+" nowait")
		reply := startOwnAgentReply(t, seed.handler, seed.agentReply)
		awaitWaitersBehind(t, held.tx, 2, "Dismiss and the own reply", "the Reply mark", notAnswered(t, dismiss, reply))
		held.release()

		response := testwait.Receive(t, "Dismiss to answer", dismiss)
		requireOwnWriteStatus(t, response, http.StatusOK)
		if changed := dismissedBy(t, response); changed != 2 {
			t.Fatalf("Dismiss changed %d threads, want both", changed)
		}
		response = testwait.Receive(t, "the own reply to answer", reply)
		requireOwnWriteStatus(t, response, http.StatusCreated)
		written := decodeBody[model.Message](t, response)
		if mark := agentThreadDismissal(t, seed.database, "alice", seed.agent); mark == nil || !mark.Before(written.CreatedAt) {
			t.Errorf("after the own reply committed last, the mark is %v, want the Dismiss's, earlier than the reply's time %s", mark, written.CreatedAt)
		}
	})
	t.Run("the reply holds the root first", func(t *testing.T) {
		seed := seedHeldInboxRead(t)
		body := dismissBody(t, seed.database, "alice", []string{inboxDismissAgentPrefix + seed.agent})
		held := holdGateRow(t, seed.database, "the session reply alice answers",
			`select 1 from messages where id = $1 for update`, seed.agentReply)
		reply := startOwnAgentReply(t, seed.handler, seed.agentReply)
		awaitWaitersBehind(t, held.tx, 1, "the own reply", "its parent", notAnswered(t, nil, reply))
		dismiss := make(chan *httptest.ResponseRecorder, 1)
		go func() { dismiss <- postInboxDismiss(t, seed.handler, "alice", body) }()
		awaitInboxRowAttempt(t, seed.trace, inboxDismissLockAgentRoots)
		held.release()

		response := testwait.Receive(t, "the own reply to answer", reply)
		requireOwnWriteStatus(t, response, http.StatusCreated)
		written := decodeBody[model.Message](t, response)
		response = testwait.Receive(t, "Dismiss to answer", dismiss)
		requireOwnWriteStatus(t, response, http.StatusOK)
		if changed := dismissedBy(t, response); changed != 1 {
			t.Fatalf("Dismiss changed %d threads, want the Agent thread", changed)
		}
		if mark := agentThreadDismissal(t, seed.database, "alice", seed.agent); mark == nil || !mark.After(written.CreatedAt) {
			t.Errorf("after Dismiss committed last, the mark is %v, want it later than the reply's time %s", mark, written.CreatedAt)
		}
	})
}

func TestDismissLeavesAnAgentThreadWhoseOlderReplyCommitsAtItsRoot(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{inboxDismissAgentPrefix + seed.agent})
	replying := holdSessionReply(t, database, seed.agentReply)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	awaitInboxRowAttempt(t, seed.trace, inboxDismissLockAgentRoots)
	replying.commit(t)

	dismissChangedNothingAndLeftTheThread(t, handler, testwait.Receive(t, "the dismiss to answer", answered), seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent),
		"the thread holds a reply the page never drew")
}

func TestADismissHoldingTheAgentRootGivesTheThreadBackOnAnOlderReply(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	replying := beginGateHold(t, database, "the reply this test holds")
	stamp := databaseNow(t, replying.tx)
	held := holdGateThread(t, database)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.tx, inboxReadLockThreads+" nowait")
	written := writeAgentReplyBehind(replying.tx, seed.agentReply, "session", "s1", stamp)
	awaitWaitersBehind(t, held.tx, 2, "the dismiss and the reply to queue behind the gate row", "the gate row", func() {
		select {
		case response := <-answered:
			t.Fatalf("the dismiss answered %d %s before the reply queued behind it", response.Code, response.Body.String())
		case err := <-written:
			t.Fatalf("the reply's write ended (%v) without queuing at the root the dismiss holds", err)
		default:
		}
	})
	held.release()

	response := testwait.Receive(t, "the dismiss to answer", answered)
	if err := testwait.Receive(t, "the held reply write to end once the dismiss lets the root go", written); err != nil {
		t.Fatalf("write the reply this test held behind the root: %v", err)
	}
	replying.commit(t)
	dismissRanAndLeftTheThread(t, seed, response, 2, seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent))
}

func TestDismissLeavesAReplyThreadWhoseOlderCommentCommitsBeforeItWrites(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissReplyPrefix + seed.first,
	})
	writing := beginGateHold(t, database, "the comment this test holds")
	stamp := databaseNow(t, writing.tx)
	held := holdGateDocument(t, database, threadArtifact(t, database, "alice", seed.document))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	storetest.WaitForStatementBehind(t, database, held.tx, store.OwnersLockShared)
	writeThreadReply(t, writing.tx, seed.firstIssue, seed.first, "session", "s1", stamp)
	writing.commit(t)
	held.release()

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), 1, seed.first,
		threadDismissal(t, database, "alice", seed.first))
}

func TestDismissSkipsAReplyThreadWhoseTriggerHoldsTheRowItWrites(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	body := dismissBody(t, database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissReplyPrefix + seed.first,
	})
	writing := beginGateHold(t, database, "the comment this test holds")
	writeThreadReply(t, writing.tx, seed.firstIssue, seed.first, "session", "s1", databaseNow(t, writing.tx))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	awaitInboxRowAttempt(t, seed.trace, inboxReadLockThreads)
	writing.commit(t)

	dismissRanAndLeftTheThread(t, seed, testwait.Receive(t, "the dismiss to answer", answered), 1, seed.first,
		threadDismissal(t, database, "alice", seed.first))
}

func TestDismissLeavesAnAgentThreadWhoseInterleavedRepliesInvertTheirStamps(t *testing.T) {
	t.Parallel()
	seed := seedHeldInboxRead(t)
	handler, database := seed.handler, seed.database
	replying := beginGateHold(t, database, "the reply this test holds")
	writeAgentReply(t, replying.tx, seed.agentReply, "session", "s1", databaseNow(t, replying.tx))
	newest := writeAgentReply(t, database.Pool, seed.agentReply, "session", "s1", databaseNow(t, database.Pool))
	body := dismissBody(t, database, "alice", []string{inboxDismissAgentPrefix + seed.agent})
	drawn, _ := body["seen_replies"].(map[string]any)[inboxDismissAgentPrefix+seed.agent].(map[string]any)
	seen, _ := drawn["newest_reply"].(string)
	if seen != newest {
		t.Fatalf("the dismissal names %s as the row's newest reply, want %s, the one committed second", seen, newest)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postInboxDismiss(t, handler, "alice", body) }()
	awaitInboxRowAttempt(t, seed.trace, inboxDismissLockAgentRoots)
	replying.commit(t)

	dismissChangedNothingAndLeftTheThread(t, handler, testwait.Receive(t, "the dismiss to answer", answered), seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent),
		"the thread holds a reply nobody has read")
}

func TestDismissLeavesAnAgentThreadWhoseOlderReplyLandsBeforeThePress(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	replying := beginGateHold(t, database, "the reply this test holds")
	older := writeAgentReply(t, replying.tx, seed.agentReply, "session", "s1", databaseNow(t, replying.tx))
	newest := writeAgentReply(t, database.Pool, seed.agentReply, "session", "s1", databaseNow(t, database.Pool))
	row := inboxDismissAgentPrefix + seed.agent
	body := dismissBody(t, database, "alice", []string{row})
	drawn, _ := body["seen_replies"].(map[string]any)[row].(map[string]any)
	if seen, _ := drawn["newest_reply"].(string); seen != newest {
		t.Fatalf("the page drew %s as the row's newest reply, want %s, the newer-stamped of the two", seen, newest)
	}
	if unread, _ := drawn["unread_replies"].([]string); slices.Contains(unread, older) {
		t.Fatalf("the page drew %v as unread, which holds the reply still in flight", unread)
	}

	replying.commit(t)
	landed, _ := seenRepliesOf(t, database, "alice", []string{row})[row].(map[string]any)
	if seen, _ := landed["newest_reply"].(string); seen != newest {
		t.Fatalf("the thread's newest reply is %s after the older one landed, want %s: this row is about a write that moves neither stamp", seen, newest)
	}
	if unread, _ := landed["unread_replies"].([]string); !slices.Contains(unread, older) {
		t.Fatalf("the reply that landed is not unread (%v), so the press would have nothing to be refused by", unread)
	}

	dismissChangedNothingAndLeftTheThread(t, handler, postInboxDismiss(t, handler, "alice", body), seed.agent,
		agentThreadDismissal(t, database, "alice", seed.agent),
		"the thread holds a reply the page never drew")
}

func TestDismissLeavesAReplyThreadWhoseOlderCommentLandsBeforeThePress(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	writing := beginGateHold(t, database, "the comment this test holds")
	stamp := databaseNow(t, writing.tx)
	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments",
		map[string]any{"body": "One more thing.", "reply_to": seed.first})
	body := dismissBody(t, database, "alice", []string{inboxDismissReplyPrefix + seed.first})
	drawn := threadRowWrites(t, database, "alice", seed.first)

	writeThreadReply(t, writing.tx, seed.firstIssue, seed.first, "session", "s1", stamp)
	writing.commit(t)
	landed := threadRowWrites(t, database, "alice", seed.first)
	if landed.version == drawn.version {
		t.Fatalf("version %d after a comment by somebody else landed, want it moved off the %d the page drew",
			landed.version, drawn.version)
	}
	if landed.lastReply != drawn.lastReply || !landed.repliedAt.Equal(drawn.repliedAt) {
		t.Fatalf("last_reply_id %s and replied_at %s after the older comment landed, want the %s and %s the page drew: this row is about the write that moves neither",
			landed.lastReply, landed.repliedAt, drawn.lastReply, drawn.repliedAt)
	}

	dismissChangedNothingAndLeftTheThread(t, handler, postInboxDismiss(t, handler, "alice", body), seed.first,
		threadDismissal(t, database, "alice", seed.first),
		"the row holds a comment the page never drew")
}
