package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const turnWriters = 30

func turnProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	created(t, "create project "+key, dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key}, "alice"))
}

func turnIssue(t *testing.T, handler http.Handler, project, title, spec string) model.Issue {
	t.Helper()
	return decodeBody[model.Issue](t, created(t, "create issue "+title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, "alice")))
}

func turnIssueDocument(t *testing.T, handler http.Handler, issue, name, content string) string {
	t.Helper()
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created(t, "add document "+name, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]any{"name": name, "content": content}, "alice"))).Artifact.ID
}

type turnScene struct {
	holds, free turnRequest
	wait        []turnRequest
}

// If this test fails because it is brittle, delete it.
func TestWritersThatWaitForABusyOwnerHoldNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"an issue's comments, asks, messages and reviews", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n")
			return turnScene{
				holds: turnComment(busy.Key, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(9, func(i int) turnRequest { return turnComment(busy.Key, fmt.Sprintf("comment %d", i)) }),
					turnRequests(9, func(i int) turnRequest { return turnAsk(busy.Key, fmt.Sprintf("Question %d?", i)) }),
					turnRequests(9, func(i int) turnRequest { return turnMessage(busy.Key, fmt.Sprintf("message %d", i)) }),
					turnRequests(3, func(i int) turnRequest { return turnReview(busy.PrimaryArtifactID, fmt.Sprintf("review %d", i)) }),
				),
			}
		}},
		{"a project's document", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			document := createProjectDocument(t, handler, "TEST", "handbook.md", "alpha\n").ID
			return turnScene{
				holds: turnDocumentComment(document, "the comment that holds the document"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnDocumentComment(document, fmt.Sprintf("comment %d", i))
				}),
			}
		}},
		{"Inbox read marks", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Read this thread")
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
			seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Dismiss this thread")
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
			thread := seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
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
			thread := seedUnreadThread(t, handler, "/api/v1/issues/"+busy+"/comments", "Read this thread")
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
			seedUnsubscribeEvent(t, process.store, issueOwner(busy), "subscription.remove_requested", session,
				map[string]any{"session_id": session.ID, "topics": []string{"dispatch.issue." + busy}}, time.Time{})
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
			request := seedUnsubscribeEvent(t, process.store, issueOwner(busy), "subscription.remove_requested", session,
				map[string]any{"session_id": session.ID, "topics": []string{"dispatch.issue." + busy}}, time.Time{})
			path := "/api/v2/agents/" + session.ID + "/unsubscribe-requests/" + events.EnvelopeEventID(request.ID) + "/report"
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					req := newDispatchRequest(t, http.MethodPut, path, map[string]any{"actor": session}, "")
					req.Header.Set("Authorization", "Bearer agent-token")
					return turnRequest{name: fmt.Sprintf("subscription removal report %d", i), request: req}
				}),
			}
		}},
		{"joins to an existing outage", func(t *testing.T, process *turnProcess) turnScene {
			rig := newBrokerTokenRigOn(t, testServerOptions{
				store: process.store, settle: time.Hour, testHooks: true,
				issueCreateScope: true, outageIssueProjects: []string{"TEST"},
			})
			process.handler = rig.handler
			caller := newBrokerCaller(t)
			rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "TEST"))
			path := "/api/v2/projects/TEST/legion-outages"
			joined := rig.serve(caller.presenting(t, http.MethodPost, path, "daemon", outageJoin(1, 1, "TEST-1/task", "launch refused")))
			wantStatus(t, "open the outage", joined, http.StatusOK)
			return turnScene{
				holds: turnRequest{
					name: "the project access write that holds the project", method: http.MethodPut,
					target: "/api/v2/projects/TEST/access/persons/holder@example.com",
				},
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{
						name: fmt.Sprintf("outage join %d", i),
						request: caller.presenting(t, http.MethodPost, path, "daemon",
							outageJoin(1, int64(i+2), fmt.Sprintf("TEST-1/task-%d", i), "launch refused")),
					}
				}),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			turnProject(t, process.handler, "FREE")
			scene := test.scene(t, process)
			free := turnIssue(t, process.handler, "FREE", "Free", "alpha\n").Key
			requireTurnsSucceed(t, process.send(t, turnComment(free, "alice's first comment, which stores her node of the graph")))
			scene.free = turnComment(free, "the comment on a free issue")

			holder := process.sendHeld(t, scene.holds)
			waiting := process.sendAll(t, scene.wait)
			count := process.awaitPlaces(t, "each writer of the busy owner to wait somewhere", waiting...)
			if count.AtLock != 0 || count.ForConnection != 0 || count.InMemory != len(waiting) {
				t.Fatalf("of %d writers behind %s, %s; want all of them in memory", len(waiting), holder.name, count)
			}
			if used := process.store.Pool.Stat().AcquiredConns(); used != 1 {
				t.Errorf("%d of the pool's %d connections are in use while one writer works, want 1", used, turnPoolSize)
			}
			process.requireAnswered(t, process.send(t, scene.free), "while another owner is busy")
			holder.holds.release()
			requireTurnsSucceed(t, append(waiting, holder)...)
		})
	}
}

