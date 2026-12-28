package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

// turnScene is a busy owner: the write that holds it, the writes that need it, and a write that
// needs nothing of it.
type turnScene struct {
	holds, free turnRequest
	wait        []turnRequest
}

// If this test fails because it is brittle, delete it.
func TestWritersThatWaitForABusyOwnerHoldNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, handler http.Handler) turnScene
	}{
		{"an issue's documents and comments", func(t *testing.T, handler http.Handler) turnScene {
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n")
			second := turnIssueDocument(t, handler, busy.Key, "notes.md", "beta\n")
			return turnScene{
				holds: turnComment(busy.Key, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(10, func(i int) turnRequest {
						return turnEdit(busy.PrimaryArtifactID, fmt.Sprintf("edit %d of the spec", i))
					}),
					turnRequests(10, func(i int) turnRequest { return turnEdit(second, fmt.Sprintf("edit %d of the notes", i)) }),
					turnRequests(10, func(i int) turnRequest { return turnComment(busy.Key, fmt.Sprintf("comment %d", i)) }),
				),
			}
		}},
		{"a project's document", func(t *testing.T, handler http.Handler) turnScene {
			document := createProjectDocument(t, handler, "TEST", "handbook.md", "alpha\n").ID
			return turnScene{
				holds: turnDocumentComment(document, "the comment that holds the document"),
				wait: slices.Concat(
					turnRequests(20, func(i int) turnRequest { return turnEdit(document, fmt.Sprintf("edit %d", i)) }),
					turnRequests(10, func(i int) turnRequest { return turnDocumentComment(document, fmt.Sprintf("comment %d", i)) }),
				),
			}
		}},
		{"issues created in one project", func(t *testing.T, handler http.Handler) turnScene {
			return turnScene{
				holds: turnCreate("the issue that holds the project", nil),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnCreate(fmt.Sprintf("issue %d", i), nil)
				}),
			}
		}},
		{"blockers set on issues of one project", func(t *testing.T, handler http.Handler) turnScene {
			blocker := turnIssue(t, handler, "TEST", "Blocker", "alpha\n")
			block := func(issue, name string) turnRequest {
				return turnRequest{
					name: name, method: http.MethodPatch, target: "/api/v1/issues/" + issue,
					body: map[string]any{"blocked_by": []string{blocker.Key}},
				}
			}
			holds := turnIssue(t, handler, "TEST", "Holds", "alpha\n")
			return turnScene{
				holds: block(holds.Key, "the blocker that holds the project's dependencies"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					issue := turnIssue(t, handler, "TEST", fmt.Sprintf("Waits %d", i), "alpha\n")
					return block(issue.Key, fmt.Sprintf("blocker of %s", issue.Key))
				}),
			}
		}},
		{"new issues with a parent", func(t *testing.T, handler http.Handler) turnScene {
			parent := turnIssue(t, handler, "TEST", "Parent", "alpha\n")
			child := map[string]any{"parent": parent.Key}
			return turnScene{
				holds: turnCreate("the child that holds the project's dependencies", child),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnCreate(fmt.Sprintf("child %d", i), child)
				}),
			}
		}},
		{"uploads to one project's documents", func(t *testing.T, handler http.Handler) turnScene {
			upload := func(name string) turnRequest {
				return turnRequest{
					name: "upload of " + name, method: http.MethodPost, target: "/api/v1/projects/TEST/artifacts",
					body: map[string]any{"name": name, "content": "alpha\n"},
				}
			}
			return turnScene{
				holds: upload("holds.md"),
				wait:  turnRequests(turnWriters, func(i int) turnRequest { return upload(fmt.Sprintf("document-%d.md", i)) }),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			turnProject(t, process.handler, "FREE")
			scene := test.scene(t, process.handler)
			scene.free = turnComment(turnIssue(t, process.handler, "FREE", "Free", "alpha\n").Key, "the comment on a free issue")

			holder := process.sendHeld(t, scene.holds)
			waiting := process.sendAll(t, scene.wait)
			count := process.awaitPlaces(t, "each writer of the busy owner to wait somewhere", waiting...)
			if count.AtLock != 0 || count.ForConnection != 0 || count.InMemory != len(waiting) {
				t.Errorf("of %d writers behind %s, %s; want all of them in memory", len(waiting), holder.name, count)
			}
			if used := process.store.Pool.Stat().AcquiredConns(); used != 1 {
				t.Errorf("%d of the pool's %d connections are in use while one writer works, want 1", used, turnPoolSize)
			}
			free := process.send(t, scene.free)
			if place := process.awaitPlaces(t, "the write to a free owner to answer or to wait", free); place.Answered != 1 {
				t.Errorf("%s does not answer while another owner is busy: %s", free.name, place)
			}
			holder.holds.release()
			requireTurnsSucceed(t, append(waiting, holder, free)...)
		})
	}
}

