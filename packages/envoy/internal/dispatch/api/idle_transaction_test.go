package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const idleBoundSetting = "idle_in_transaction_session_timeout"

const shortIdleBound = 500 * time.Millisecond

func withShortIdleBound(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
		if _, bounded := config.ConnConfig.RuntimeParams[idleBoundSetting]; bounded {
			config.ConnConfig.RuntimeParams[idleBoundSetting] = strconv.FormatInt(shortIdleBound.Milliseconds(), 10)
		}
	})
}

func TestAWriteGoesOnOnceTheIdleHolderOfItsLockIsEnded(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "IDLE", "An issue whose lock an idle session holds")
	hold := lockstep.HoldOwner(t, withShortIdleBound(t, database, nil), &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Goes on."}, "alice")
	}()
	answer := testwait.Receive(t, "the comment to be stored once the session that holds its issue's lock was ended", answered)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the comment behind an idle holder: status=%d body=%s, want 201", answer.Code, answer.Body.String())
	}
	if _, err := hold.Tx.Exec(context.Background(), `select 1`); !store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		t.Fatalf("the idle holder's next statement = %v, want its session ended with %s", err, pgerrcode.IdleInTransactionSessionTimeout)
	}
}

func TestAWriteWhoseIdleSessionWasEndedAnswersAsALostConnection(t *testing.T) {
	t.Parallel()
	for _, atCommit := range []bool{false, true} {
		name := "before its last statement"
		if atCommit {
			name = "before its commit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answers := make(map[string]string)
			for _, end := range []string{"idle", "terminated"} {
				answers[end] = answerOfAnEndedSession(t, end == "terminated", atCommit)
			}
			if answers["idle"] != answers["terminated"] {
				t.Errorf("a write whose session was ended for being idle answered %s, want the answer of a lost connection, %s", answers["idle"], answers["terminated"])
			}
		})
	}
}

func answerOfAnEndedSession(t *testing.T, terminate, atCommit bool) string {
	t.Helper()
	const key = "ended-session"
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	database := withShortIdleBound(t, plain, gate)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database})
	issue := createTestIssue(t, handler, "IDLE", "An issue whose writer stalls")
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Stored once."}, "alice", key)
	}
	reached := false
	stall := func(_ context.Context, conn *pgx.Conn) {
		reached = true
		pid := conn.PgConn().PID()
		if opened := storetest.ReadBackend(plain, pid); !opened.IdleInTransaction() {
			t.Errorf("the write stalls with its backend %+v, want it idle in its transaction", opened)
		}
		if terminate {
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the write's session: %v", err)
			}
		}
		testwait.Until(t, "the stalled write's session to be ended", func() (storetest.Backend, bool) {
			backend := storetest.ReadBackend(plain, pid)
			return backend, backend.Err == nil && !backend.There
		})
	}
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update request_keys set committed_at")
	}, func(ctx context.Context, conn *pgx.Conn) {
		if !atCommit {
			stall(ctx, conn)
			return
		}
		isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
		var ofTheWrite func(context.Context, *pgx.Conn)
		ofTheWrite = func(ctx context.Context, committing *pgx.Conn) {
			if committing == conn {
				stall(ctx, conn)
				return
			}
			gate.Arm(isCommit, ofTheWrite)
		}
		gate.Arm(isCommit, ofTheWrite)
	})
	stalled := send()
	if !reached {
		t.Fatalf("the write answered %d %s without reaching the stall", stalled.Code, stalled.Body.String())
	}
	if stalled.Code < 500 || replayed(stalled) {
		t.Fatalf("the write whose session was ended: status=%d body=%s, want a 5xx", stalled.Code, stalled.Body.String())
	}
	var comments int
	if err := plain.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if keys := countRequestKeys(t, plain); comments != 0 || keys != 0 {
		t.Fatalf("the write whose session was ended left %d comments and %d request keys, want none of either", comments, keys)
	}
	if again := send(); again.Code != http.StatusCreated || replayed(again) {
		t.Fatalf("the same request again: status=%d body=%s replayed=%t, want it stored as a first one", again.Code, again.Body.String(), replayed(again))
	}
	return stalled.Result().Status + " " + stalled.Body.String()
}

func stalledStore(t *testing.T, plain *store.Store, sql string) (stalled *store.Store, reached func() bool) {
	t.Helper()
	gate := storetest.NewStatementGate()
	stalled = storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
		config.ConnConfig.RuntimeParams[idleBoundSetting] = "2000"
	})
	var ended atomic.Bool
	holds := func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, sql) }
	var stall func(context.Context, *pgx.Conn)
	stall = func(_ context.Context, conn *pgx.Conn) {
		if conn.PgConn().TxStatus() != 'T' {
			gate.Arm(holds, stall)
			return
		}
		pid := conn.PgConn().PID()
		testwait.Until(t, "the stalled request's session to be ended", func() (storetest.Backend, bool) {
			backend := storetest.ReadBackend(plain, pid)
			return backend, backend.Err == nil && !backend.There
		})
		ended.Store(true)
	}
	gate.Arm(holds, stall)
	return stalled, ended.Load
}

