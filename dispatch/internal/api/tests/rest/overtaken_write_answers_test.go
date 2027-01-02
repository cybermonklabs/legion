//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/inbox"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type overtakenScene struct {
	holds, write turnRequest
	overtaking   []turnRequest
	answered     func(*testing.T, *turnCall)
}

func accessOf(method, person string) turnRequest {
	return turnRequest{
		name: method + " of the access of " + person, method: method, target: "/api/v2/projects/TEST/access/persons/" + person,
	}
}

func sentBySession(t *testing.T, name, target string, body map[string]any) turnRequest {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, target, body, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return turnRequest{name: name, request: request}
}

func clearOf(session string, before time.Time) turnRequest {
	return agentStateWrite(session, map[string]any{"cleared_before": before.UTC().Format(time.RFC3339Nano)})
}

func awaitAnsweredOrAtLock(t *testing.T, process *turnProcess, calls ...*turnCall) {
	t.Helper()
	testwait.Until(t, "the writes of "+process.application+" to answer or to wait in PostgreSQL", func() (turnCount, bool) {
		count := process.count(t, calls)
		return count, count.Answered+count.AtLock == len(calls)
	})
}

func anIssueMarkBeforeALaterOne(t *testing.T, one, _ *turnProcess) overtakenScene {
	t.Helper()
	issue := turnIssue(t, one.handler, "TEST", "Marked", "").Key
	mark := func(name string, item map[string]any) turnRequest {
		item["kind"], item["id"] = "issue", issue
		return turnRequest{
			name: name, method: http.MethodPatch, target: "/api/v2/me/marks", body: map[string]any{"items": []map[string]any{item}},
		}
	}
	return overtakenScene{
		holds:      accessOf(http.MethodPut, "holder@example.com"),
		write:      mark("the mark of the first tab", map[string]any{"pinned": true, "seq": 1}),
		overtaking: []turnRequest{mark("the mark of the second tab", map[string]any{"last_read_seq": 7, "seq": 2})},
		answered: func(t *testing.T, write *turnCall) {
			apitest.RequireRefused(t, write.response, http.StatusConflict, "STATE_STALE")
			if stored := apitest.CountRows(t, one.seen, `
				select count(*) from user_issue_state where issue_key = $1 and seq = 2 and last_read_seq = 7 and not pinned
			`, issue); stored != 1 {
				t.Error("the stored mark is not the one of the second tab alone")
			}
		},
	}
}

func aDismissalOfThreadsThatGetReplies(t *testing.T, one, _ *turnProcess) overtakenScene {
	t.Helper()
	comments := "/api/v1/issues/" + turnIssue(t, one.handler, "TEST", "Discussed", "").Key + "/comments"
	thread := apitest.SeedUnreadThread(t, one.handler, comments, "Ready to ship?")
	root, _ := apitest.AgentThread(t, one.handler, "btw", "Can you look at the build?", "Looking now.")
	readBefore, _ := apitest.ThreadMark(t, one.seen, "alice", thread)
	return overtakenScene{
		holds: accessOf(http.MethodPut, "holder@example.com"),
		write: turnRequest{
			name: "the dismissal", method: http.MethodPost, target: "/api/v1/me/inbox/dismiss",
			body: testserver.DismissBody(t, one.seen, "alice", []string{
				inbox.InboxDismissReplyPrefixForTest + thread, inbox.InboxDismissAgentPrefixForTest + root.ID,
			}),
		},
		overtaking: []turnRequest{
			sentBySession(t, "the reply in the issue's thread", comments, map[string]any{
				"body": "One more thing.", "reply_to": thread, "actor": apitest.SessionActor(),
			}),
			sentBySession(t, "the reply in the agent's thread", "/api/v1/messages/"+root.ID+"/reply?follow_up=true", map[string]any{
				"body": "The build is green.", "attempt": 1, "actor": map[string]any{"kind": "session", "id": "s1"},
			}),
		},
		answered: func(t *testing.T, write *turnCall) {
			apitest.RequireTaken(t, "the dismissal", write.response, http.StatusOK)
			if dismissed := apitest.DismissedBy(t, write.response); dismissed != 0 {
				t.Errorf("the dismissal dismissed %d threads, want none: each got a reply first", dismissed)
			}
			if read, _ := apitest.ThreadMark(t, one.seen, "alice", thread); !read.Equal(readBefore) {
				t.Errorf("the issue's thread is read up to %s, want %s as before the dismissal", read, readBefore)
			}
			if unread := agentStates(t, one.handler)["s1"].UnreadReplies; unread != 2 {
				t.Errorf("%d replies of the agent are unread, want both", unread)
			}
		},
	}
}

