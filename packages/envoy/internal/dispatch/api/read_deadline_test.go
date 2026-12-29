package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const apiReadBound = 700 * time.Millisecond

type readAnswerForTest struct {
	status  int
	header  http.Header
	body    []byte
	took    time.Duration
	request string
}

func readThroughBoundary(t *testing.T, server *httptest.Server, method, path string) readAnswerForTest {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	sent := time.Now()
	client := server.Client()
	client.Timeout = 30 * time.Second
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("%s %s: read the body: %v", method, path, err)
	}
	return readAnswerForTest{status: response.StatusCode, header: response.Header, body: body, took: time.Since(sent), request: method + " " + path}
}

func requireReadTimeoutAnswer(t *testing.T, answer readAnswerForTest, bound time.Duration, head bool) {
	t.Helper()
	if answer.status != http.StatusServiceUnavailable {
		t.Fatalf("%s answered %d %q, want the read deadline's 503", answer.request, answer.status, answer.body)
	}
	if got := answer.header.Get("Retry-After"); got != "1" {
		t.Errorf("%s: Retry-After = %q, want 1", answer.request, got)
	}
	if got := answer.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", answer.request, got)
	}
	if answer.took < bound || answer.took > bound+time.Second {
		t.Errorf("%s: the 503 came %s after the request, want within a second after its %s bound", answer.request, answer.took, bound)
	}
	if head {
		return
	}
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer.body, &refusal); err != nil {
		t.Fatalf("%s: the 503's body %q is not the server's error body: %v", answer.request, answer.body, err)
	}
	if refusal.Code != apicode.RequestTimeout.Name() || !strings.Contains(refusal.Error, bound.String()) {
		t.Errorf("%s: the 503's body = %+v, want code %s and an error that names the %s bound", answer.request, refusal, apicode.RequestTimeout.Name(), bound)
	}
}

func accessLineOf(t *testing.T, logged *logBuffer, method, path string) string {
	t.Helper()
	return testwait.Until(t, "the access-log row of "+method+" "+path, func() (string, bool) {
		for _, line := range accesslogtest.Lines(logged.String()) {
			if got, _ := horizontest.Field(line, "path"); got != path {
				continue
			}
			if got, _ := horizontest.Field(line, "method"); got == method {
				return line, true
			}
		}
		return "", false
	})
}

func requireReadDeadlineLine(t *testing.T, line string) {
	t.Helper()
	if status, _ := horizontest.Field(line, "status"); status != "503" {
		t.Errorf("the row's status = %s, want 503: %s", status, line)
	}
	if cut, _ := horizontest.Field(line, "cut"); cut != "read_deadline" {
		t.Errorf("the row's cut = %q, want read_deadline: %s", cut, line)
	}
	if aborted, ok := horizontest.Field(line, "aborted"); ok {
		t.Errorf("the row names aborted=%s: %s", aborted, line)
	}
}

func requireNoErrorLine(t *testing.T, logged *logBuffer) {
	t.Helper()
	if lines := logged.Lines("level=ERROR"); lines != "" {
		t.Errorf("the read deadline wrote ERROR lines:\n%s", lines)
	}
}

func requireStatementGone(t *testing.T, database *store.Store, what, query string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		var left int
		if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&left); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d statements are still in pg_stat_activity a second after the 503", what, left)
		}
		pause := time.NewTimer(20 * time.Millisecond)
		<-pause.C
	}
}

func holdReadLocks(t *testing.T, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `lock table issues, messages in access exclusive mode`); err != nil {
		t.Fatalf("lock the issues and messages tables: %v", err)
	}
}

type deadlineStatement struct {
	ctx   context.Context
	pid   uint32
	ended bool
	err   error
}

type deadlineStatements struct {
	mu      sync.Mutex
	started map[*pgx.Conn]*deadlineStatement
	all     []*deadlineStatement
}

func (s *deadlineStatements) start(ctx context.Context, conn *pgx.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	statement := &deadlineStatement{ctx: ctx, pid: conn.PgConn().PID()}
	if s.started == nil {
		s.started = map[*pgx.Conn]*deadlineStatement{}
	}
	s.started[conn] = statement
	s.all = append(s.all, statement)
}

