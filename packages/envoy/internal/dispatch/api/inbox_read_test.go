package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func postInboxRead(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read", body, login)
}

func markedBy(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	return decodeBody[struct {
		Marked int `json:"marked"`
	}](t, response).Marked
}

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

type threadState struct {
	readThrough time.Time
	unread      bool
	dismissedAt *time.Time
}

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

type inboxReadSeed struct {
	handler                        http.Handler
	database                       *store.Store
	first, second, other, document string
	firstIssue, secondIssue        string
	agent, agentReply              string
	cutoff                         time.Time
	trace                          *statementTrace
}

func seedInboxRead(t *testing.T) inboxReadSeed {
	t.Helper()
	return seedInboxReadOn(t, testServerOptions{})
}

func seedHeldInboxRead(t *testing.T) inboxReadSeed {
	t.Helper()
	trace := &statementTrace{}
	seed := seedInboxReadOn(t, testServerOptions{inboxStatementBound: pastTheRun, tracer: trace})
	seed.trace = trace
	return seed
}

func seedInboxReadOn(t *testing.T, options testServerOptions) inboxReadSeed {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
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

func TestInboxReadMarksEveryUnreadThreadThroughTheMark(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database

	assignIssue(t, handler, seed.firstIssue, "alice")
	ask := createAnswerListAsk(t, handler, seed.firstIssue, "Which way on the deploy?")
	createThreadComment(t, handler, seed.firstIssue, map[string]any{"body": "Why ask?", "ask_id": ask.ID}, "alice")
	sessionComment(t, handler, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{"body": "Because.", "ask_id": ask.ID})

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

	if read := countRows(t, database, `
		select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1
	`, seed.agentReply); read != 1 {
		t.Fatalf("%d rows for the agent reply, want the one the mark wrote", read)
	}
	if marks := countRows(t, database, `select count(*) from user_agent_read where login = 'alice'`); marks != 0 {
		t.Fatalf("%d user_agent_read rows, want none: a mark-all moves no session's read mark", marks)
	}

	if projects := markAllProjects(t, database); !slices.Equal(projects, []string{"OTHER", "TEST"}) {
		t.Fatalf("mark-all events = %#v, want one for each project it touched", projects)
	}
	if got := countEvents(t, database, "user_agent_state.updated"); got != agentStates+1 {
		t.Fatalf("%d user_agent_state.updated events, want one for the session it touched", got-agentStates)
	}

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

func TestInboxReadRefusesWhatItCannotMark(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Add(-time.Hour))
	handler, _, _ := newTestServer(t, testServerOptions{clock: fake})
	issue := createInteractionIssue(t, handler, "TEST", "Refusals", "A spec")
	now := fake.Now().UTC().Format(time.RFC3339Nano)
	for name, refusal := range map[string]struct {
		body map[string]any
		code string
	}{
		"no mark":          {map[string]any{}, "INVALID_STATE"},
		"unreadable mark":  {map[string]any{"read_through": "yesterday"}, "INVALID_STATE"},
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

// If this test fails because it is brittle, delete it.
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

func pressBehindAnotherWrite(
	t *testing.T, seed inboxReadSeed, meanwhile func(held pgx.Tx), press func() *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	pool := seed.database.Pool
	held := beginGateHold(t, seed.database, "the issue while the press waits")
	if err := store.LockOwner(context.Background(), held.tx, store.IssueOwner(seed.firstIssue)); err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	meanwhile(held.tx)
	ahead := startRequest(func() *httptest.ResponseRecorder {
		return sessionRequest(t, seed.handler, http.MethodPost, "/api/v1/issues/"+seed.firstIssue+"/comments", map[string]any{
			"body": "A write ahead of the press.", "actor": sessionActor(),
		})
	})
	storetest.WaitForLockWaiters(t, held.tx, 1)
	waiting := pool.WritersInMemoryForTest()
	pressed := startRequest(press)
	testwait.Until(t, "the press to wait behind the write ahead of it", func() (string, bool) {
		now := pool.WritersInMemoryForTest()
		return fmt.Sprintf("%d writers wait in memory, and %d before the press", now, waiting), now > waiting
	})
	held.commit(t)
	testwait.Receive(t, "the write ahead to answer", ahead.done)
	testwait.Receive(t, "the press to answer", pressed.done)
	if ahead.response.Code != http.StatusCreated || pressed.response.Code != http.StatusOK {
		t.Fatalf("the write ahead: %s\nthe press: %s\nwant 201 and 200", ahead, pressed)
	}
	return pressed.response
}

func TestAPressThatWaitsBehindAnotherWriteKeepsTheThreadsItFound(t *testing.T) {
	t.Parallel()
	for name, press := range map[string]struct {
		post     func(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder
		through  string
		replied  time.Duration
		changed  func(t *testing.T, response *httptest.ResponseRecorder) int
		want     int
		readUpTo bool
	}{
		"mark all as read": {
			post: postInboxRead, through: "read_through", replied: time.Second,
			changed: markedBy, want: 1, readUpTo: true,
		},
		"dismiss": {
			post: postInboxDismiss, through: "dismiss_through", replied: -time.Millisecond,
			changed: dismissedBy, want: 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := seedHeldInboxRead(t)
			handler, database := seed.handler, seed.database
			through := databaseNow(t, database.Pool)
			response := pressBehindAnotherWrite(t, seed, func(held pgx.Tx) {
				writeThreadReply(t, held, seed.firstIssue, seed.first, "session", "s1", through.Add(press.replied))
			}, func() *httptest.ResponseRecorder {
				return press.post(t, handler, "alice", map[string]any{
					press.through: through.UTC().Format(time.RFC3339Nano), "issue": seed.firstIssue,
				})
			})
			if changed := press.changed(t, response); changed != press.want {
				t.Errorf("the press changed %d threads, want %d", changed, press.want)
			}
			if read, _ := readThrough(t, database, seed.first); read.Equal(through) != press.readUpTo {
				t.Errorf("the thread is read up to %s and the press was made at %s, want them equal: %t", read, through, press.readUpTo)
			}
			threadLeftUnreadInTheInbox(t, handler, seed.first, threadDismissal(t, database, "alice", seed.first))
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestInboxReadRacingOneThreadsOwnMark(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Mark race", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	shared := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Racing"}, "alice")
	other := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Also racing"}, "alice")
	for round := range raceRounds {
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
		states := threadStates(t, database, "alice", []string{shared.ID, other.ID})
		for name, thread := range map[string]string{"the shared thread": shared.ID, "the other thread": other.ID} {
			through, unread := states[thread].readThrough, states[thread].unread
			if through.Before(mark.Truncate(time.Microsecond)) || unread {
				t.Fatalf("round %d: %s's read mark %s lost the mark %s (unread %v)", round, name, through, mark, unread)
			}
		}
	}
}

const inboxReadRaceThreads = 24

func markAllOnPlan(t *testing.T, deps Deps, plan storetest.Plan) http.Handler {
	t.Helper()
	deps.Store = &store.Store{Pool: storetest.Planned(t, deps.Store.Pool, plan)}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	served.inboxStatementBound = pastTheRun
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	return mux
}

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

const raceGateAttempts = 10

func raceGate(t *testing.T, database *store.Store, threads []string) []string {
	t.Helper()
	for attempt := range raceGateAttempts {
		if attempt > 0 {
			unreadAgain(t, database, threads)
		}
		heap := heapOrder(t, database, threads)
		var marked []string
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
				marked = above
			}
		}
		if marked != nil {
			slices.Sort(marked)
			return marked
		}
	}
	t.Fatalf(
		"after %d re-lays the heap still holds the threads in thread id order, so the two presses would agree",
		raceGateAttempts,
	)
	return nil
}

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

type gateHold struct {
	tx    pgx.Tx
	ended *sync.Once
}

func (hold gateHold) release() {
	hold.ended.Do(func() { _ = hold.tx.Rollback(context.Background()) })
}

func (hold gateHold) commit(t *testing.T) {
	t.Helper()
	hold.ended.Do(func() {
		if err := hold.tx.Commit(context.Background()); err != nil {
			t.Errorf("commit the transaction this test held: %v", err)
		}
	})
}

func beginGateHold(t *testing.T, database *store.Store, what string) gateHold {
	t.Helper()
	held, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction holding %s: %v", what, err)
	}
	hold := gateHold{tx: held, ended: &sync.Once{}}
	testcleanup.Add(t, hold.release)
	return hold
}

func holdGateRow(t *testing.T, database *store.Store, what, statement string, args ...any) gateHold {
	t.Helper()
	hold := beginGateHold(t, database, what)
	if _, err := hold.tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	return hold
}

func holdGateThread(t *testing.T, database *store.Store) gateHold {
	t.Helper()
	return holdGateRow(t, database, "the thread marks' table",
		`lock table user_threads in exclusive mode`)
}

func awaitInboxRowAttempt(t *testing.T, trace *statementTrace, statement string) uint32 {
	t.Helper()
	return testwait.Until(t, "the mark to give up its held row without waiting in Postgres", func() (uint32, bool) {
		for _, event := range trace.recorded() {
			if !event.ended || event.sql != statement+" nowait" {
				continue
			}
			var unavailable *pgconn.PgError
			if errors.As(event.err, &unavailable) && unavailable.Code == "55P03" {
				return event.pid, true
			}
		}
		return 0, false
	})
}

func raceBehindGate(
	t *testing.T, round int, held gateHold, names [2]string, first, second func() *httptest.ResponseRecorder,
) (*httptest.ResponseRecorder, *httptest.ResponseRecorder, int) {
	t.Helper()
	requests := [2]*pendingRequest{startRequest(first), startRequest(second)}
	type gateQueue struct {
		waiting int
		err     error
		early   int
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
		marks := raceGate(t, database, threads)
		markThreadsRead(t, database, slices.DeleteFunc(slices.Clone(threads), func(thread string) bool {
			return slices.Contains(marks, thread)
		}))
		mark := databaseNow(t, database.Pool)
		later := mark.Add(time.Millisecond)
		held := holdGateThread(t, database)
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
		marked := markedBy(t, first) + markedBy(t, second)
		if marked < len(marks) {
			t.Fatalf("round %d: the two presses marked %d threads between them, want at least %d",
				round, marked, len(marks))
		}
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

func TestAMarkAllOverTwoProjectsTakesTheirLocksInLockKeyOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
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

type batchStatementTrace struct{ *statementTrace }

func (batchStatementTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (b batchStatementTrace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, statementTraceEvent{ended: true, pid: conn.PgConn().PID(), sql: data.SQL, err: data.Err})
}

func (batchStatementTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAMarkAllWhoseStatementWaitsPastItsBoundAnswersTheTimeoutAndMarksNothing(t *testing.T) {
	t.Parallel()
	trace := &statementTrace{}
	seed := seedInboxReadOn(t, testServerOptions{tracer: batchStatementTrace{trace}})
	awaitSettledDocuments(t, seed.database)
	unread := []string{seed.first, seed.second, seed.other, seed.document, seed.agent}
	slices.Sort(unread)
	if before := unreadThreads(t, seed.handler, "alice"); !slices.Equal(before, unread) {
		t.Fatalf("still unread before the press = %#v, want the seed's five threads %#v", before, unread)
	}
	held := holdGateThread(t, seed.database)
	through := seed.cutoff.UTC().Format(time.RFC3339Nano)
	press := startRequest(func() *httptest.ResponseRecorder {
		return postInboxRead(t, seed.handler, "alice", map[string]any{"read_through": through})
	})
	testwait.Receive(t, "the press to answer once its statement bound ended its wait on the held row", press.done)
	var ends []statementTraceEvent
	for _, event := range trace.recorded() {
		if event.ended && event.sql == inboxReadLockThreads+" nowait" {
			ends = append(ends, event)
		}
	}
	var timeout *pgconn.PgError
	if len(ends) != 1 || !errors.As(ends[0].err, &timeout) || timeout.Code != "57014" || !strings.Contains(timeout.Message, "statement timeout") {
		t.Fatalf("the press's lock of alice's threads ended %v, want once, with Postgres's statement timeout (57014)", ends)
	}
	if press.response.Code != http.StatusInternalServerError {
		t.Fatalf("the press whose wait outlasted its statement bound answered %s, want 500", press)
	}
	held.release()
	if after := unreadThreads(t, seed.handler, "alice"); !slices.Equal(after, unread) {
		t.Fatalf("still unread after the cancelled press = %#v, want the seed's five threads %#v", after, unread)
	}
}