func turnCreate(title string, more map[string]any) turnRequest {
	body := map[string]any{"project": "TEST", "title": title, "spec": "alpha\n", "force": true}
	for member, value := range more {
		body[member] = value
	}
	return turnRequest{name: title, method: http.MethodPost, target: "/api/v1/issues", body: body}
}

// If this test fails because it is brittle, delete it.
func TestOneWriterOfAProcessStandsAtALockAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", turnWriters+turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
	other := holdIssueElsewhere(t, database, busy.Key)

	waiting := process.sendAll(t, turnRequests(turnWriters, func(i int) turnRequest {
		return turnComment(busy.Key, fmt.Sprintf("comment %d", i))
	}))
	count := process.awaitPlaces(t, "each writer of the busy issue to wait somewhere", waiting...)
	if count.AtLock != 1 || count.ForConnection != 0 || count.InMemory != turnWriters-1 {
		t.Errorf("of %d writers behind another process's lock, %s; want 1 at the lock and %d in memory", turnWriters, count, turnWriters-1)
	}
	if standing := lockWaitersOf(t, other, process); standing != 1 {
		t.Errorf("pg_stat_activity shows %d connections of the process at the lock, want 1", standing)
	}
	other.Release()
	requireTurnsSucceed(t, waiting...)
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
	turnMarks      = 3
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
		seedUnreadThread(t, process.handler, "/api/v1/issues/"+keys[index]+"/comments", "Which way?")
	}
	through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	other := holdIssueElsewhere(t, database, keys...)

	requests := turnRequests(2*turnBusyIssues, func(i int) turnRequest {
		return turnComment(keys[i%turnBusyIssues], fmt.Sprintf("comment %d", i))
	})
	marks := turnRequests(turnMarks, func(i int) turnRequest {
		return turnRequest{
			name: "the Inbox mark of " + keys[i], method: http.MethodPost, target: "/api/v1/me/inbox/read",
			body: map[string]any{"read_through": through, "issue": keys[i]},
		}
	})
	waiting := process.sendAll(t, slices.Concat(marks, requests))
	process.awaitPlaces(t, "each write to a busy issue and each Inbox mark to wait somewhere", waiting...)
	standing := testwait.Until(t, "the process to stand at the busy issues' locks", func() (int, bool) {
		standing := lockWaitersOf(t, other, process)
		return standing, standing >= turnPlaces
	})
	if standing != turnPlaces {
		t.Errorf("%d connections of the process wait at a lock for %d busy issues, want %d", standing, turnBusyIssues, turnPlaces)
	}
	freeCall := process.send(t, turnComment(free.Key, "the comment on a free issue"))
	if place := process.awaitPlaces(t, "the write to a free issue to answer or to wait", freeCall); place.Answered != 1 {
		t.Errorf("%s does not answer while %d issues are busy: %s", freeCall.name, turnBusyIssues, place)
	}
	other.Release()
	requireTurnsSucceed(t, append(waiting, freeCall)...)
}