func TestAReplyWhoseIdleSessionWasEndedIsNoMissingDelivery(t *testing.T) {
	t.Parallel()
	const session = "ses_idle_reply"
	toMessage := func(rig *roleRouteReplies) (path string, body map[string]any) {
		message := rig.direct(t, session, "A message whose answer stalls")
		return "/api/v1/messages/" + message.ID + "/reply", map[string]any{}
	}
	toComment := func(rig *roleRouteReplies) (path string, body map[string]any) {
		comment := rig.mentionOf(t, "session:"+session, session, "A mention whose answer stalls")
		return "/api/v1/comments/" + comment.ID + "/reply", map[string]any{"target": "session:" + session}
	}
	for _, row := range []struct {
		name, stallsAt string
		of             func(*roleRouteReplies) (string, map[string]any)
	}{
		{"at the message", "from messages where id = $1", toMessage},
		{"at the message's attempt", "from message_deliveries where message_id = $1 and attempt = $2 for update", toMessage},
		{"at the comment's attempt", "from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update", toComment},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRouteReplies(t)
			path, body := row.of(rig)
			body["actor"], body["attempt"], body["body"] = map[string]any{"kind": "session", "id": session}, 1, "Stored once."
			database, reached := stalledStore(t, rig.database, row.stallsAt)
			stalling, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, envoyURL: rig.listener.server.URL})
			if stalled := bearerRequest(t, stalling, http.MethodPost, path, body); !reached() || stalled.Code < 500 {
				t.Fatalf("the reply whose session was ended (%t): status=%d body=%s, want a 5xx", reached(), stalled.Code, stalled.Body.String())
			}
			if again := bearerRequest(t, rig.handler, http.MethodPost, path, body); again.Code != http.StatusCreated {
				t.Fatalf("the same reply again: status=%d body=%s, want it stored", again.Code, again.Body.String())
			}
		})
	}
}

func TestAReplyToAnIDThatIsNoUUIDFindsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	for _, path := range []string{"/api/v1/messages/no-uuid/reply", "/api/v1/comments/no-uuid/reply"} {
		answer := bearerRequest(t, handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "ses_idle_reply"}, "attempt": 1, "body": "To nobody.",
		})
		if answer.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d body=%s, want 404", path, answer.Code, answer.Body.String())
		}
	}
}

func TestAKeyedDefineWhoseIdleSessionWasEndedRunsAgain(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, nil)
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	database, reached := stalledStore(t, rig.database, "insert into definitions")
	deps := rig.served.deps
	deps.Store, deps.Notices = database, nil
	stalling := http.NewServeMux()
	registerJoined(t, stalling, deps)
	send := func(handler http.Handler) *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice", "define-idle")
	}
	if stalled := send(stalling); !reached() || stalled.Code < 500 || replayed(stalled) {
		t.Fatalf("the Define whose session was ended (%t): status=%d body=%s, want a 5xx", reached(), stalled.Code, stalled.Body.String())
	}
	if again := send(rig.handler); again.Code != http.StatusCreated || replayed(again) {
		t.Fatalf("the same Define again: status=%d body=%s replayed=%t, want it run", again.Code, again.Body.String(), replayed(again))
	}
}

func requireUsualIdleBound(t *testing.T, database *store.Store) {
	t.Helper()
	conns := testwait.Until(t, "a connection of the store's pool to be idle", func() ([]*pgxpool.Conn, bool) {
		idle := database.Pool.AcquireAllIdle(context.Background())
		return idle, len(idle) > 0
	})
	for _, conn := range conns {
		var bound string
		err := conn.QueryRow(context.Background(), `select current_setting('`+idleBoundSetting+`')`).Scan(&bound)
		conn.Release()
		if err != nil || bound != "500ms" {
			t.Errorf("a pooled connection's idle bound after the write = %q (%v), want the 500ms it began with", bound, err)
		}
	}
}

