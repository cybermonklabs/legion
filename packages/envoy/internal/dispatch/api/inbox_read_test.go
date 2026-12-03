package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// postInboxRead is one Mark all read: the body as written, from login.
func postInboxRead(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read", body, login)
}

// markedBy is the number of threads one Mark all read answers it marked.
func markedBy(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	return decodeBody[struct {
		Marked int `json:"marked"`
	}](t, response).Marked
}

// markedThrough is one Mark all read through at, narrowed by narrowing, and how many threads it
// answers it marked.
func markedThrough(t *testing.T, handler http.Handler, login string, at time.Time, narrowing map[string]any) int {
	t.Helper()
	body := map[string]any{"read_through": at.UTC().Format(time.RFC3339Nano)}
	for name, value := range narrowing {
		body[name] = value
	}
	response := postInboxRead(t, handler, login, body)
	if response.Code != http.StatusOK {
		t.Fatalf("mark all read %#v: status=%d body=%s", body, response.Code, response.Body.String())
	}
	return markedBy(t, response)
}

// threadMark is the caller's stored read mark on one thread and whether it is still unread.
func threadMark(t *testing.T, database *store.Store, login, threadID string) (time.Time, bool) {
	t.Helper()
	var through time.Time
	var unread bool
	if err := database.Pool.QueryRow(context.Background(), `
		select read_through, unread from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&through, &unread); err != nil {
		t.Fatalf("read %s's row on %s: %v", login, threadID, err)
	}
	return through, unread
}

// threadState is what the caller's own row of one thread holds of the marks a test reads: the
// read mark and whether the thread is still unread (threadMark), and the dismissal mark, nil while
// the thread is in the Inbox (threadDismissal).
type threadState struct {
	readThrough time.Time
	unread      bool
	dismissedAt *time.Time
}

// threadStates reads that state off the caller's rows of every thread named, in one query, by
// thread id. A round of the racing tests below reads two dozen threads fifty times over, and one
// query a thread made those reads most of a round's round trips. A thread the caller has no row
// for fails the test, as it fails threadMark.
func threadStates(t *testing.T, database *store.Store, login string, threads []string) map[string]threadState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select thread_id::text, read_through, unread, dismissed_at from user_threads
		where login = $1 and thread_id = any($2::uuid[])
	`, login, threads)
	if err != nil {
		t.Fatalf("read %s's rows on %v: %v", login, threads, err)
	}
	defer rows.Close()
	states := make(map[string]threadState, len(threads))
	for rows.Next() {
		var thread string
		var state threadState
		if err := rows.Scan(&thread, &state.readThrough, &state.unread, &state.dismissedAt); err != nil {
			t.Fatalf("scan %s's row: %v", login, err)
		}
		states[thread] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's rows on %v: %v", login, threads, err)
	}
	for _, thread := range threads {
		if _, found := states[thread]; !found {
			t.Fatalf("read %s's row on %s: %s has no row there", login, thread, login)
		}
	}
	return states
}