// If this test fails because it is brittle, delete it.
func TestAWriterHoldsNoConnectionWhileAnotherStillPublishesItsDocument(t *testing.T) {
	t.Parallel()
	const question = ":::ask{urgency=\"med\"}\nWhich one?\n:::\n"
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Two documents", "alpha\n\n"+question)
	documents := []string{issue.PrimaryArtifactID, turnIssueDocument(t, process.handler, issue.Key, "notes.md", "beta\n\n"+question)}
	slices.Sort(documents)
	status := func(name, to string) turnRequest {
		return turnRequest{
			name: name, method: http.MethodPatch, target: "/api/v1/issues/" + issue.Key,
			body: map[string]any{"status": to, "reason": "the test closes and reopens it", "force": true},
		}
	}
	requireTurnsSucceed(t, process.send(t, status("the close", "done")))

	for _, document := range documents {
		if err := process.documents.ArmLiveWritePause(document, docs.PauseAfterCommit); err != nil {
			t.Fatalf("arm the pause before %s publishes: %v", document, err)
		}
		testcleanup.Add(t, func() { _, _ = process.documents.ReleaseLiveWritePause(document, docs.PauseAfterCommit) })
	}
	reopen := process.send(t, status("the reopen, which writes both documents", "todo"))
	parked := func(document string) {
		t.Helper()
		if err := process.documents.AwaitLiveWriteParked(testwait.Context(t), document, docs.PauseAfterCommit); err != nil {
			t.Fatalf("the reopen never came to publish %s: %v", document, err)
		}
	}
	parked(documents[0])
	if _, err := process.documents.ReleaseLiveWritePause(documents[0], docs.PauseAfterCommit); err != nil {
		t.Fatalf("let the first document publish: %v", err)
	}
	parked(documents[1])

	next := process.send(t, turnEdit(documents[1], "the next edit of the second document"))
	place := testwait.Until(t, "the next writer to take the free lock, or to wait", func() (string, bool) {
		switch {
		case next.answered():
			return "it answered: " + next.answer(), true
		case process.observer.inMemory(next):
			return "in memory", true
		case process.observer.holdsLock(next):
			return "it holds a connection and the issue's lock", true
		}
		return "it still runs", false
	})
	if place != "in memory" {
		t.Errorf("while the second document is still to publish, its next writer is not in memory: %s", place)
	}
	if _, err := process.documents.ReleaseLiveWritePause(documents[1], docs.PauseAfterCommit); err != nil {
		t.Fatalf("let the second document publish: %v", err)
	}
	requireTurnsSucceed(t, reopen, next)
}

const (
	turnQueue = 32
	turnLimit = 10 * time.Second
)