func TestACommentOutwaitsItsDocument(t *testing.T) {
	t.Parallel()
	const text = "Alpha paragraph.\n\nBravo paragraph.\n"
	for _, wait := range []struct {
		name string
		want int
		hold func(t *testing.T, documents *docs.Service, versioned *docs.PgVersioned, artifactID string, write func() *httptest.ResponseRecorder) (release func())
	}{
		{"load", http.StatusCreated, func(t *testing.T, documents *docs.Service, versioned *docs.PgVersioned, artifactID string, _ func() *httptest.ResponseRecorder) func() {
			if err := documents.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			return versioned.HoldFoldsForTest()
		}},
		{"previous writer", http.StatusCreated, func(t *testing.T, documents *docs.Service, _ *docs.PgVersioned, artifactID string, write func() *httptest.ResponseRecorder) func() {
			documents.SetWriterWaitForTest(time.Minute, shortIdleBound/3)
			return holdPreviousWriter(t, documents, artifactID, write)
		}},
		{"previous writer past the wait's limit", http.StatusServiceUnavailable, func(t *testing.T, documents *docs.Service, _ *docs.PgVersioned, artifactID string, write func() *httptest.ResponseRecorder) func() {
			documents.SetWriterWaitForTest(4*shortIdleBound, shortIdleBound/3)
			return holdPreviousWriter(t, documents, artifactID, write)
		}},
	} {
		t.Run(wait.name, func(t *testing.T) {
			t.Parallel()
			database := withShortIdleBound(t, storetest.Open(t), nil)
			versioned := docs.NewPgVersioned(database)
			handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{store: database, documentTestHooks: true,
				persistence: func(*store.Store) docs.VersionedStore { return versioned }})
			issue := createInteractionIssue(t, handler, "IDLE", "An issue whose document is slow", text)
			comment := func(quote string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "On " + quote, "anchor": map[string]string{"artifact": "spec", "quote": quote},
				}, "alice")
			}
			release := wait.hold(t, deps.Docs.(*docs.Service), versioned, issue.PrimaryArtifactID, func() *httptest.ResponseRecorder { return comment("Alpha paragraph") })
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- comment("Bravo paragraph") }()
			testwait.Quiet(t, "the comment's answer", answered, 2*shortIdleBound, "the wait is what the comment's transaction sits idle for")
			if wait.want == http.StatusCreated {
				release()
			}
			answer := testwait.Receive(t, "the comment that waited for its document to be answered", answered)
			release()
			if answer.Code != wait.want {
				t.Fatalf("the comment that waited for its document's %s: status=%d body=%s, want %d", wait.name, answer.Code, answer.Body.String(), wait.want)
			}
			requireUsualIdleBound(t, database)
		})
	}
}

func holdPreviousWriter(t *testing.T, documents *docs.Service, artifactID string, write func() *httptest.ResponseRecorder) (release func()) {
	t.Helper()
	if err := documents.ArmLiveWritePause(artifactID, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the previous write's commit: %v", err)
	}
	wrote := make(chan *httptest.ResponseRecorder, 1)
	go func() { wrote <- write() }()
	if err := documents.AwaitLiveWriteParked(testwait.Context(t), artifactID, docs.PauseAfterCommit); err != nil {
		t.Fatalf("the previous write never parked between its commit and its publish: %v", err)
	}
	release = sync.OnceFunc(func() {
		if _, err := documents.ReleaseLiveWritePause(artifactID, docs.PauseAfterCommit); err != nil {
			t.Errorf("release the previous write: %v", err)
		}
		if answer := testwait.Receive(t, "the previous write to finish", wrote); answer.Code != http.StatusCreated {
			t.Errorf("the previous write: status=%d body=%s, want 201", answer.Code, answer.Body.String())
		}
	})
	testcleanup.Add(t, release)
	return release
}

func TestAnApprovedRowOutwaitsItsWrite(t *testing.T) {
	t.Parallel()
	plain := storetest.Open(t)
	database := withShortIdleBound(t, plain, nil)
	w := newCookieCommandWitness(t, database, false)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	const revised = "Approved ferry timetable"
	path, client := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, revised))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	type outcome struct {
		answer agentwire.CallAnswer
		err    error
	}
	hold := lockstep.HoldOwner(t, plain, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	called := make(chan outcome, 1)
	go func() {
		answer, err := client.Call(context.Background(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		called <- outcome{answer, err}
	}()
	testwait.Quiet(t, "the call's answer", called, 3*shortIdleBound, "the wait is the row's write that the run's guard sits idle for")
	hold.Release()
	got := testwait.Receive(t, "the call to answer once its write commits", called)
	if got.err != nil || got.answer.Status != http.StatusOK || got.answer.Cut {
		t.Fatalf("the call whose write took %s = %d %s, %v; want the row's stored 200", 3*shortIdleBound, got.answer.Status, got.answer.Body, got.err)
	}
	e4IssueTitle(t, w.alice, issue, "", revised)
	requireUsualIdleBound(t, database)
}

type slowPreviews struct {
	docs.API
	wait func()
}

func (s slowPreviews) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	s.wait()
	return s.API.PreviewSuggestion(ctx, artifactID, quote, replacement, occurrence)
}

func TestAPlanAndItsReviewOutwaitTheDocumentTheyPreview(t *testing.T) {
	t.Parallel()
	database := withShortIdleBound(t, storetest.Open(t), nil)
	w := newCookieCommandWitness(t, database, false)
	w.server.deps.Docs = slowPreviews{w.server.deps.Docs, func() {
		testwait.Span(t, 3*shortIdleBound, "the plan's transaction sits idle while its document is read")
	}}
	document := seedCommandDocument(t, w)
	path, _ := w.propose(t, "Suggest the new opening time", document.suggestChange(t))
	requireCommandStatus(t, "approve the suggestion", w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true}), http.StatusOK)
	requireUsualIdleBound(t, database)
}