// markAllProjects is the project of every user_thread_state.updated a mark-all appended: the
// events naming no thread, which is how one event stands for every thread marked in its project.
func markAllProjects(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select project_key from events
		where type = 'user_thread_state.updated' and payload->>'thread_id' is null
		order by project_key
	`)
	if err != nil {
		t.Fatalf("read the mark-all events: %v", err)
	}
	defer rows.Close()
	projects := []string{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			t.Fatalf("scan a mark-all event: %v", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the mark-all events: %v", err)
	}
	return projects
}

// inboxReadSeed is the Inbox a mark-all works over: four unread Reply threads - two on one
// project (the first at P0 on its own issue, the second at P1 on another), one on a second
// project, one on a project document, which has no issue and so no priority - and one Agent
// thread, every reply in before cutoff. The cutoff is read off the database's own clock, the one
// that stamps every reply (databaseNow), so each reply is stamped before it, and a mark-all
// through it, whose now() follows it on that clock, stores it as it was sent.
type inboxReadSeed struct {
	handler                        http.Handler
	database                       *store.Store
	first, second, other, document string
	firstIssue, secondIssue        string
	agent, agentReply              string
	cutoff                         time.Time
}

// seedInboxRead builds that Inbox on a server whose session s1 is live, so the Agent thread's
// message reaches it and its reply comes back.
func seedInboxRead(t *testing.T) inboxReadSeed {
	t.Helper()
	return seedInboxReadOn(t, testServerOptions{})
}

// seedHeldInboxRead is seedInboxRead on a server whose mark-all and dismissal statements are
// bounded by pastTheRun rather than inboxReadStatementTimeout's ten seconds, so the test binary's
// deadline is the one bound a dismissal a row holds behind its lock has. A row that holds a
// dismissal behind a lock of its own takes its steps - a write, a reply reaching its queue - while
// Postgres counts that bound from the moment the dismissal queued, so on the real bound a loaded
// machine that took ten seconds over them answered a correct run 500.
func seedHeldInboxRead(t *testing.T) inboxReadSeed {
	t.Helper()
	return seedInboxReadOn(t, testServerOptions{inboxStatementBound: pastTheRun})
}

// seedInboxReadOn is seedInboxRead on a server built from options, with the live session's
// listener set on them.
func seedInboxReadOn(t *testing.T, options testServerOptions) inboxReadSeed {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	options.envoyURL = listener.URL
	handler, database, _ := newTestServer(t, options)
	seed := inboxReadSeed{handler: handler, database: database}

	first := createInteractionIssue(t, handler, "TEST", "Mark all", "A spec")
	setIssuePriority(t, handler, first.Key, 0)
	seed.firstIssue = first.Key
	seed.first = seedUnreadThread(t, handler, "/api/v1/issues/"+first.Key+"/comments", "Ready to ship?")
	second := createAnswerListIssue(t, handler, "Second")
	setIssuePriority(t, handler, second.Key, 1)
	seed.secondIssue = second.Key
	seed.second = seedUnreadThread(t, handler, "/api/v1/issues/"+second.Key+"/comments", "Who reviews this?")
	other := createInteractionIssue(t, handler, "OTHER", "Elsewhere", "A spec")
	seed.other = seedUnreadThread(t, handler, "/api/v1/issues/"+other.Key+"/comments", "Is the runbook current?")
	document := createProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n\nStep one.\n")
	seed.document = seedUnreadThread(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", "Does step one still hold?")

	agentRoot, agentReply := agentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	seed.agent, seed.agentReply = agentRoot.ID, agentReply.ID

	seed.cutoff = databaseNow(t, database.Pool)
	return seed
}

// seedUnreadThread is one comment thread Alice wrote in that a session has replied in since: one
// unread Reply row, whatever owner the comments path names.
func seedUnreadThread(t *testing.T, handler http.Handler, path, body string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("seed %s on %s: status=%d body=%s", body, path, response.Code, response.Body.String())
	}
	root := decodeBody[model.Comment](t, response)
	sessionComment(t, handler, path, map[string]any{"body": "Yes.", "reply_to": root.ID})
	return root.ID
}

// unreadThreads is the thread ids the Inbox still shows the caller, of both kinds.
func unreadThreads(t *testing.T, handler http.Handler, login string) []string {
	t.Helper()
	page := getMyReplies(t, handler, login, "?kind=reply,agent")
	threads := []string{}
	for _, row := range page.Rows {
		threads = append(threads, row.ThreadID)
	}
	slices.Sort(threads)
	return threads
}

// One request marks every unread thread the list route would answer, loaded on a page or not,
// whose newest reply is at or before the mark: the Reply threads of every owner and the Agent
// thread, whose replies are marked by id. What it leaves alone: a thread written in since the
// mark, an open ask on an open issue assigned to the caller (no Reply row of theirs: the Inbox
// lists it in Waiting on you), a thread already read past the mark, and every session's own read
// mark. It answers the number of threads it marked and appends one event per project and one per
// session it touched; a second request, which moves nothing, answers 0 and appends none.
func TestInboxReadMarksEveryUnreadThreadThroughTheMark(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database

	// An open ask on Alice's own open issue, with a session's reply in its thread: the Inbox
	// shows it in Waiting on you, so it is no Reply row and no mark-all touches it.
	assignIssue(t, handler, seed.firstIssue, "alice")
	ask := createAnswerListAsk(t, handler, seed.firstIssue, "Which way on the deploy?")
	createThreadComment(t, handler, seed.firstIssue, map[string]any{"body": "Why ask?", "ask_id": ask.ID}, "alice")
	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "Because.", "ask_id": ask.ID})

	// A thread Alice read further than the mark she is about to send, and one written in after
	// it: the first keeps its later mark, the second stays unread.
	alreadyRead := seedUnreadThread(t, handler, "/api/v1/issues/"+seed.secondIssue+"/comments", "Read already?")
	later := seedUnreadThread(t, handler, "/api/v1/issues/"+seed.secondIssue+"/comments", "Not yet read?")
	cutoff := databaseNow(t, database.Pool)
	if response := markThreadRead(t, handler, "alice", alreadyRead, cutoff.Add(time.Second)); response.Code != http.StatusNoContent {
		t.Fatalf("read %s past the mark: status=%d body=%s", alreadyRead, response.Code, response.Body.String())
	}
	readFurther, _ := threadMark(t, database, "alice", alreadyRead)
	sessionComment(t, handler, "/api/v1/issues/"+seed.secondIssue+"/comments",
		map[string]any{"body": "One more thing.", "reply_to": later})

	agentStates := countEvents(t, database, "user_agent_state.updated")
	if marked := markedThrough(t, handler, "alice", cutoff, nil); marked != 5 {
		t.Fatalf("marked = %d, want the four Reply threads and the Agent thread", marked)
	}
	if left := unreadThreads(t, handler, "alice"); !slices.Equal(left, []string{later}) {
		t.Fatalf("still unread = %#v, want the thread written in after the mark alone", left)
	}
	for _, thread := range []string{seed.first, seed.second, seed.other, seed.document} {
		if through, unread := threadMark(t, database, "alice", thread); unread || through.Before(seed.cutoff) {
			t.Fatalf("thread %s = %s unread=%v, want it read through the mark", thread, through, unread)
		}
	}
	if through, _ := threadMark(t, database, "alice", alreadyRead); !through.Equal(readFurther) {
		t.Fatalf("the thread read past the mark moved back to %s, want %s", through, readFurther)
	}
	if _, unread := threadMark(t, database, "alice", ask.ID); !unread {
		t.Fatalf("the open ask's thread was marked read, want the Inbox's Waiting on you row left alone")
	}

	// The Agent thread's replies are read by id, and no session's own read mark moves, so a reply
	// the Inbox never listed stays unread in the live conversation.
	if read := countRows(t, database, `
		select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1
	`, seed.agentReply); read != 1 {
		t.Fatalf("%d rows for the agent reply, want the one the mark wrote", read)
	}
	if marks := countRows(t, database, `select count(*) from user_agent_read where login = 'alice'`); marks != 0 {
		t.Fatalf("%d user_agent_read rows, want none: a mark-all moves no session's read mark", marks)
	}

	// One event per project touched, naming no thread, and one per session.
	if projects := markAllProjects(t, database); !slices.Equal(projects, []string{"OTHER", "TEST"}) {
		t.Fatalf("mark-all events = %#v, want one for each project it touched", projects)
	}
	if got := countEvents(t, database, "user_agent_state.updated"); got != agentStates+1 {
		t.Fatalf("%d user_agent_state.updated events, want one for the session it touched", got-agentStates)
	}

	// The same request again moves nothing: it answers 0 and announces nothing.
	if marked := markedThrough(t, handler, "alice", cutoff, nil); marked != 0 {
		t.Fatalf("the second mark-all marked %d, want 0", marked)
	}
	if projects := markAllProjects(t, database); !slices.Equal(projects, []string{"OTHER", "TEST"}) {
		t.Fatalf("mark-all events = %#v after a request that moved nothing, want the first request's two", projects)
	}
	if got := countEvents(t, database, "user_agent_state.updated"); got != agentStates+1 {
		t.Fatalf("a mark-all that moved nothing appended %d agent events, want none", got-agentStates-1)
	}
}

// Each narrowing marks what the list route would answer under the same one, and nothing else. An
// Agent thread has no issue, no document, no project and no priority, so every narrowing but kind
// leaves it unread; a Reply thread has no urgency, so an urgency the Inbox can filter by marks
// nothing at all. Each narrowing marks a seed of its own, on a server and a database of its own,
// so the five run in parallel.
func TestInboxReadMarksOnlyWhatTheNarrowingNames(t *testing.T) {
	t.Parallel()
	t.Run("kind", func(t *testing.T) {
		t.Parallel()
		seed := seedInboxRead(t)
		if marked := markedThrough(t, seed.handler, "alice", seed.cutoff, map[string]any{"kind": []string{"reply"}}); marked != 4 {
			t.Fatalf("marked = %d, want the four Reply threads", marked)
		}
		if left := unreadThreads(t, seed.handler, "alice"); !slices.Equal(left, []string{seed.agent}) {
			t.Fatalf("still unread = %#v, want the Agent thread alone", left)
		}
	})
	t.Run("issue", func(t *testing.T) {
		t.Parallel()
		seed := seedInboxRead(t)
		if marked := markedThrough(t, seed.handler, "alice", seed.cutoff, map[string]any{"issue": seed.firstIssue}); marked != 1 {
			t.Fatalf("marked = %d, want that issue's one thread", marked)
		}
		left := unreadThreads(t, seed.handler, "alice")
		want := []string{seed.second, seed.other, seed.document, seed.agent}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Fatalf("still unread = %#v, want every thread outside the issue", left)
		}
	})
	t.Run("priority", func(t *testing.T) {
		t.Parallel()
		seed := seedInboxRead(t)
		if marked := markedThrough(t, seed.handler, "alice", seed.cutoff, map[string]any{"priority": []string{"P0"}}); marked != 1 {
			t.Fatalf("marked = %d, want the P0 issue's one thread", marked)
		}
		left := unreadThreads(t, seed.handler, "alice")
		want := []string{seed.second, seed.other, seed.document, seed.agent}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Fatalf("still unread = %#v, want the P1 thread, the ones with no priority and the Agent thread", left)
		}
	})
	t.Run("project", func(t *testing.T) {
		t.Parallel()
		seed := seedInboxRead(t)
		if marked := markedThrough(t, seed.handler, "alice", seed.cutoff, map[string]any{"project": []string{"TEST"}}); marked != 3 {
			t.Fatalf("marked = %d, want TEST's two issue threads and its document thread", marked)
		}
		left := unreadThreads(t, seed.handler, "alice")
		want := []string{seed.other, seed.agent}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Fatalf("still unread = %#v, want the other project's thread and the Agent thread", left)
		}
	})
	t.Run("urgency", func(t *testing.T) {
		t.Parallel()
		seed := seedInboxRead(t)
		if marked := markedThrough(t, seed.handler, "alice", seed.cutoff, map[string]any{"urgency": []string{"high"}}); marked != 0 {
			t.Fatalf("marked = %d, want none: no thread of either kind carries an urgency", marked)
		}
		if left := unreadThreads(t, seed.handler, "alice"); len(left) != 5 {
			t.Fatalf("still unread = %#v, want all five threads", left)
		}
		if projects := markAllProjects(t, seed.database); len(projects) != 0 {
			t.Fatalf("mark-all events = %#v, want none", projects)
		}
	})
}

// Every refusal, by status and code: the mark itself - the one ahead of the server's clock is a
// second past the minute the product allows (agentStateCutoffSkew) on that clock, a fake that
// stands still an hour behind the wall clock, so it stays past it however late the request reaches
// the server - the two owner narrowings together, an unknown value in any list - the empty kind
// among them, which only the list route's own split of an absent ?kind= stands for - a document id
// that is not one, and a session, for whom the Inbox is nobody's.
func TestInboxReadRefusesWhatItCannotMark(t *testing.T) {
	t.Parallel()
	// The fake stands an hour behind the wall clock, so a route that judged a mark on the wall
	// clock in place of its own clock would accept the "mark ahead" row's mark (nearly an hour
	// behind the wall clock) and the row would fail; with the fake at the wall clock's moment,
	// such a defect failed the row only when more than a second of wall time passed before the
	// request.
	fake := clocktest.New(time.Now().Add(-time.Hour))
	handler, _, _ := newTestServer(t, testServerOptions{clock: fake})
	issue := createInteractionIssue(t, handler, "TEST", "Refusals", "A spec")
	// The server judges each mark on the fake, which stands still an hour behind the wall clock,
	// so the other rows' mark is the fake's own moment. A wall-clock read stands more than the
	// allowance ahead of it, and the route would then answer INVALID_STATE before the query check.
	now := fake.Now().UTC().Format(time.RFC3339Nano)
	for name, refusal := range map[string]struct {
		body map[string]any
		code string
	}{
		"no mark":         {map[string]any{}, "INVALID_STATE"},
		"unreadable mark": {map[string]any{"read_through": "yesterday"}, "INVALID_STATE"},
		// One second past the one-minute allowance (agentStateCutoffSkew) on the server's own
		// clock, which stands still, so the mark stays past it however slowly the run goes. The
		// offset is written out and not derived from agentStateCutoffSkew, so a change to that
		// constant fails this test.
		"mark ahead":       {map[string]any{"read_through": fake.Now().Add(time.Minute + time.Second).UTC().Format(time.RFC3339Nano)}, "INVALID_STATE"},
		"both owners":      {map[string]any{"read_through": now, "issue": issue.Key, "artifact": "7c9e6679-7425-40de-944b-e07fc1f90ae7"}, "INVALID_QUERY"},
		"unknown kind":     {map[string]any{"read_through": now, "kind": []string{"ask"}}, "INVALID_QUERY"},
		"empty kind":       {map[string]any{"read_through": now, "kind": []string{""}}, "INVALID_QUERY"},
		"unknown priority": {map[string]any{"read_through": now, "priority": []string{"P9"}}, "INVALID_QUERY"},
		"unknown urgency":  {map[string]any{"read_through": now, "urgency": []string{"urgent"}}, "INVALID_QUERY"},
		"unreadable owner": {map[string]any{"read_through": now, "artifact": "not-a-uuid"}, "INVALID_QUERY"},
	} {
		t.Run(name, func(t *testing.T) {
			response := postInboxRead(t, handler, "alice", refusal.body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refusal.code+`"`) {
				t.Fatalf("status=%d body=%s, want 400 %s", response.Code, response.Body.String(), refusal.code)
			}
		})
	}
	bearer := sessionRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": now})
	if bearer.Code != http.StatusForbidden {
		t.Fatalf("a session's mark-all: status=%d body=%s, want 403", bearer.Code, bearer.Body.String())
	}
}