func aClearBeforeALaterOne(t *testing.T, one, _ *turnProcess) overtakenScene {
	t.Helper()
	now := apitest.DatabaseClock(t, one.seen)
	first, second := now.Add(-2*time.Hour), now.Add(-time.Hour)
	return overtakenScene{
		holds:      agentStateWrite("other", map[string]any{"pinned": true}),
		write:      clearOf("s1", first),
		overtaking: []turnRequest{clearOf("s1", second)},
		answered: func(t *testing.T, write *turnCall) {
			apitest.RequireTaken(t, "the first Clear", write.response, http.StatusOK)
			var cleared time.Time
			if err := one.seen.Pool.QueryRow(testwait.ReadingContext(t), `
				select cleared_before from user_agent_state where login = 'alice' and session_id = 's1'
			`).Scan(&cleared); err != nil {
				t.Fatalf("read the stored Clear: %v", err)
			}
			if !cleared.Equal(first) {
				t.Errorf("the conversation is cleared up to %s, want %s: the first Clear was stored after the second, up to %s", cleared, first, second)
			}
		},
	}
}

func aReplyBeforeAClear(t *testing.T, one, _ *turnProcess) overtakenScene {
	t.Helper()
	_, answer := apitest.AgentThread(t, one.handler, "btw", "Can you look at the build?", "Looking now.")
	return overtakenScene{
		holds:      agentStateWrite("other", map[string]any{"pinned": true}),
		write:      (&waitingMark{answer: answer.ID}).reply("the person's reply"),
		overtaking: []turnRequest{clearOf("s1", apitest.DatabaseClock(t, one.seen).Add(30*time.Second))},
		answered: func(t *testing.T, write *turnCall) {
			apitest.RequireTaken(t, "the person's reply", write.response, http.StatusCreated)
			var replied, cleared time.Time
			if err := one.seen.Pool.QueryRow(testwait.ReadingContext(t), `
				select m.created_at, s.cleared_before from messages m, user_agent_state s
				where m.id = $1 and s.login = 'alice' and s.session_id = 's1'
			`, apitest.DecodeBody[model.Message](t, write.response).ID).Scan(&replied, &cleared); err != nil {
				t.Fatalf("read the reply and the Clear: %v", err)
			}
			if !replied.After(cleared) {
				t.Errorf("the reply of %s is hidden by the Clear up to %s, want the reply after the Clear", replied, cleared)
			}
		},
	}
}