func TestAnInboxMarkWaitsForAnEarlierWriterOfItsItem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-marks", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	first := turnIssue(t, process.handler, "TEST", "First", "alpha\n").Key
	second := turnIssue(t, process.handler, "TEST", "Second", "alpha\n").Key
	thread := seedUnreadThread(t, process.handler, "/api/v1/issues/"+second+"/comments", "Mark after the earlier writer")
	hold := holdIssueElsewhere(t, database, first)
	granted := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	testcleanup.Add(t, func() {
		select {
		case <-release:
		default:
			close(release)
		}
		hold.Release()
		testwait.ReceiveInCleanup(t, "the earlier writer to finish", done)
	})
	go func() {
		tx, err := process.store.Pool.BeginInTurn(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwners(ctx, tx, store.IssueOwner(first), store.IssueOwner(second))
		})
		if err == nil {
			close(granted)
			<-release
			err = tx.Commit(context.Background())
		}
		done <- err
		close(done)
	}()
	testwait.Until(t, "the earlier writer to wait on the first issue", func() (int, bool) {
		count := lockWaitersOf(t, hold, process)
		return count, count == 1
	})
	mark := process.send(t, turnRequest{
		name: "the later mark of the second issue", method: http.MethodPut,
		target: "/api/v1/me/threads/" + thread + "/read",
		body:   map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	count := process.awaitPlaces(t, "the later mark to wait for the earlier writer", mark)
	if count.InMemory != 1 || count.Answered != 0 || count.AtLock != 0 {
		t.Fatalf("the later mark: %s; want it waiting in memory behind the earlier writer", count)
	}
	hold.Release()
	testwait.Receive(t, "the earlier writer to hold both items", granted)
	if mark.answered() {
		t.Fatalf("the mark passed the earlier writer: %s", mark.answer())
	}
	close(release)
	if err := testwait.Receive(t, "the earlier writer to commit", done); err != nil {
		t.Fatalf("the earlier writer: %v", err)
	}
	requireTurnsSucceed(t, mark)
}

func TestAnInboxMarkOfAFreeItemNeedsNoWaitingPlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-free-mark", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	var owners []store.Owner
	var requests []turnRequest
	var busyThread string
	for index := range 8 {
		issue := turnIssue(t, process.handler, "TEST", fmt.Sprintf("Busy %d", index), "alpha\n").Key
		owners = append(owners, store.IssueOwner(issue))
		requests = append(requests, turnComment(issue, fmt.Sprintf("waiting comment %d", index)))
		if index == 0 {
			busyThread = seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue+"/comments", "A busy thread")
		}
	}
	free := turnIssue(t, process.handler, "TEST", "Free", "alpha\n").Key
	seedUnreadThread(t, process.handler, "/api/v1/issues/"+free+"/comments", "A free thread")
	hold := holdElsewhere(t, database, owners...)
	waiting := process.sendAll(t, requests)
	testwait.Until(t, "all eight waiting places to be taken", func() (int, bool) {
		count := lockWaitersOf(t, hold, process)
		return count, count == 8
	})
	markOfBusyItem := process.send(t, turnRequest{
		name: "the Inbox mark of a busy item", method: http.MethodPut,
		target: "/api/v1/me/threads/" + busyThread + "/read",
		body:   map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	count := process.awaitPlaces(t, "the mark of the busy item to wait while all eight places are taken", markOfBusyItem)
	if count.InMemory != 1 || count.AtLock != 0 || count.ForConnection != 0 || count.Answered != 0 {
		t.Fatalf("the mark of the busy item: %s; want it waiting in memory", count)
	}
	process.requireAnswered(t, process.send(t, turnRequest{
		name: "the Inbox mark of a free item", method: http.MethodPost, target: "/api/v1/me/inbox/read",
		body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano), "issue": free},
	}), "while all eight waiting places are taken")
	hold.Release()
	requireTurnsSucceed(t, append(waiting, markOfBusyItem)...)
}