// A mark-all and a session's reply in one of the threads it marks, at once: neither waits on the
// other forever, the mark is never lost and the reply's time is never lost either. The owner is
// what orders this pair (the lock order is markInboxReadThreads'): the mark-all takes the
// thread's issue in shared mode before it touches any user_threads row, and the comment writer
// holds that issue's lock exclusively while its trigger moves those rows, so one of the two
// waits at the issue holding nothing the other wants.
func TestInboxReadRacingASessionReply(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Race", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Racing"}, "alice")
	sessionComment(t, handler, comments, map[string]any{"body": "Reply", "reply_to": root.ID})
	marks := 0
	for round := range raceRounds {
		before, _ := threadMark(t, database, "alice", root.ID)
		mark := databaseNow(t, database.Pool)
		marked, replied := race(t, round,
			func() *httptest.ResponseRecorder {
				return postInboxRead(t, handler, "alice", map[string]any{
					"read_through": mark.UTC().Format(time.RFC3339Nano),
				})
			},
			func() *httptest.ResponseRecorder {
				return sessionRequest(t, handler, http.MethodPost, comments, map[string]any{
					"body": "Reply", "reply_to": root.ID, "actor": sessionActor(),
				})
			})
		if marked.Code != http.StatusOK || replied.Code != http.StatusCreated {
			t.Fatalf("round %d: mark-all %d %s, reply %d %s", round, marked.Code, marked.Body.String(), replied.Code, replied.Body.String())
		}
		marks += markedBy(t, marked)
		reply := decodeBody[model.Comment](t, replied)
		through, repliedAt := readThrough(t, database, root.ID)
		if through.Before(before) {
			t.Fatalf("round %d: read mark %s moved back from %s", round, through, before)
		}
		if repliedAt == nil || repliedAt.Before(reply.CreatedAt) {
			t.Fatalf("round %d: replied_at %v lost the reply at %s", round, repliedAt, reply.CreatedAt)
		}
	}
	if marks == 0 {
		t.Fatalf("over %d rounds the mark-all marked nothing: the race never took the write path", raceRounds)
	}
}