func anOutageJoinBeforeTheEnd(t *testing.T, one, two *turnProcess) overtakenScene {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	for _, process := range []*turnProcess{one, two} {
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
			Store: process.store, Settle: time.Hour, TestHooks: true,
			IssueCreateScope: true, OutageIssueProjects: []string{"TEST"},
		})
		rig.Broker.Says("daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "TEST"))
		process.handler = rig.Handler
	}
	send := func(name string, body map[string]any) turnRequest {
		return turnRequest{name: name, request: caller.Presenting(t, http.MethodPost, "/api/v2/projects/TEST/legion-outages", "daemon", body)}
	}
	opened := one.send(t, send("the join that opens the outage", apitest.OutageJoin(1, 1, "TEST-1/task", "launch refused")))
	requireTurnsSucceed(t, opened)
	issue := apitest.DecodeBody[core.LegionOutageRecordForTest](t, opened.response).Issue
	return overtakenScene{
		holds:      accessOf(http.MethodPut, "holder@example.com"),
		write:      send("the second join", apitest.OutageJoin(1, 2, "TEST-2/task", "launch refused")),
		overtaking: []turnRequest{send("the end", map[string]any{"action": "end", "item": 1, "effect": 3})},
		answered: func(t *testing.T, write *turnCall) {
			apitest.RequireTaken(t, "the second join", write.response, http.StatusOK)
			if !apitest.DecodeBody[core.LegionOutageRecordForTest](t, write.response).Ended {
				t.Errorf("the second join answered %s, want the outage ended", write.answer())
			}
			if comments := apitest.CountRows(t, one.seen, `select count(*) from comments where issue_key = $1`, issue); comments != 1 {
				t.Errorf("the outage's issue has %d comments, want the one of the first join", comments)
			}
		},
	}
}

func TestAWriteThatAnotherProcessPassedGoesAfterIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, one, two *turnProcess) overtakenScene
	}{
		{"a mark of an issue before one with a higher seq", anIssueMarkBeforeALaterOne},
		{"a dismissal of threads before a reply in each", aDismissalOfThreadsThatGetReplies},
		{"a Clear of a conversation before a later Clear", aClearBeforeALaterOne},
		{"a person's reply before a Clear of the conversation", aReplyBeforeAClear},
		{"a join of an outage before its end", anOutageJoinBeforeTheEnd},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			one := newTurnProcess(t, database, "turn-one", turnPoolSize)
			two := newTurnProcess(t, database, "turn-two", turnPoolSize)
			turnProject(t, one.handler, "TEST")
			scene := test.scene(t, one, two)
			holder := one.sendHeld(t, scene.holds)
			write := one.send(t, scene.write)
			if place := one.awaitPlaces(t, "the write to answer or to wait", write); place.InMemory != 1 {
				t.Fatalf("the write is not in memory while another write of its process has its lock: %s", place)
			}
			overtaking := two.sendAll(t, scene.overtaking)
			awaitAnsweredOrAtLock(t, two, overtaking...)
			holder.holds.release()
			requireTurnsSucceed(t, append(overtaking, holder)...)
			testwait.Receive(t, "the write to answer", write.done)
			scene.answered(t, write)
		})
	}
}

func TestARemovalThatWaitedWaitsForTheApprovalOfAPersonAddedMeanwhile(t *testing.T) {
	t.Parallel()
	const person = "reader@example.com"
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	testserver.SeedMember(t, database, core.Deps{}, person, string(model.MemberRestricted), "")
	approval := apitest.BeginGateHold(t, database, "an approval of the person's machine login")
	if err := store.LockMachineLoginApprovals(testwait.Context(t), approval.Tx, person); err != nil {
		t.Fatalf("begin an approval of the person's machine login: %v", err)
	}
	added := process.sendHeld(t, accessOf(http.MethodPut, person))
	removal := process.send(t, accessOf(http.MethodDelete, person))
	if place := process.awaitPlaces(t, "the removal to answer or to wait", removal); place.InMemory != 1 {
		t.Fatalf("the removal is not in memory while its project is busy: %s", place)
	}
	added.holds.release()
	requireTurnsSucceed(t, added)
	awaitAnsweredOrAtLock(t, process, removal)
	approval.Release()
	testwait.Receive(t, "the removal to answer", removal.done)
	apitest.RequireTaken(t, "the removal", removal.response, http.StatusOK)
	if listed := apitest.CountRows(t, database, `select count(*) from project_access where principal = $1`, person); listed != 0 {
		t.Error("the person is still on the project's list")
	}
	if owed := apitest.CountRows(t, database, `select count(*) from machine_login_revocations where email = $1 and done_at is null`, person); owed != 1 {
		t.Errorf("%d revocations of the person's machine logins are owed, want one", owed)
	}
}