func TestAnInboxMarkIsNeitherRefusedNorCountedAtAFullQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-full-marks", turnPoolSize)
	limits := process.store.Pool.TurnLimits()
	limits.Requests = 2
	process.store.Pool.SetTurnLimitsForTest(limits)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	thread := seedUnreadThread(t, process.handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
	through := time.Now().UTC().Format(time.RFC3339Nano)
	marks := []turnRequest{
		{name: "a thread's read mark", method: http.MethodPut, target: "/api/v1/me/threads/" + thread + "/read", body: map[string]any{"read_through": through}},
		{name: "a named mark", method: http.MethodPatch, target: "/api/v2/me/marks/thread/" + thread, body: map[string]any{"read_through": through}},
		{name: "a read of the Inbox", method: http.MethodPost, target: "/api/v1/me/inbox/read", body: map[string]any{"read_through": through, "issue": busy}},
		{name: "a dismissal", method: http.MethodPost, target: "/api/v1/me/inbox/dismiss", body: map[string]any{"dismiss_through": through, "issue": busy}},
	}
	hold := holdIssueElsewhere(t, database, busy)
	waiting := process.sendAll(t, marks)
	if count := process.awaitPlaces(t, "the marks to wait before any other write", waiting...); count.Answered != 0 {
		t.Fatalf("the marks before any other write: %s; want each of them waiting", count)
	}
	for index := range limits.Requests {
		waiting = append(waiting, process.send(t, turnComment(busy, fmt.Sprintf("comment %d beside the marks", index))))
	}
	if count := process.awaitPlaces(t, "as many comments as may wait", waiting...); count.Answered != 0 {
		t.Fatalf("the marks and %d comments: %s; want each of them waiting", limits.Requests, count)
	}
	full := process.send(t, turnComment(busy, "the comment that finds the queue full"))
	testwait.Receive(t, "the comment that finds the queue full to be answered", full.done)
	if full.response.Code != http.StatusTooManyRequests {
		t.Fatalf("the comment that finds the queue full: %s, want 429", full.answer())
	}
	late := process.sendAll(t, marks)
	if count := process.awaitPlaces(t, "the marks at a full queue to wait", late...); count.Answered != 0 {
		t.Fatalf("the marks at a full queue: %s; want each of them waiting", count)
	}
	hold.Release()
	requireTurnsSucceed(t, append(waiting, late...)...)
}