// A mark-all and one thread's own PUT /api/v1/me/threads/{id}/read, for the same person and a
// thread the mark-all marks, at once. Both move that user_threads row and both append under its
// project, and the two take those in opposite orders: the mark-all its rows and then their
// projects, the one-thread mark the project and then its row, so that it waits for the project
// holding no transaction id (putThreadRead, api/replies.go). What orders them is the thread's
// owner, which the mark-all takes in shared mode and the one-thread mark exclusively
// (markInboxReadThreads), so one of the two waits there holding neither the row nor the
// project. Without that, a round where one held the row while the other held the project would
// die of a deadlock (40P01) its caller answers 500.
//
// A second unread thread in the same project keeps the mark-all on its write path whichever of
// the two reaches the shared row first: it marks that thread every round, so it takes the
// project lock every round, which is the lock the pair would cross on.
func TestInboxReadRacingOneThreadsOwnMark(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Mark race", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	shared := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Racing"}, "alice")
	other := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Also racing"}, "alice")
	for round := range raceRounds {
		// A session's reply in each thread leaves both of Alice's rows unread again.
		sessionComment(t, handler, comments, map[string]any{"body": "Reply", "reply_to": shared.ID})
		sessionComment(t, handler, comments, map[string]any{"body": "Reply", "reply_to": other.ID})
		mark := databaseNow(t, database.Pool)
		all, one := race(t, round,
			func() *httptest.ResponseRecorder {
				return postInboxRead(t, handler, "alice", map[string]any{
					"read_through": mark.UTC().Format(time.RFC3339Nano),
				})
			},
			func() *httptest.ResponseRecorder { return markThreadRead(t, handler, "alice", shared.ID, mark) })
		if all.Code != http.StatusOK || one.Code != http.StatusNoContent {
			t.Fatalf("round %d: mark-all %d %s, thread mark %d %s",
				round, all.Code, all.Body.String(), one.Code, one.Body.String())
		}
		marked := markedBy(t, all)
		if marked == 0 {
			t.Fatalf("round %d: the mark-all marked nothing, so it never took the write path", round)
		}
		// Each thread is read through the mark both writers wrote, whichever of them moved the
		// shared row: a mark that landed is never lost, and a mark that moves forward every
		// round can never have moved back. Both rows are read in one query (threadStates).
		states := threadStates(t, database, "alice", []string{shared.ID, other.ID})
		for name, thread := range map[string]string{"the shared thread": shared.ID, "the other thread": other.ID} {
			through, unread := states[thread].readThrough, states[thread].unread
			if through.Before(mark.Truncate(time.Microsecond)) || unread {
				t.Fatalf("round %d: %s's read mark %s lost the mark %s (unread %v)", round, name, through, mark, unread)
			}
		}
	}
}