func (s *deadlineStatements) end(conn *pgx.Conn, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if statement := s.started[conn]; statement != nil {
		statement.ended, statement.err = true, err
		delete(s.started, conn)
	}
}

func (s *deadlineStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.start(ctx, conn)
	return ctx
}

func (s *deadlineStatements) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	s.end(conn, data.Err)
}

func (s *deadlineStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	s.start(ctx, conn)
	return ctx
}

func (s *deadlineStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *deadlineStatements) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	s.end(conn, data.Err)
}

func (s *deadlineStatements) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started, s.all = nil, nil
}

func (s *deadlineStatements) cut() []int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var pids []int32
	for _, statement := range s.all {
		if !errors.Is(context.Cause(statement.ctx), accesslog.ErrReadDeadline) || (statement.ended && statement.err == nil) {
			continue
		}
		pids = append(pids, int32(statement.pid))
	}
	return pids
}

func requireCutStatementsGone(t *testing.T, database *store.Store, what string, statements *deadlineStatements) {
	t.Helper()
	pids := statements.cut()
	if len(pids) == 0 {
		t.Fatalf("%s: the read deadline cut no statement that the request started", what)
	}
	deadline := time.Now().Add(time.Second)
	for {
		var left []string
		rows, err := database.Pool.Query(context.Background(), `select pid::text || ' ' || coalesce(wait_event_type, '') || ': ' || query
			from pg_stat_activity where pid = any($1) and state = 'active'`, pids)
		if err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		for rows.Next() {
			var statement string
			if err := rows.Scan(&statement); err != nil {
				t.Fatalf("read pg_stat_activity: %v", err)
			}
			left = append(left, statement)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: statements that the read deadline cut are still active in pg_stat_activity a second after the 503: %s", what, strings.Join(left, "; "))
		}
		pause := time.NewTimer(20 * time.Millisecond)
		<-pause.C
	}
}

func TestAReadInAStatementPastTheDefaultEndsTheStatementAndAnswersTheReadDeadline(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			logged, logger := serverLog()
			_, database, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
			marker := "read-deadline-" + uuid.NewString()
			handler := accesslog.HandlerOn("/sleeps", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := database.Pool.Exec(r.Context(), "select pg_sleep(30) -- "+marker)
				served.writeHandlerError(w, r, err)
			}), nil, logger, nil)
			server, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apiReadBound}, Logger: logger})
			answer := readThroughBoundary(t, server, method, "/sleeps")
			requireReadTimeoutAnswer(t, answer, apiReadBound, method == http.MethodHead)
			requireStatementGone(t, database, "the pg_sleep", `select count(*) from pg_stat_activity where query like '%' || $1 || '%' and pid <> pg_backend_pid()`, marker)
			requireReadDeadlineLine(t, accessLineOf(t, logged, method, "/sleeps"))
			requireNoErrorLine(t, logged)
		})
	}
}

func TestARealReadWaitingOnALockEndsAtTheDefault(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	statements := &deadlineStatements{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{logger: logger, tracer: statements})
	key := fileIssue(t, handler)
	asOf := time.Now().UTC().Format(time.RFC3339)
	for _, row := range []struct {
		name, path string
	}{
		{"the v2 issue read", "/api/v2/issues/" + key},
		{"the messages read at a past time", "/api/v1/issues/" + key + "/messages?as_of=" + url.QueryEscape(asOf)},
		{"a read of several records", referenceReadsOf("v2", "/api/v1/issues/"+key+"/summary")},
	} {
		t.Run(row.name, func(t *testing.T) {
			holdReadLocks(t, database)
			server, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apiReadBound}, Logger: logger})
			statements.reset()
			answer := readThroughBoundary(t, server, http.MethodGet, row.path)
			requireReadTimeoutAnswer(t, answer, apiReadBound, false)
			requireCutStatementsGone(t, database, row.name, statements)
			path, _, _ := strings.Cut(row.path, "?")
			requireReadDeadlineLine(t, accessLineOf(t, logged, http.MethodGet, path))
		})
	}
	requireNoErrorLine(t, logged)
}