func TestAnInboxMarkWaitsForHeldRowsWithoutAConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-held-rows", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Unread", "alpha\n").Key
	first := seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue+"/comments", "First unread thread")
	seedUnreadThread(t, process.handler, "/api/v1/issues/"+issue+"/comments", "Second unread thread")
	held := holdGateRow(t, database, "the first unread thread",
		`select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, first)
	mark := process.send(t, turnRequest{
		name: "the mark of held rows", method: http.MethodPost, target: "/api/v1/me/inbox/read",
		body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano), "issue": issue},
	})
	count := process.awaitPlaces(t, "the mark to give its connection back while rows are held", mark)
	if count.InMemory != 1 || count.AtLock != 0 || count.ForConnection != 0 || count.Answered != 0 {
		t.Fatalf("the mark of held rows: %s; want it waiting in memory with no connection", count)
	}
	held.release()
	requireTurnsSucceed(t, mark)
	if got := markedBy(t, mark.response); got != 2 {
		t.Fatalf("the mark changed %d threads once the rows were free, want both", got)
	}
}

// The writers wait past the longest wait and the longest queue that a request may be refused for
// once each write waits here. Until then none is refused.
func TestOneWriterOfAProcessStandsAtALockAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	const writers, longestWait = turnQueue + 8, 10 * time.Second
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", writers+turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
	other := holdIssueElsewhere(t, database, busy.Key)

	waiting := process.sendAll(t, turnRequests(writers, func(i int) turnRequest {
		request := turnComment(busy.Key, fmt.Sprintf("comment %d", i))
		request.key = fmt.Sprintf("behind-another-process-%d", i)
		return request
	}))
	requireOneStands := func(when string) {
		t.Helper()
		count := process.awaitPlaces(t, "each writer of the busy issue to wait somewhere", waiting...)
		if count.AtLock != 1 || count.ForConnection != 0 || count.InMemory != writers-1 {
			t.Errorf("%s, of %d writers behind another process's lock, %s; want 1 at the lock and %d in memory", when, writers, count, writers-1)
		}
		if standing := lockWaitersOf(t, other, process); standing != 1 {
			t.Errorf("%s, pg_stat_activity shows %d connections of the process at the lock, want 1", when, standing)
		}
	}
	requireOneStands("at once")
	testwait.Span(t, longestWait+time.Second, "the wait is the one that no writer may be refused for")
	requireOneStands(fmt.Sprintf("after more than %s", longestWait))
	other.Release()
	requireTurnsSucceed(t, waiting...)
	for _, call := range waiting {
		if stored := commentsNamed(t, process.seen, busy.Key, call.name); stored != 1 {
			t.Errorf("%s is stored %d times, want once", call.name, stored)
		}
	}
}

func whoWaitsForWhom(t *testing.T, database *store.Store) string {
	t.Helper()
	var waits string
	if err := database.Pool.QueryRow(testwait.ReadingContext(t), `
		select coalesce(string_agg(format('%s waits on %s for %s, whose last statement is %s', w.pid, w.query, b.pid, b.query), E'\n'), '')
		from pg_stat_activity w, unnest(pg_blocking_pids(w.pid)) blocker join pg_stat_activity b on b.pid = blocker
		where w.datname = current_database() and w.wait_event_type = 'Lock'`).Scan(&waits); err != nil {
		t.Fatalf("read who waits for whom: %v", err)
	}
	return waits
}

func holdIssueElsewhere(t *testing.T, database *store.Store, keys ...string) *lockstep.Hold {
	t.Helper()
	owners := make([]store.Owner, len(keys))
	for index, key := range keys {
		owners[index] = store.IssueOwner(key)
	}
	return holdElsewhere(t, database, owners...)
}

func holdElsewhere(t *testing.T, database *store.Store, owners ...store.Owner) *lockstep.Hold {
	t.Helper()
	hold := &lockstep.Hold{Name: fmt.Sprintf("the locks of %v in another process", owners), Step: lockstep.StepOwner}
	lockstep.Begin(t, database, hold)
	if err := storetest.LetSitIdle(context.Background(), hold.Tx); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(context.Background(), hold.Tx, owners...); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

func lockWaitersOf(t *testing.T, hold *lockstep.Hold, process *turnProcess) int {
	t.Helper()
	standing, err := storetest.LockWaitersFrom(testwait.ReadingContext(t), hold.Tx, process.application)
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

const (
	turnPlaces     = 8
	turnBusyIssues = 20
)

// If this test fails because it is brittle, delete it.
func TestTheWritersOfManyBusyIssuesHoldAtMostEightConnections(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	turnProject(t, process.handler, "FREE")
	free := turnIssue(t, process.handler, "FREE", "Free", "alpha\n")
	keys := make([]string, turnBusyIssues)
	for index := range keys {
		keys[index] = turnIssue(t, process.handler, "TEST", fmt.Sprintf("Busy %d", index), "alpha\n").Key
	}
	other := holdIssueElsewhere(t, database, keys...)

	requests := turnRequests(2*turnBusyIssues, func(i int) turnRequest {
		return turnComment(keys[i%turnBusyIssues], fmt.Sprintf("comment %d", i))
	})
	waiting := process.sendAll(t, requests)
	process.awaitPlaces(t, "each write to a busy issue to wait somewhere", waiting...)
	standing := testwait.Until(t, "the process to stand at the busy issues' locks", func() (int, bool) {
		standing := lockWaitersOf(t, other, process)
		return standing, standing >= turnPlaces
	})
	if standing != turnPlaces {
		t.Errorf("%d connections of the process wait at a lock for %d busy issues, want %d", standing, turnBusyIssues, turnPlaces)
	}
	process.requireAnswered(t, process.send(t, turnComment(free.Key, "the comment on a free issue")), fmt.Sprintf("while %d issues are busy", turnBusyIssues))
	other.Release()
	requireTurnsSucceed(t, waiting...)
}

// If this test fails because it is brittle, delete it.
func TestAWriterHoldsNoConnectionWhileAnotherStillPublishesItsDocument(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Marked", "alpha\n")
	document := issue.PrimaryArtifactID
	if err := process.documents.ArmLiveWritePause(document, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause before the publish: %v", err)
	}
	release := func() (bool, error) { return process.documents.ReleaseLiveWritePause(document, docs.PauseAfterCommit) }
	testcleanup.Add(t, func() { _, _ = release() })
	marks := turnComment(issue.Key, "the comment that marks the document")
	marks.body = map[string]any{"body": marks.name, "anchor": map[string]any{"artifact": "spec", "quote": "alpha"}}
	marking := process.send(t, marks)
	if err := process.documents.AwaitLiveWriteParked(testwait.Context(t), document, docs.PauseAfterCommit); err != nil {
		t.Fatalf("the comment never came to publish its mark: %v", err)
	}
	next := process.send(t, turnComment(issue.Key, "the next comment"))
	if place := process.awaitPlaces(t, "the next writer to answer or to wait", next); place.InMemory != 1 {
		t.Errorf("while the document is still to publish, its next writer is not in memory: %s", place)
	}
	if _, err := release(); err != nil {
		t.Fatalf("let the document publish: %v", err)
	}
	requireTurnsSucceed(t, marking, next)
}

const turnQueue = 32

func (p *turnProcess) requireToldToTryAgain(t *testing.T, call *turnCall, names string) {
	t.Helper()
	const full = "EDIT_QUEUE_FULL"
	if code := refusalCode(call.response.Body.Bytes()); call.response.Code != http.StatusTooManyRequests || code != full {
		t.Errorf("%s answered %s, want 429 %s", call.name, call.answer(), full)
	}
	if body := call.response.Body.String(); !strings.Contains(body, names) {
		t.Errorf("%s answered %s, want a text that names %s", call.name, body, names)
	}
	if after := call.response.Header().Get("Retry-After"); after != "1" && after != "2" && after != "3" {
		t.Errorf("%s carries Retry-After %q, want 1 to 3 seconds", call.name, after)
	}
	counted := fmt.Sprintf("error=%q} 1\n", full)
	if served := string(p.metrics.Text(accesslog.OverloadRefusalsMetric)); strings.Count(served, counted) != 1 {
		t.Errorf("the count of refused answers after %s is not one %s:\n%s", call.name, full, served)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWriterPastTheQueuesLengthIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	limits := process.store.Pool.TurnLimits()
	limits.Requests = turnQueue
	process.store.Pool.SetTurnLimitsForTest(limits)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
	holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
	sent := process.sendAll(t, turnRequests(turnQueue+1, func(i int) turnRequest {
		request := turnComment(busy.Key, fmt.Sprintf("comment %d", i))
		request.key = fmt.Sprintf("past-the-queue-%d", i)
		return request
	}))
	testwait.Until(t, "one comment to be refused and the others to wait in memory (where each stood)", func() (turnCount, bool) {
		count := process.count(t, sent)
		return count, count.Answered == 1 && count.InMemory == turnQueue
	})
	var refused *turnCall
	waiting := slices.DeleteFunc(slices.Clone(sent), func(call *turnCall) bool {
		if call.answered() && refused == nil {
			refused = call
			return true
		}
		return false
	})
	if refused == nil {
		t.Fatal("no writer is refused")
	}
	process.requireToldToTryAgain(t, refused, "issue "+busy.Key)
	holder.holds.release()
	requireTurnsSucceed(t, append(waiting, holder)...)
	requireTurnsSucceed(t, process.send(t, refused.turnRequest))
	for _, call := range sent {
		if stored := commentsNamed(t, process.seen, busy.Key, call.name); stored != 1 {
			t.Errorf("%s is stored %d times, want once", call.name, stored)
		}
	}
}

func commentsNamed(t *testing.T, database *store.Store, issue, body string) int {
	t.Helper()
	var stored int
	if err := database.Pool.QueryRow(testwait.ReadingContext(t),
		`select count(*) from comments where issue_key = $1 and body = $2`, issue, body).Scan(&stored); err != nil {
		t.Fatalf("count the comments of %s: %v", issue, err)
	}
	return stored
}

// If this test fails because it is brittle, delete it.
func TestAWriterThatWaitsPastTheLimitIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		hold func(t *testing.T, process *turnProcess, issue string) (release func())
	}{
		{"in memory, behind a writer of its process", func(t *testing.T, process *turnProcess, issue string) func() {
			return process.sendHeld(t, turnComment(issue, "the comment that holds the issue")).holds.release
		}},
		{"in line, behind another process", func(t *testing.T, process *turnProcess, issue string) func() {
			return holdIssueElsewhere(t, process.seen, issue).Release
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			limits := process.store.Pool.TurnLimits()
			limits.Wait = time.Second
			process.store.Pool.SetTurnLimitsForTest(limits)
			turnProject(t, process.handler, "TEST")
			issue := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			release := test.hold(t, process, issue)
			waits := turnComment(issue, "the comment that waits")
			waits.key = "waits-past-the-limit"
			began := time.Now()
			refused := process.send(t, waits)
			testwait.Receive(t, "the writer past the limit to be refused", refused.done)
			if waited := time.Since(began); waited < limits.Wait {
				t.Errorf("%s was refused after %s, before its limit of %s", waits.name, waited, limits.Wait)
			}
			process.requireToldToTryAgain(t, refused, "issue "+issue)
			if stored := commentsNamed(t, process.seen, issue, waits.name); stored != 0 {
				t.Errorf("a refused comment is stored %d times", stored)
			}
			release()
			for range 2 {
				requireTurnsSucceed(t, process.send(t, waits))
			}
			if stored := commentsNamed(t, process.seen, issue, waits.name); stored != 1 {
				t.Errorf("a comment sent again under its key is stored %d times, want once", stored)
			}
		})
	}
}