// inboxReadRaceThreads is how many threads the two presses below share. A press that holds one
// row leaves the other nothing to wait for, so the set has to be big enough that the press
// reading in heap order is holding most of it by the time it reaches the row both wait on.
const inboxReadRaceThreads = 24

// markAllOnPlan mounts a second server on deps's database whose connections scan user_threads
// with plan alone (storetest.Planned), so two presses of Mark all read reach the caller's rows
// in two orders: a press on the index pool through the primary key, in thread_id order, and one
// on the sequential pool in heap order. That is the pair production takes - a large press's
// custom plan is a bitmap heap scan, a small one's and the generic plan an index scan on the
// primary key - and with random thread ids the two orders disagree.
//
// Its mark-all and dismissal statements are bounded by pastTheRun rather than
// inboxReadStatementTimeout's ten seconds (server.inboxStatementBound, as seedHeldInboxRead
// bounds its server's): a press held behind a gate row runs under that bound from the moment it
// queues, while the test waits for the second request to queue beside it, so on the real bound a
// loaded machine that took ten seconds before the second one queued answered a correct round 500.
// No verdict of these tests is that bound's.
func markAllOnPlan(t *testing.T, deps Deps, plan storetest.Plan) http.Handler {
	t.Helper()
	deps.Store = &store.Store{Pool: storetest.Planned(t, deps.Store.Pool, plan)}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	served.inboxStatementBound = pastTheRun
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	return mux
}

// unreadAgain puts Alice's rows back behind their newest reply, which is the state a press
// marks, and lays them out in the heap in descending thread_id order, which is what gives the
// two presses two scan orders to disagree about.
//
// It deletes the rows and inserts them again rather than updating them in place. An update
// writes each new row version where its own scan reaches it only while the page has room
// elsewhere; once these rows have been rewritten a few times each new version fits in the slot
// its old one left, so the heap settles into whatever order it is already in - ascending,
// after the first press reads them through the primary key - and no re-lay moves it again.
// An insert appends in the order it is given, so the layout is this statement's to decide.
// `unread` is generated, so it is not written.
func unreadAgain(t *testing.T, database *store.Store, threads []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with lifted as (
			delete from user_threads
			where login = 'alice' and thread_id = any($1::uuid[])
			returning login, thread_id, kind, project_key, issue_key, artifact_id, replied_at,
			          last_reply_id
		)
		insert into user_threads (
			login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at,
			last_reply_id
		)
		select login, thread_id, kind, project_key, issue_key, artifact_id,
		       replied_at - interval '1 second', replied_at, last_reply_id
		from lifted order by thread_id desc
	`, threads); err != nil {
		t.Fatalf("leave the threads unread again: %v", err)
	}
}

// heapOrder is the order a sequential scan of user_threads reaches threads in, which is the
// order the press on the sequential pool locks them in.
func heapOrder(t *testing.T, database *store.Store, threads []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select thread_id::text from user_threads
		where login = 'alice' and thread_id = any($1::uuid[])
		order by ctid
	`, threads)
	if err != nil {
		t.Fatalf("read the caller's rows in heap order: %v", err)
	}
	heap, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the caller's rows in heap order: %v", err)
	}
	if len(heap) != len(threads) {
		t.Fatalf("the heap holds %d of the %d threads", len(heap), len(threads))
	}
	return heap
}

// raceGateAttempts is how many times raceGate re-lays the rows looking for a layout the two
// presses disagree about. One update usually leaves the heap in descending thread id order, but
// a row whose new version fits in its own page keeps its place, so a round can come back in
// ascending order, where no crossing set exists. Ten attempts: the layout that defeats the gate
// turned up about one round in seven, so ten independent re-lays leave a failure this test
// cannot cause in any run anyone will see, and a layout that never crosses in ten is a real
// answer rather than a flake.
const raceGateAttempts = 10