func TestAHandlerThatAnswersItsOwnErrorAfterTheDefaultKeepsItsErrorLine(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
	handler := accesslog.HandlerOn("/own-error", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pause := time.NewTimer(apiReadBound + apiReadBound/2)
		<-pause.C
		served.writeHandlerError(w, r, errors.New("the read's own failure"))
	}), nil, logger, nil)
	server, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apiReadBound}, Logger: logger})
	answer := readThroughBoundary(t, server, http.MethodGet, "/own-error")
	if answer.status != http.StatusServiceUnavailable {
		t.Fatalf("an own error after the default answered %d %q, want the 503", answer.status, answer.body)
	}
	requireReadDeadlineLine(t, accessLineOf(t, logged, http.MethodGet, "/own-error"))
	if lines := logged.Lines("level=ERROR"); !strings.Contains(lines, `msg="dispatch: API handler failed"`) || !strings.Contains(lines, "route=/own-error") {
		t.Errorf("the handler's own error wrote no ERROR line: %s", logged.String())
	}
}

func TestAForwardMergeReadWhoseWorkerDoesNotAnswerEndsAtItsDeclaredBound(t *testing.T) {
	t.Parallel()
	const declared = 2 * apiReadBound
	githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{baseSHA: strings.Repeat("a", 40), mintedToken: "ghs_forward_merge_token"})
	release := make(chan struct{})
	ended := make(chan error, 1)
	silent := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		select {
		case <-r.Context().Done():
			ended <- context.Cause(r.Context())
			return nil, r.Context().Err()
		case <-release:
			return nil, errors.New("the test ended before the worker request")
		}
	})
	logged, logger := serverLog()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		logger: logger, githubAPIBase: githubURL,
		conflictWorker: conflicts.NewClient("http://conflict-worker.invalid", &http.Client{Transport: silent}),
		app:            &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
	})
	served.forwardMergeReadBound = declared
	server, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apiReadBound}, Logger: logger})
	t.Cleanup(func() { close(release) })
	path := forwardMergePath("acme", "widgets", "main", strings.Repeat("1", 40), strings.Repeat("2", 40))
	answer := readThroughBoundary(t, server, http.MethodGet, path)
	requireReadTimeoutAnswer(t, answer, declared, false)
	select {
	case cause := <-ended:
		if !errors.Is(cause, accesslog.ErrReadDeadline) {
			t.Errorf("the worker request ended with %v, want the read deadline", cause)
		}
	case <-time.After(time.Second):
		t.Error("the worker request was still open a second after the 503")
	}
	route, _, _ := strings.Cut(path, "?")
	requireReadDeadlineLine(t, accessLineOf(t, logged, http.MethodGet, route))
}

type slowOpenFiles struct {
	*filestest.Memory
	delay time.Duration
	opens atomic.Int32
}

func (f *slowOpenFiles) Get(ctx context.Context, sha string) (*files.Object, error) {
	f.opens.Add(1)
	pause := time.NewTimer(f.delay)
	defer pause.Stop()
	select {
	case <-pause.C:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.Memory.Get(ctx, sha)
}

func TestAFileVersionWhoseOpenOutlivesTheDefaultSendsItsFile(t *testing.T) {
	t.Parallel()
	stored := &slowOpenFiles{Memory: filestest.NewMemory()}
	handler, _, _ := newTestServer(t, testServerOptions{files: stored})
	issue := fileIssue(t, handler)
	content := pngBytes(strings.Repeat("x", 4096))
	upload := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "slow.png"}, "slow.png", "image/png", content, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", upload.Code, upload.Body.String())
	}
	file := decodeBody[uploaded](t, upload).Artifact
	stored.delay = 2 * apiReadBound
	for _, path := range []string{"/api/v1/artifacts/" + file.ID + "/versions/1", "/api/v2/artifacts/" + file.ID + "/versions/1"} {
		server, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apiReadBound}})
		before := stored.opens.Load()
		answer := readThroughBoundary(t, server, http.MethodGet, path)
		if answer.status != http.StatusOK || !bytes.Equal(answer.body, content) {
			t.Errorf("%s with a %s file-store open answered %d with %d of %d bytes, want the whole file", path, stored.delay, answer.status, len(answer.body), len(content))
		}
		if stored.opens.Load() == before {
			t.Errorf("%s never opened the file store, so it does not show the open's bound", path)
		}
	}
}

