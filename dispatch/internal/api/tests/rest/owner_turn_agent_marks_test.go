//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/inbox"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type waitingMark struct {
	process  *turnProcess
	database *store.Store
	hold     *lockstep.Hold
	mark     *turnCall
	free     string
	thread   string
	answer   string
}

func aMarkThatWaitsWithThePersonsMarks(t *testing.T, application string) *waitingMark {
	t.Helper()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, application, turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	free := turnIssue(t, process.handler, "TEST", "Free", "alpha\n").Key
	thread := apitest.SeedUnreadThread(t, process.handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
	_, answer := apitest.AgentThread(t, process.handler, "btw", "Can you look at the build?", "Looking now.")
	hold := apitest.HoldIssueElsewhere(t, database, busy)
	mark := process.send(t, turnRequest{
		name: "the mark of a thread on the busy issue", method: http.MethodPatch, target: "/api/v2/me/marks/thread/" + thread,
		body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	testwait.Until(t, "the mark to stand at the busy issue with the person's marks lock", func() (int, bool) {
		standing := lockWaitersOf(t, hold, process)
		return standing, standing == 1
	})
	return &waitingMark{process: process, database: database, hold: hold, mark: mark, free: free, thread: thread, answer: answer.ID}
}

func (w *waitingMark) reply(name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/agents/s1/messages", key: uuid.NewString(),
		body: map[string]any{"body": name, "delivery": "btw", "in_reply_to": w.answer},
	}
}

func agentStateWrite(session string, state map[string]any) turnRequest {
	return turnRequest{
		name: "the write of " + session + "'s state", method: http.MethodPut, target: "/api/v1/me/agents/" + session + "/state", body: state,
	}
}

func agentStates(t *testing.T, handler http.Handler) map[string]inbox.UserAgentStateForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read alice's agent states: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]inbox.UserAgentStateForTest](t, response)
}

// If this test fails because it is brittle, delete it.
func TestTheOtherWritersOfAPersonsMarksWaitForTheirBusyMarkWithNoConnection(t *testing.T) {
	t.Parallel()
	const writers = 12
	for _, test := range []struct {
		name   string
		write  func(w *waitingMark, index int) turnRequest
		stored func(t *testing.T, w *waitingMark)
	}{
		{"the state of an agent", func(w *waitingMark, index int) turnRequest {
			if index == 0 {
				return agentStateWrite("s1", map[string]any{"read_replies": []string{w.answer}})
			}
			return agentStateWrite(fmt.Sprintf("pinned-%d", index), map[string]any{"pinned": true})
		}, func(t *testing.T, w *waitingMark) {
			states := agentStates(t, w.process.handler)
			for index := 1; index < writers; index++ {
				if session := fmt.Sprintf("pinned-%d", index); states[session].PinnedAt == nil {
					t.Errorf("%s is not pinned once its write was answered", session)
				}
			}
		}},
		{"a reply to an agent", func(w *waitingMark, index int) turnRequest {
			return w.reply(fmt.Sprintf("reply %d", index))
		}, func(t *testing.T, w *waitingMark) {
			if replies := apitest.CountRows(t, w.database, `select count(*) from messages where in_reply_to = $1`, w.answer); replies != writers {
				t.Errorf("%d replies are stored, want %d", replies, writers)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := aMarkThatWaitsWithThePersonsMarks(t, "turn-agent-marks")
			waiting := w.process.sendAll(t, turnRequests(writers, func(index int) turnRequest { return test.write(w, index) }))
			count := w.process.awaitPlaces(t, "each write to wait for the person's marks lock", waiting...)
			if count.InMemory != writers {
				t.Fatalf("%d writes while a mark has the person's marks lock: %s; want each of them waiting in memory", writers, count)
			}
			testwait.Until(t, "the mark alone to have a connection of the pool (the connections in use last read)", func() (int32, bool) {
				inUse := w.process.store.Pool.Stat().AcquiredConns()
				return inUse, inUse == 1
			})
			w.process.requireAnswered(t, w.process.send(t, turnComment(w.free, "the comment on a free issue")), "while the person's marks lock is busy")
			if count := w.process.count(t, waiting); count.InMemory != writers {
				t.Fatalf("the writes after a comment on a free issue: %s; want each of them still waiting in memory", count)
			}
			w.hold.Release()
			requireTurnsSucceed(t, append(waiting, w.mark)...)
			test.stored(t, w)
			if _, unread := apitest.ThreadMark(t, w.database, "alice", w.thread); unread {
				t.Error("the thread that the mark named is still unread")
			}
			if unread := agentStates(t, w.process.handler)["s1"].UnreadReplies; unread != 0 {
				t.Errorf("%d of the agent's replies are unread, want none", unread)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestInboxAndAccessWritersThatWaitForABusyOwnerHoldNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"Inbox read marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Read this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("Inbox read %d", i), method: http.MethodPost, target: "/api/v1/me/inbox/read",
						body: map[string]any{"read_through": through, "issue": busy},
					}
				}),
			}
		}},
		{"Inbox dismissals", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Dismiss this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("Inbox dismissal %d", i), method: http.MethodPost, target: "/api/v1/me/inbox/dismiss",
						body: map[string]any{"dismiss_through": through, "issue": busy},
					}
				}),
			}
		}},
		{"named Inbox marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			thread := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("named mark %d", i), method: http.MethodPatch, target: "/api/v2/me/marks/thread/" + thread,
						body: map[string]any{"read_through": through},
					}
				}),
			}
		}},
		{"thread read marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			thread := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Read this thread")
			through := time.Now().UTC().Format(time.RFC3339Nano)
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("thread read %d", i), method: http.MethodPut, target: "/api/v1/me/threads/" + thread + "/read",
						body: map[string]any{"read_through": through},
					}
				}),
			}
		}},
		{"project access", func(t *testing.T, process *turnProcess) turnScene {
			add := func(person string) turnRequest {
				return turnRequest{
					name: "give access to " + person, method: http.MethodPut,
					target: "/api/v2/projects/TEST/access/persons/" + person,
				}
			}
			return turnScene{
				holds: add("holder@example.com"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return add(fmt.Sprintf("reader-%d@example.com", i))
				}),
			}
		}},
		{"test events", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("test event %d", i), method: http.MethodPost,
						target: "/api/v1/issues/" + busy + "/_test/events", body: map[string]any{"type": "artifact.restored"},
					}
				}),
			}
		}},
		{"subscription removal requests", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			session := model.Actor{Kind: "session", ID: "ses_b1c2d3e4f5a6"}
			testserver.SeedUnsubscribeEvent(t, process.store, core.IssueOwnerForTest(busy), "subscription.remove_requested", session,
				model.SubscriptionRemovedEventPayload{SessionID: session.ID, By: session, Topics: []string{"dispatch.issue." + busy}}, time.Time{})
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("subscription removal request %d", i), method: http.MethodDelete,
						target: "/api/v2/issues/" + busy + "/subscribers/" + session.ID,
					}
				}),
			}
		}},
		{"subscription removal reports", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			session := model.Actor{Kind: "session", ID: "ses_b1c2d3e4f5a6"}
			request := testserver.SeedUnsubscribeEvent(t, process.store, core.IssueOwnerForTest(busy), "subscription.remove_requested", session,
				model.SubscriptionRemovedEventPayload{SessionID: session.ID, By: session, Topics: []string{"dispatch.issue." + busy}}, time.Time{})
			path := "/api/v2/agents/" + session.ID + "/unsubscribe-requests/" + events.EnvelopeEventID(request.ID) + "/report"
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					req := apitest.NewDispatchRequest(t, http.MethodPut, path, map[string]any{"actor": session}, "")
					req.Header.Set("Authorization", "Bearer agent-token")
					return turnRequest{name: fmt.Sprintf("subscription removal report %d", i), request: req}
				}),
			}
		}},
		{"joins to an existing outage", func(t *testing.T, process *turnProcess) turnScene {
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
				Store: process.store, Settle: time.Hour, TestHooks: true,
				IssueCreateScope: true, OutageIssueProjects: []string{"TEST"},
			})
			process.handler = rig.Handler
			caller := testserver.NewBrokerCaller(t)
			rig.Broker.Says("daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "TEST"))
			path := "/api/v2/projects/TEST/legion-outages"
			joined := rig.Serve(caller.Presenting(t, http.MethodPost, path, "daemon", apitest.OutageJoin(1, 1, "TEST-1/task", "launch refused")))
			apitest.WantStatus(t, "open the outage", joined, http.StatusOK)
			return turnScene{
				holds: turnRequest{
					name: "the project access write that holds the project", method: http.MethodPut,
					target: "/api/v2/projects/TEST/access/persons/holder@example.com",
				},
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("outage join %d", i),
						request: caller.Presenting(t, http.MethodPost, path, "daemon",
							apitest.OutageJoin(1, int64(i+2), fmt.Sprintf("TEST-1/task-%d", i), "launch refused")),
					}
				}),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireTurnScene(t, test.scene)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestMarksAndAccessChangesWaitForTheirProjectsRowWithNoConnection(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	projects := []string{"PIN", "READ", "SHARE"}
	for _, project := range projects {
		turnProject(t, process.handler, project)
	}
	pinned := turnIssue(t, process.handler, "PIN", "Pinned", "").Key
	read := turnIssue(t, process.handler, "READ", "Read", "").Key
	thread := apitest.SeedUnreadThread(t, process.handler, "/api/v1/issues/"+read+"/comments", "Read this thread")
	other, err := process.seen.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = other.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	if err := events.LockProjectRows(testwait.Context(t), other, projects...); err != nil {
		t.Fatal(err)
	}
	waiting := process.sendAll(t, []turnRequest{
		turnIssueState(pinned, "the pin of an issue", true),
		{name: "the read mark of a thread", method: http.MethodPut, target: "/api/v1/me/threads/" + thread + "/read",
			body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}},
		{name: "the access of a person", method: http.MethodPut, target: "/api/v2/projects/SHARE/access/persons/reader@example.com"},
	})
	for _, call := range waiting {
		testwait.Until(t, call.name+" to wait with no connection while another transaction holds its project's row", func() (string, bool) {
			if inPostgres := apitest.CountRows(t, process.seen, `
				select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`); inPostgres != 0 {
				t.Fatalf("%d of the writes wait in PostgreSQL for a project's row, want them all in memory", inPostgres)
			}
			return process.count(t, []*turnCall{call}).String(), process.observer.inMemory(call)
		})
	}
	release()
	requireTurnsSucceed(t, waiting...)
}