// raceGate picks the row both presses wait on and the threads this round leaves unread for
// them to mark. The gate has to be the lowest thread id of that set, so the press reading
// through the primary key reaches it holding nothing, and it has to sit behind rows of the set
// in the heap, so the press reading in heap order is holding some of them when it gets there.
// Every set that satisfies both is a cycle; the largest is taken, which is every thread
// whenever the lowest id is not the first row of the heap.
//
// The layout is read each round rather than arranged: an update writes a row's new version
// wherever its page has room, so a round that rewrote the rows can have reordered them - and a
// round that left them in ascending thread id order offers no cycle at all. That is not a
// failure of the change under test, so this re-lays the rows and reads the heap again rather
// than failing the round, and gives up only when no attempt crosses.
func raceGate(t *testing.T, database *store.Store, threads []string) (string, []string) {
	t.Helper()
	for attempt := range raceGateAttempts {
		if attempt > 0 {
			unreadAgain(t, database, threads)
		}
		heap := heapOrder(t, database, threads)
		gate, marked := "", []string(nil)
		for position, candidate := range heap {
			above, behind := []string{candidate}, 0
			for other, thread := range heap {
				if thread > candidate {
					above = append(above, thread)
					if other < position {
						behind++
					}
				}
			}
			if behind > 0 && len(above) > len(marked) {
				gate, marked = candidate, above
			}
		}
		if gate != "" {
			slices.Sort(marked)
			return gate, marked
		}
	}
	t.Fatalf(
		"after %d re-lays the heap still holds the threads in thread id order, so the two presses would agree",
		raceGateAttempts,
	)
	return "", nil
}