func TestAStreamedListingOutlivesTheDefaultFromItsStart(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const issues = 30
	seedSmallStreamIssues(t, database, "RDL", issues)
	setIssueStreamBlockSize(served, 10)
	setIssueStreamBound(served, 10*time.Second)
	setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
		if fetch > 2 {
			return nil
		}
		pause := time.NewTimer(apiReadBound + apiReadBound/2)
		defer pause.Stop()
		select {
		case <-pause.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	server, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apiReadBound, Whole: listingAnswerWhole}})
	answer := readThroughBoundary(t, server, http.MethodGet, "/api/v1/issues?project=RDL")
	var listed []displaymodel.IssueSummary
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &listed) != nil || len(listed) != issues {
		t.Fatalf("a listing whose first fetches outlive the default answered %d with %d bytes after %s, want all %d issues", answer.status, len(answer.body), answer.took, issues)
	}
	if answer.took < 3*apiReadBound {
		t.Fatalf("the paced listing took %s, under three defaults, so it does not show the declaration", answer.took)
	}
}

func TestTheStreamedListingDeclaresMoreThanItsBoundAndItsRollback(t *testing.T) {
	t.Parallel()
	for _, setting := range []time.Duration{0, 300 * time.Second} {
		served := directServer(Deps{IssueStreamBound: setting})
		own := served.issueStreamBound()
		if got := served.issueStreamReadBound(); got <= own+issueListRollbackBound {
			t.Errorf("with DISPATCH_ISSUE_STREAM_BOUND at %s, the listing declares %s, not more than its %s bound and its %s rollback", setting, got, own, issueListRollbackBound)
		}
	}
}

func TestEachDeclaredReadBoundEndsAfterTheBoundItCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		declared, after time.Duration
	}{
		{"the issue read at a past time", issueReadAtCutReadBound, issueReadAtCutStatementTimeout + httpanswer.OwnBoundMargin},
		{"the priority read", priorityReadBound, priorityReadStatementTimeout + httpanswer.OwnBoundMargin},
		{"the file-store open", fileOpenReadBound, files.OpenTimeout + httpanswer.OwnBoundMargin},
		{"the forward-merge read", directServer(Deps{}).forwardMergeBound(), conflicts.ClientTimeout + httpanswer.OwnBoundMargin},
		{"the snippet read", snippetReadBound, store.GitHubSnippetReadTimeout + httpanswer.OwnBoundMargin},
		{"the agents' pods read", agentPodsReadBound, 30*time.Second + httpanswer.OwnBoundMargin},
		{"the issue read", issueReadReadBound, 2 * 33252 * time.Millisecond},
		{"the issue listing at a past time", issueListingAtCutReadBound, 2 * 38109 * time.Millisecond},
		{"the comments at a past time", commentsAtCutReadBound, 2 * 58839 * time.Millisecond},
		{"the check results", checkResultsReadBound, 2 * 103685 * time.Millisecond},
		{"the references", referencesReadBound, 2 * 22161 * time.Millisecond},
		{"the merge bot's shadow", mergeBotShadowReadBound, 2 * 50326 * time.Millisecond},
		{"a document version by id", artifactVersionReadBounds["/api/v1/artifacts/{id}/versions/{number}"], 2 * 36985 * time.Millisecond},
		{"an issue's document version", artifactVersionReadBounds["/api/v1/issues/{key}/artifacts/{slug}/versions/{number}"], 2 * 29345 * time.Millisecond},
	} {
		if row.declared < row.after {
			t.Errorf("%s declares %s, before %s", row.name, row.declared, row.after)
		}
	}
}

func TestEachGETOperationListsTheReadDeadline(t *testing.T) {
	t.Parallel()
	_, document := readOpenAPI(t, apiV2)
	checked := 0
	for path, operations := range document.Paths {
		operation, ok := operations["get"]
		if !ok || operation.RefusalCodes == nil {
			continue
		}
		checked++
		if status := fmt.Sprint(operation.RefusalCodes[apicode.RequestTimeout.Name()]); status != "503" {
			t.Errorf("GET %s lists %s at %s, want 503", path, apicode.RequestTimeout.Name(), status)
		}
	}
	if checked == 0 {
		t.Fatal("no GET operation lists x-refusal-codes")
	}
}