func requireToldToTryAgain(t *testing.T, call *turnCall) {
	t.Helper()
	const full = "EDIT_QUEUE_FULL"
	if code := refusalCode(call.response.Body.Bytes()); call.response.Code != http.StatusTooManyRequests || code != full {
		t.Errorf("%s answered %s, want 429 %s", call.name, call.answer(), full)
	}
	if after := call.response.Header().Get("Retry-After"); after != "1" && after != "2" && after != "3" {
		t.Errorf("%s carries Retry-After %q, want 1 to 3 seconds", call.name, after)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWriterPastTheQueuesLengthIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n")
	holder := process.sendHeld(t, turnComment(busy.Key, "the comment that holds the issue"))
	waiting := process.sendAll(t, turnRequests(turnQueue, func(i int) turnRequest {
		return turnComment(busy.Key, fmt.Sprintf("comment %d", i))
	}))
	process.awaitPlaces(t, "the queue to fill", waiting...)
	last := turnComment(busy.Key, "the comment past the queue's length")
	last.key = "past-the-queue"
	refused := process.send(t, last)
	place := process.awaitPlaces(t, "the writer past the queue's length to be refused or to wait", refused)
	if place.Answered == 1 {
		requireToldToTryAgain(t, refused)
	} else {
		t.Errorf("the writer behind %d others is not refused: %s", turnQueue, place)
	}
	holder.holds.release()
	requireTurnsSucceed(t, append(waiting, holder)...)
	testwait.Receive(t, refused.name+" to answer", refused.done)
	if place.Answered == 1 {
		requireTurnsSucceed(t, process.send(t, last))
	}
	if stored := commentsNamed(t, process.seen, busy.Key, last.name); stored != 1 {
		t.Errorf("%s is stored %d times, want once", last.name, stored)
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

// TestAWriterThatWaitsPastTheLimitIsToldToTryAgain runs on the wall clock: the limit is one for
// all waits of a request together, and Postgres counts a part of it.
//
// If this test fails because it is brittle, delete it.
func TestAWriterThatWaitsPastTheLimitIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	const eachLock = 8 * time.Second
	for _, test := range []struct {
		name string
		run  func(t *testing.T, process *turnProcess, first, second string) *turnCall
	}{
		{"in memory, behind a writer of its process", func(t *testing.T, process *turnProcess, first, _ string) *turnCall {
			process.sendHeld(t, turnComment(first, "the comment that holds the issue"))
			return process.send(t, turnComment(first, "the comment that waits"))
		}},
		{"in line for two locks", func(t *testing.T, process *turnProcess, first, second string) *turnCall {
			holds := []*lockstep.Hold{holdIssueElsewhere(t, process.seen, first), holdIssueElsewhere(t, process.seen, second)}
			call := process.send(t, turnRequest{
				name: "the move of the second issue under the first", method: http.MethodPatch, target: "/api/v1/issues/" + second,
				body: map[string]any{"parent": first},
			})
			letGoInTurn(t, process, call, eachLock, holds)
			return call
		}},
		{"an Inbox mark that takes a document's lock and then an issue's", func(t *testing.T, process *turnProcess, first, _ string) *turnCall {
			document := createProjectDocument(t, process.handler, "TEST", "handbook.md", "alpha\n").ID
			seedUnreadThread(t, process.handler, "/api/v1/artifacts/"+document+"/comments", "On the handbook?")
			seedUnreadThread(t, process.handler, "/api/v1/issues/"+first+"/comments", "On the issue?")
			through := databaseNow(t, process.seen.Pool).UTC().Format(time.RFC3339Nano)
			holds := []*lockstep.Hold{
				holdElsewhere(t, process.seen, store.ArtifactOwner(document)), holdElsewhere(t, process.seen, store.IssueOwner(first)),
			}
			call := process.send(t, turnRequest{
				name: "alice's Inbox mark", method: http.MethodPost, target: "/api/v1/me/inbox/read",
				body: map[string]any{"read_through": through},
			})
			letGoInTurn(t, process, call, eachLock, holds)
			return call
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			first := turnIssue(t, process.handler, "TEST", "First", "alpha\n")
			second := turnIssue(t, process.handler, "TEST", "Second", "alpha\n")
			call := test.run(t, process, first.Key, second.Key)
			started := time.Now()
			select {
			case <-call.done:
				requireToldToTryAgain(t, call)
			case <-time.After(turnLimit + 2*time.Second):
				t.Errorf("%s has no answer %v after it began to wait: %s", call.name, time.Since(started).Round(time.Second),
					process.count(t, []*turnCall{call}))
			}
		})
	}
}

// letGoInTurn frees each lock once call has waited at it for the given time.
func letGoInTurn(t *testing.T, process *turnProcess, call *turnCall, each time.Duration, holds []*lockstep.Hold) {
	t.Helper()
	process.awaitPlaces(t, call.name+" to wait at its first lock", call)
	go func() {
		for _, hold := range holds {
			select {
			case <-call.done:
			case <-time.After(each):
			}
			hold.Release()
		}
	}()
}