// markThreadsRead takes the threads this round leaves out past their newest reply, so neither
// press reads them and neither locks them. A round that marks every thread leaves none out, and
// writes nothing.
func markThreadsRead(t *testing.T, database *store.Store, threads []string) {
	t.Helper()
	if len(threads) == 0 {
		return
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update user_threads set read_through = now()
		where login = 'alice' and thread_id = any($1::uuid[])
	`, threads); err != nil {
		t.Fatalf("mark the threads this round leaves out read: %v", err)
	}
}

// gateHold is one transaction a test holds open on a connection of its own: a row taken the way
// a write takes it, so a request that locks that row queues behind this transaction, or a write
// of the test's own left uncommitted, which is what a reply in flight is (holdSessionReply,
// api/inbox_dismiss_race_test.go). Ending the hold starts whatever queued behind it moving.
type gateHold struct {
	tx pgx.Tx
	// ended is why release and commit each run once however many callers ask: a round releases
	// the hold as soon as the requests it holds have queued (raceBehindGate), and the cleanup
	// beginGateHold registers is the safety net for a round that fails before that. Rolling one
	// transaction back twice returns its connection to the pool twice, and the second roll back
	// then reads a connection another request has taken and written on - a data race
	// `go test -race` reports and fails on - so a hold that committed is never rolled back
	// either.
	ended *sync.Once
}

// release rolls the hold back, which is how a gate ends: whatever the hold wrote is dropped and
// the queue behind it moves.
func (hold gateHold) release() {
	hold.ended.Do(func() { _ = hold.tx.Rollback(context.Background()) })
}

// commit lands what the hold wrote instead, which is how a held writer ends: the row it wrote and
// every trigger that ran over it become visible to everybody at that moment, which is the moment
// a test of a window picks.
func (hold gateHold) commit(t *testing.T) {
	t.Helper()
	hold.ended.Do(func() {
		if err := hold.tx.Commit(context.Background()); err != nil {
			t.Errorf("commit the transaction this test held: %v", err)
		}
	})
}

// beginGateHold opens that transaction and registers its one roll back. what names what is being
// held, which is what a failure to open or to hold it reports.
func beginGateHold(t *testing.T, database *store.Store, what string) gateHold {
	t.Helper()
	held, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction holding %s: %v", what, err)
	}
	hold := gateHold{tx: held, ended: &sync.Once{}}
	t.Cleanup(hold.release)
	return hold
}

// holdGateRow is that transaction with one row taken by statement, the `for no key update` a
// write over that row takes: every gate these tests hold is one such row, and which table it
// stands in is the step of the lock order the gate sits at (markInboxReadThreads).
func holdGateRow(t *testing.T, database *store.Store, what, statement string, args ...any) gateHold {
	t.Helper()
	hold := beginGateHold(t, database, what)
	if _, err := hold.tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	return hold
}

// holdGateThread holds the caller's own row for one thread, which is step 3 of that order: a
// press or a dismiss queued there has taken every lock before it and written nothing.
func holdGateThread(t *testing.T, database *store.Store, gate string) gateHold {
	t.Helper()
	return holdGateRow(t, database, "the gate thread's row", `
		select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update
	`, gate)
}

// raceBehindGate starts first and second at once, each on a goroutine of its own (startRequest),
// waits until both queue behind the row held holds, releases it, and answers what each answered,
// with how many backends were queued behind the hold when it let them go. names says which request
// each is, for the failures.
//
// The wait runs on the test's goroutine (testwait.Until) and reads the backends queued behind the
// hold through the hold's own transaction (storetest.LockWaiters, as storetest.WaitForLockWaiters
// reads them). It ends once two have queued, or once either request has answered: a request that
// answers while the gate is held never queued behind it, so the round cannot cross, and the test
// fails at once with what that request answered rather than waiting out the binary's deadline for
// a queue that never forms. Once the wait has ended, the gate is released and both answers are
// taken (testwait.Receive) before the round fails or goes on, so no request outlives its round. A
// wait that gives up fails the test before that: the gate is then released by the cleanup
// beginGateHold registered, and the two requests answer after the round. The one bound of each
// wait is the test binary's deadline less testwait's margin.
func raceBehindGate(
	t *testing.T, round int, held gateHold, names [2]string, first, second func() *httptest.ResponseRecorder,
) (*httptest.ResponseRecorder, *httptest.ResponseRecorder, int) {
	t.Helper()
	requests := [2]*pendingRequest{startRequest(first), startRequest(second)}
	type gateQueue struct {
		waiting int
		err     error
		// early is the request that answered while the gate was held, or -1 for none.
		early int
	}
	queue := testwait.Until(t, fmt.Sprintf(
		"round %d: %s and %s to queue behind the gate row, or one of them to answer (the queue last read)",
		round, names[0], names[1],
	), func() (gateQueue, bool) {
		for which, request := range requests {
			if request.finished() {
				return gateQueue{early: which}, true
			}
		}
		waiting, err := storetest.LockWaiters(context.Background(), held.tx)
		return gateQueue{waiting: waiting, err: err, early: -1}, err != nil || waiting >= 2
	})
	held.release()
	for which, request := range requests {
		testwait.Receive(t, fmt.Sprintf("round %d: %s to answer once the gate row was released", round, names[which]), request.done)
	}
	if queue.err != nil {
		t.Fatalf("round %d: read the backends queued behind the gate row: %v", round, queue.err)
	}
	if queue.early >= 0 {
		early := requests[queue.early].response
		t.Fatalf("round %d: %s answered %d %s while the gate row was held, so it never queued behind it",
			round, names[queue.early], early.Code, early.Body.String())
	}
	return requests[0].response, requests[1].response, queue.waiting
}

// Two Mark all read presses by one person over the same threads, at once, with their query
// plans forced apart (markAllOnPlan): two tabs, two devices, or a narrowed press racing an
// unfiltered one. Both take the same owner's lock in shared mode, which orders nothing, and
// both move the same user_threads rows, so those rows are all that can order the pair - which
// is what the lock pass in thread_id order does (markInboxReadThreads, inboxReadLockThreads).
//
// The crossing is made rather than waited for. Each round picks the row both presses wait on
// and the threads they mark (raceGate), holds that row on a connection of the test's own and
// lets both presses queue behind it (raceBehindGate): the press reading through the primary key
// reaches it first, holding nothing, and the press reading in heap order reaches it holding rows
// of the set. Rolling the hold back then starts the first press inside the second's scan.
// Without the lock pass the first walks up into rows the second holds while the second waits for
// the row the first was just given, and Postgres breaks the cycle with a 40P01 its caller answers
// 500. With it the two queue at the same row in the same order, and one simply follows the other.
//
// The two presses carry marks a millisecond apart, so one of them moves every row whichever
// order they commit in. The marks are read off the database's clock (databaseNow), the one each
// press's now() reads, so the earlier is never later than the now() of either press.
func TestInboxReadRacingAnotherMarkAll(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Two presses", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := make([]string, 0, inboxReadRaceThreads)
	for index := range inboxReadRaceThreads {
		threads = append(threads, seedUnreadThread(t, handler, comments, fmt.Sprintf("Racing %d?", index)))
	}
	byThreadID := markAllOnPlan(t, deps, storetest.IndexScan)
	byHeap := markAllOnPlan(t, deps, storetest.SequentialScan)
	for round := range raceRounds {
		unreadAgain(t, database, threads)
		gate, marks := raceGate(t, database, threads)
		markThreadsRead(t, database, slices.DeleteFunc(slices.Clone(threads), func(thread string) bool {
			return slices.Contains(marks, thread)
		}))
		mark := databaseNow(t, database.Pool)
		later := mark.Add(time.Millisecond)
		held := holdGateThread(t, database, gate)
		first, second, queued := raceBehindGate(t, round, held,
			[2]string{"the press in thread_id order", "the press in heap order"},
			func() *httptest.ResponseRecorder {
				return postInboxRead(t, byThreadID, "alice", map[string]any{
					"read_through": mark.UTC().Format(time.RFC3339Nano),
				})
			},
			func() *httptest.ResponseRecorder {
				return postInboxRead(t, byHeap, "alice", map[string]any{
					"read_through": later.UTC().Format(time.RFC3339Nano),
				})
			})
		if queued != 2 {
			t.Fatalf("round %d: %d presses queued on the gate row, want both of them", round, queued)
		}
		if first.Code != http.StatusOK || second.Code != http.StatusOK {
			t.Fatalf("round %d: the press in thread_id order %d %s, the press in heap order %d %s",
				round, first.Code, first.Body.String(), second.Code, second.Body.String())
		}
		// Between them the two presses mark every thread. Which of them marks it depends on
		// where the other's commit falls: a press that reads after the other committed finds
		// nothing unread and marks none, and one that reads before it marks what is left to
		// move, so only the sum is fixed.
		marked := markedBy(t, first) + markedBy(t, second)
		if marked < len(marks) {
			t.Fatalf("round %d: the two presses marked %d threads between them, want at least %d",
				round, marked, len(marks))
		}
		// Every thread is read through at least the first press's mark, whichever press moved
		// it: a mark is stored as no later than the server's own now(), so the second press's
		// millisecond of lead is spent as often as it is stored, and no mark is ever lost. The
		// round's threads are read in one query (threadStates).
		states := threadStates(t, database, "alice", marks)
		for _, thread := range marks {
			through, unread := states[thread].readThrough, states[thread].unread
			if through.Before(mark.Truncate(time.Microsecond)) || unread {
				t.Fatalf("round %d: thread %s's read mark %s lost the mark %s (unread %v)",
					round, thread, through, mark, unread)
			}
		}
	}
}

// A Mark all read that moved threads of two projects appends one event on each, and takes both
// projects' owner locks in one statement, sorted by lock key, before the first append
// (commitInboxMarks, events.Broker.LockOwners). It never holds one project's lock while it waits
// for the other's against a writer that takes them in that order. The test is that writer: the two
// projects are named so that their events are appended in the opposite order to their lock keys',
// it holds the project whose lock sorts first, and once the press waits it takes the other. A press
// whose appends took the projects as they reached them would hold the second project's lock while
// it waited for the first's, and Postgres would break the cycle as a deadlock.
func TestAMarkAllOverTwoProjectsTakesTheirLocksInLockKeyOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
	// Two project keys whose order by name, which the events follow, is the opposite of their
	// order by lock key.
	candidates := []string{"PA", "PB", "PC", "PD", "PE", "PF", "PG", "PH"}
	var named, sorted string
	for _, first := range candidates {
		for _, second := range candidates {
			if first >= second || named != "" {
				continue
			}
			var inverted bool
			if err := database.Pool.QueryRow(ctx, `select hashtext($1) > hashtext($2)`,
				store.ProjectOwner(first).LockKey(), store.ProjectOwner(second).LockKey()).Scan(&inverted); err != nil {
				t.Fatalf("order the lock keys: %v", err)
			}
			if inverted {
				named, sorted = first, second
			}
		}
	}
	if named == "" {
		t.Fatal("no two candidate projects order differently by name and by lock key")
	}
	for _, project := range []string{named, sorted} {
		issue := createInteractionIssue(t, handler, project, "Unread in "+project, "A spec")
		seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Read me in "+project+"?")
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(sorted)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", sorted, err)
	}
	// The press's mark is read here, on the test's goroutine, off the clock that stamped both
	// replies (databaseNow).
	through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- postInboxRead(t, handler, "alice", map[string]any{"read_through": through})
	}()
	if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, "the Mark all read", answered); answeredEarly {
		t.Fatalf("the press answered %d %s while this test held %s's owner lock", early.Code, early.Body.String(), sorted)
	}
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(named)); err != nil {
		t.Fatalf("the other writer could not take %s's owner lock behind %s's: %v; the press held %s's lock while "+
			"it waited for %s's, against the lock-key order", named, sorted, err, named, sorted)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the other writer: %v", err)
	}
	if response := awaitResponse(t, answered); response.Code != http.StatusOK || markedBy(t, response) != 2 {
		t.Fatalf("the press once the other writer committed: status=%d body=%s, want both threads marked",
			response.Code, response.Body.String())
	}
}

// The Inbox's mark-all transaction bounds every statement at inboxReadStatementTimeout
// (boundInboxStatements), its owner-lock waits included (store.QueueLockWait,
// store.LiftDefaultStatementTimeout): the helper lifts only the role's default and keeps a bound
// the transaction set of its own. With the test server's inboxStatementBound well below the role's
// default, a held issue owner lock ends the mark-all's request with SQLSTATE 57014 at that bound
// while the holder still holds the lock, and a holder let go before a longer bound lets the same
// request succeed and mark the thread.
func TestTheInboxsLockWaitsKeepItsOwnBound(t *testing.T) {
	// Not parallel: swaps the default logger (captureLog) and measures a wall-clock wait against a
	// 200 ms statement bound.
	ctx := context.Background()
	const (
		shortBound  = 200 * time.Millisecond
		pastBound   = 500 * time.Millisecond
		longerBound = 5 * time.Second
	)
	t.Run("ends at the Inbox's own bound while the owner lock is held", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{
			settle:              time.Hour,
			inboxStatementBound: shortBound,
		})
		if roleDefault := storetest.StatementTimeoutIn(t, database.Pool, "at the role's default"); roleDefault <= pastBound {
			t.Fatalf("role default statement_timeout = %s, want longer than %s so the Inbox's own %s bound is what ends the wait",
				roleDefault, pastBound, shortBound)
		}
		issue := createInteractionIssue(t, handler, "INBX", "Inbox kept bound", "A spec")
		seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still bounded?")
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}

		logged := captureLog(t)
		answered := make(chan *httptest.ResponseRecorder, 1)
		began := time.Now()
		go func() {
			answered <- postInboxRead(t, handler, "alice", map[string]any{"read_through": through})
		}()
		response, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, "the Mark all read", answered)
		if !answeredEarly {
			select {
			case response = <-answered:
			case <-time.After(pastBound):
				_ = holder.Commit(ctx)
				response = awaitResponse(t, answered)
				t.Fatalf("mark-all did not end within %s after queuing under its %s bound (answered %d %s after the holder let go): the owner-lock wait lifted the Inbox's bound",
					pastBound, shortBound, response.Code, response.Body.String())
			}
		}
		elapsed := time.Since(began)
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("mark-all answered %d %s after %s, want 500 from its %s statement_timeout",
				response.Code, response.Body.String(), elapsed, shortBound)
		}
		if elapsed < shortBound {
			t.Fatalf("mark-all failed after %s, before its %s bound: %s", elapsed, shortBound, logged.String())
		}
		logText := logged.String()
		if !strings.Contains(logText, "SQLSTATE 57014") || !strings.Contains(logText, "lock the marked threads' issues") {
			t.Fatalf("mark-all's failure log did not record SQLSTATE 57014 on the issue owner lock wait:\n%s", logText)
		}
	})
	t.Run("succeeds when the holder lets go before the bound", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{
			settle:              time.Hour,
			inboxStatementBound: longerBound,
		})
		issue := createInteractionIssue(t, handler, "INBX", "Inbox released", "A spec")
		seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Released in time?")
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}

		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- postInboxRead(t, handler, "alice", map[string]any{"read_through": through})
		}()
		if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, "the Mark all read", answered); answeredEarly {
			t.Fatalf("mark-all answered %d %s while this test held %s's owner lock", early.Code, early.Body.String(), issue.Key)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("let %s's owner lock go: %v", issue.Key, err)
		}
		if response := awaitResponse(t, answered); response.Code != http.StatusOK || markedBy(t, response) != 1 {
			t.Fatalf("mark-all once the holder let go: status=%d body=%s, want 200 marking the 1 thread",
				response.Code, response.Body.String())
		}
	})
}