func TestAPlanReviewPastItsLimitIsServiceUnavailable(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, "Approved ferry timetable"))
	plan := w.readPlan(t, path)
	hold := lockstep.HoldRow(t, w.db, &lockstep.Hold{Name: "the run's row"}, `select 1 from going_runs where id = $1::uuid for update`, plan.Run)
	const limit = 300 * time.Millisecond
	err := w.server.withinReviewLimit(context.Background(), limit, func(ctx context.Context) error {
		_, err := w.server.keepGoingReview(ctx, limit, plan.Run, model.Actor{Kind: "user", ID: commandWitnessAlice}, goingGrant{kind: goingGrantSignIn},
			goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version, Rows: nil})
		return err
	})
	hold.Release()
	answer := httptest.NewRecorder()
	w.server.writeHandlerError(answer, httptest.NewRequest(http.MethodPut, path+"/plan-review", nil), err)
	if code, _ := refusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionTimeout.Name() {
		t.Fatalf("a review that ran past its limit: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionTimeout.Name())
	}
	if again := w.readPlan(t, path); again.State != "waiting" || again.Version != plan.Version {
		t.Fatalf("the review that ran past its limit left the plan %s at %s, want it waiting at %s", again.State, again.Version, plan.Version)
	}
}

func TestAPlanReviewWhoseCommitLostItsConnectionIsUnknownOnlyPastItsLimit(t *testing.T) {
	t.Parallel()
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	w := newCookieCommandWitness(t, storetest.Reopened(t, plain, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate }), false)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, "Approved ferry timetable"))
	plan := w.readPlan(t, path)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path+"/plan-review", nil)
	request.AddCookie(w.aliceCookie)
	person := model.Actor{Kind: "user", ID: commandWitnessAlice}
	signIn, ok := w.server.goingGrantOf(request, person, true)
	if !ok {
		t.Fatal("the reviewer's cookie gives no sign-in")
	}
	reached := false
	isCommit := func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update going_plans set state")
	}, func(_ context.Context, review *pgx.Conn) {
		var atItsCommit func(context.Context, *pgx.Conn)
		atItsCommit = func(_ context.Context, conn *pgx.Conn) {
			if conn != review {
				gate.Arm(isCommit, atItsCommit)
				return
			}
			reached = true
			pid := conn.PgConn().PID()
			if _, err := plain.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Errorf("terminate the review's session: %v", err)
			}
			testwait.Until(t, "the review's session to end", func() (storetest.Backend, bool) {
				backend := storetest.ReadBackend(plain, pid)
				return backend, backend.Err == nil && !backend.There
			})
		}
		gate.Arm(isCommit, atItsCommit)
	})
	_, lost := w.server.keepGoingReview(context.Background(), time.Minute, plan.Run, person, signIn,
		goingReviewInput{Decision: "reject", Plan: plan.Number, Version: plan.Version})
	var unknown *commitUnknownError
	if !reached || !errors.As(lost, &unknown) {
		t.Fatalf("the review whose commit lost its connection = %v (reached its commit: %t), want its result marked unknown", lost, reached)
	}
	if err := w.server.withinReviewLimit(context.Background(), time.Minute, func(context.Context) error { return lost }); err != unknown.err {
		t.Errorf("within its limit the review answered %v, want the commit's own error %v", err, unknown.err)
	}
	past := w.server.withinReviewLimit(context.Background(), time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		return lost
	})
	answer := httptest.NewRecorder()
	w.server.writeHandlerError(answer, request, past)
	if code, _ := refusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != apicode.TransactionOutcomeUnknown.Name() {
		t.Fatalf("a commit that failed before the limit, in a review that returned after it: status=%d body=%s, want 503 %s", answer.Code, answer.Body.String(), apicode.TransactionOutcomeUnknown.Name())
	}
}
