package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A request whose client closes it while one of its statements runs reads as closed by its client
// (status 499, and no error line) whatever route serves it, though the server's cancel ends that
// statement with Postgres's 57014 "canceling statement due to user request" rather than
// context.Canceled: on the issue list, which reads no 57014 of its own, and on each route that
// reads a 57014 as its own statement bound, which are the references read's closure
// (issueClosure), search (searchFailed), a create's near-copy check (nearCopyBoundHit), write
// advice (readOnSavepoint) and a document's removal under the bound of one server transaction
// (stoppedBeforeCommit). On each route that reads its own bound, a live request whose statement is
// held the same way past that bound still answers the bound.
//
// Each request's statement is held behind a lock that a transaction of the test's holds. The
// client closes once a backend that the request ran a statement on queues behind that lock, which
// the rig's tracer (heldRequestTrace) records by the request's own context, since background work
// can queue behind the lock too. The write advice the client closes runs with the read's fixed
// 500 ms bound lifted, which a busy runner could pass before the close. The live create lets the
// lock go once its near-copy check's statement has ended at its bound, as the related-item check
// after its commit reads the same table.
//
// Controls: ClosedByClient without its reading of the 57014, and the issue list's line reads 500;
// the references closure's own reading of the client's close reverted, and its line reads 503;
// search's (searchFailed) reverted, and its line reads 503; the near-copy check's (ClientLeft)
// reverted, and a create its client closed writes an error line; stoppedBeforeCommit's reverted,
// and the removal its client closed is answered 503 TRANSACTION_TIMEOUT, though its line reads 499,
// since writeHandlerError marks the close before it reads the transaction's bound. Write advice
// has no control: a client's close ends the advice read, and readOnSavepoint's end then runs on the
// ended context, which pgx refuses before it sends it, so no 57014 reaches its reading.
func TestAClientsCloseMidStatementReadsAsClosedByItsClient(t *testing.T) {
	t.Parallel()
	t.Run("the issue list, which reads no 57014 of its own", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testServerOptions{})
		createTestProject(t, rig.handler, "TEST")
		titleIssue(t, rig.handler, "An issue listed behind a held lock")
		list := func(ctx context.Context) *http.Request {
			return newDispatchRequest(t, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice").WithContext(ctx)
		}
		answer := rig.requireClosedByItsClient(t, "lock table issues in access exclusive mode", http.MethodGet, "/api/v1/issues", list)
		requireAnsweredInternalError(t, answer)
	})

	t.Run("the references read's closure", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testServerOptions{})
		createTestProject(t, rig.handler, "TEST")
		issue := titleIssue(t, rig.handler, "An issue whose references are read behind a held lock")
		const lock, route = "lock table block_refs in access exclusive mode", "/api/v1/issues/{key}/references"
		read := func(ctx context.Context) *http.Request {
			return newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/references", nil, "alice").WithContext(ctx)
		}
		requireAnsweredInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodGet, route, read))

		rig.served.referencesBound = 100 * time.Millisecond
		answer := rig.requireOwnBound(t, lock, http.MethodGet, route, read, http.StatusServiceUnavailable)
		if code, _ := refusalOf(t, answer); code != "REFERENCES_TIMEOUT" {
			t.Errorf("a live references read past its closure's bound answered %s, want REFERENCES_TIMEOUT", answer.Body.String())
		}
	})

	t.Run("search", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testServerOptions{})
		issue := createInteractionIssue(t, rig.handler, "KSEARCH", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
		const path, query = "/api/v1/search/results", "q=quillmotor&keywords_only=true"
		if healthy := searchResponseOn(t, rig.handler, path, query); len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
			t.Fatalf("search before the hold = %+v, want the issue %s found by its keywords", healthy, issue.Key)
		}
		const lock = "lock table message_blocks in access exclusive mode"
		search := func(ctx context.Context) *http.Request { return aliceSearch(ctx, path, query) }
		requireAnsweredInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodGet, path, search))

		const bound = time.Millisecond
		endSearchStatementsAt(t, rig.served, bound)
		requireSearchTimedOut(t, rig.requireOwnBound(t, lock, http.MethodGet, path, search, http.StatusServiceUnavailable), bound, issue.Key)
	})

	t.Run("a create's near-copy check", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testServerOptions{clock: clocktest.Held(), duplicateBound: nearCopyVerdictBound(t)})
		createDuplicateTestProject(t, rig.handler, "NEAR")
		const lock, route = "lock table search_term_stats in access exclusive mode", "/api/v1/issues"
		create := func(ctx context.Context) *http.Request {
			return newDispatchRequest(t, http.MethodPost, route, map[string]any{
				"project": "NEAR", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe,
			}, "alice").WithContext(ctx)
		}
		rig.requireClosedByItsClient(t, lock, http.MethodPost, route, create)

		const bound = 100 * time.Millisecond
		rig.served.duplicateBound = bound
		holder := rig.hold(t, lock)
		from := rig.logged.Len()
		held, answered := rig.send(create(t.Context()))
		testwait.Until(t, "the near-copy check's statement to end at its bound", func() ([]error, bool) {
			ended := held.endedWith()
			return ended, slices.ContainsFunc(ended, func(err error) bool { return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) })
		})
		rig.release(t, holder)
		answer := testwait.Receive(t, "the create past its near-copy check's bound to answer", answered)
		requireCreatedIssue(t, answer)
		if check, want := createdSuggestions(t, answer).NearCopyCheck, nearCopyCheckNotMade(bound); check != want {
			t.Errorf("near_copy_check = %q, want %q", check, want)
		}
		requireRouteStatus(t, rig.logged.String()[from:], http.MethodPost, route, http.StatusCreated)
	})

	t.Run("write advice", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
		createAdviceProject(t, rig.handler, "ADVICE")
		issue := createAdviceIssue(t, rig.handler, "ADVICE", "Advice read behind a held lock", nil)
		const lockKey int64 = 0x636c6f7365
		var lifted atomic.Bool
		rig.served.adviceQueryHook = func(ctx context.Context, tx pgx.Tx, query string) error {
			if query != "session_writes_since_human" {
				return nil
			}
			if lifted.Load() {
				if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey)
			return err
		}
		const lock, route = "select pg_advisory_xact_lock($1)", "/api/v1/issues/{key}/comments"
		comment := func(ctx context.Context) *http.Request {
			data, err := json.Marshal(map[string]any{
				"body": "A comment written while its advice waits.", "actor": adviceSessionActor("session-advice-held"),
			})
			if err != nil {
				t.Fatalf("encode the comment: %v", err)
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", bytes.NewReader(data))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			return request
		}
		lifted.Store(true)
		rig.requireClosedByItsClient(t, lock, http.MethodPost, route, comment, lockKey)

		lifted.Store(false)
		from := rig.logged.Len()
		rig.requireOwnBound(t, lock, http.MethodPost, route, comment, http.StatusCreated, lockKey)
		if !strings.Contains(rig.logged.String()[from:], `msg="dispatch: write advice omitted"`) {
			t.Error("a live comment whose advice read ran past its bound logged no omitted advice")
		}
	})

	t.Run("a removal under the bound of one server transaction", func(t *testing.T) {
		t.Parallel()
		rig := newClientCloseRig(t, testServerOptions{settle: time.Hour})
		createTestProject(t, rig.handler, "TEST")
		issue := titleIssue(t, rig.handler, "Documents removed behind a held lock")
		const lock, route = "lock table user_document_reads in share mode", "/api/v1/artifacts/{id}"
		remove := func(document model.Artifact) func(context.Context) *http.Request {
			return func(ctx context.Context) *http.Request {
				return newDispatchRequest(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice").WithContext(ctx)
			}
		}
		closed := emptyDocument(t, rig.handler, issue.Key, "Closed removal")
		requireAnsweredInternalError(t, rig.requireClosedByItsClient(t, lock, http.MethodDelete, route, remove(closed)))

		live := emptyDocument(t, rig.handler, issue.Key, "Live removal")
		answer := rig.requireOwnBound(t, lock, http.MethodDelete, route, remove(live), http.StatusServiceUnavailable)
		if code, _ := refusalOf(t, answer); code != "TRANSACTION_TIMEOUT" {
			t.Errorf("a live removal past its transaction's bound answered %s, want TRANSACTION_TIMEOUT", answer.Body.String())
		}
	})
}

// A graph read's whole texts of its excerpts (graphExcerptBlockTexts) are left unread under their
// own bound alone: a client's close, which the server's cancel ends with 57014 as Postgres ends a
// statement at its statement_timeout, ends the read with its error, so the request reads as closed
// by its client rather than answering excerpts it marks unread. The read's statement is held
// behind a lock that a transaction of the test's holds on document_block_texts.
//
// Control: the read's reading of the bound back on any 57014, and the closed read answers its
// excerpts unread with no error.
func TestAGraphExcerptsTextsAreLeftUnreadOnlyAtTheirOwnBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	edge := refs.Edge{GraphEdge: model.GraphEdge{Node: model.GraphNode{Kind: "block", ID: "a-document#a-block"}}}
	edge.ReplaceExcerpt(&model.GraphExcerpt{Text: "- [x] <!-- -->"}, refs.ExcerptSource{BlockSum: "a-block-sum"})
	type answer struct {
		texts graphExcerptTexts
		err   error
	}
	for _, row := range []struct {
		name   string
		closes bool
	}{
		{"its client closes the request", true},
		{"its own bound ends it on a live request", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the transaction that holds document_block_texts: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(context.Background(), "lock table document_block_texts in access exclusive mode"); err != nil {
				t.Fatalf("hold document_block_texts: %v", err)
			}
			client, closeClient := context.WithCancel(context.Background())
			testcleanup.Add(t, closeClient)
			answered := make(chan answer, 1)
			read := accesslog.HandlerOn("/graph", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				tx, err := database.Pool.Begin(r.Context())
				if err != nil {
					answered <- answer{err: err}
					return
				}
				defer func() { _ = tx.Rollback(r.Context()) }()
				texts, err := graphExcerptBlockTexts(r.Context(), tx, model.Actor{Kind: "user", ID: "alice"}, []refs.Edge{edge})
				answered <- answer{texts: texts, err: err}
			}), nil, slog.New(slog.DiscardHandler), nil)
			go read.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(client, http.MethodGet, "/graph", nil))
			if row.closes {
				if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
					t.Fatalf("%d backends wait behind the transaction that holds document_block_texts, want the read's", waiting)
				}
				closeClient()
			}
			got := testwait.Receive(t, "the excerpts' text read to answer", answered)
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("let document_block_texts go: %v", err)
			}
			switch {
			case row.closes && (got.err == nil || got.texts.timedOut):
				t.Errorf("the read its client closed answered unread %t and %v, want its error and nothing marked unread", got.texts.timedOut, got.err)
			case !row.closes && (got.err != nil || !got.texts.timedOut):
				t.Errorf("the live read past its bound answered unread %t and %v, want its excerpts unread and no error", got.texts.timedOut, got.err)
			}
		})
	}
}

type clientCloseRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	logged   *logBuffer
}

func newClientCloseRig(t *testing.T, options testServerOptions) *clientCloseRig {
	t.Helper()
	logged := &logBuffer{}
	options.logger = slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	options.tracer = heldRequestTrace{}
	handler, database, _, served := newRegisteredTestServer(t, options)
	return &clientCloseRig{handler: handler, database: database, served: served, logged: logged}
}

func (rig *clientCloseRig) hold(t *testing.T, lock string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that holds %q: %v", lock, err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), lock, args...); err != nil {
		t.Fatalf("take %q: %v", lock, err)
	}
	return holder
}

func (rig *clientCloseRig) release(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the held lock: %v", err)
	}
}

func (rig *clientCloseRig) send(request *http.Request) (*heldRequest, <-chan *httptest.ResponseRecorder) {
	held := &heldRequest{}
	request = request.WithContext(context.WithValue(request.Context(), closeRigRequestKey{}, held))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return held, answered
}

func (rig *clientCloseRig) requireClosedByItsClient(t *testing.T, lock, method, route string, request func(context.Context) *http.Request, args ...any) *httptest.ResponseRecorder {
	t.Helper()
	holder := rig.hold(t, lock, args...)
	client, closeClient := context.WithCancel(context.Background())
	defer closeClient()
	from := rig.logged.Len()
	held, answered := rig.send(request(client))
	testwait.Until(t, "a statement of the request to queue behind the held lock", func() (string, bool) {
		select {
		case early := <-answered:
			t.Fatalf("%s %s answered %d before a statement of it queued behind the held lock: %s", method, route, early.Code, early.Body.String())
		default:
		}
		backends := held.backends()
		for _, pid := range backends {
			queued, err := storetest.QueuedBehind(context.Background(), holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return fmt.Sprintf("backend %d queued", pid), true
			}
		}
		return fmt.Sprintf("none of the request's backends %v queued", backends), false
	})
	closeClient()
	answer := testwait.Receive(t, "the request its client closed to answer", answered)
	rig.release(t, holder)
	written := rig.logged.String()[from:]
	requireRouteStatus(t, written, method, route, accesslog.StatusClientClosed)
	if faults := errorLinesIn(written); len(faults) != 0 {
		t.Errorf("%s %s, closed by its client mid-statement, wrote level=ERROR lines:\n%s", method, route, strings.Join(faults, "\n"))
	}
	return answer
}

func (rig *clientCloseRig) requireOwnBound(t *testing.T, lock, method, route string, request func(context.Context) *http.Request, status int, args ...any) *httptest.ResponseRecorder {
	t.Helper()
	holder := rig.hold(t, lock, args...)
	from := rig.logged.Len()
	_, answered := rig.send(request(t.Context()))
	answer := testwait.Receive(t, "the live request past its bound to answer", answered)
	rig.release(t, holder)
	if answer.Code != status {
		t.Errorf("%s %s past its bound answered %d %s, want %d", method, route, answer.Code, answer.Body.String(), status)
	}
	requireRouteStatus(t, rig.logged.String()[from:], method, route, status)
	return answer
}

func requireRouteStatus(t *testing.T, written, method, route string, status int) {
	t.Helper()
	var named []string
	for _, line := range accesslogtest.Lines(written) {
		if strings.Contains(line, " method="+method+" ") && strings.Contains(line, " route="+route+" ") {
			named = append(named, line)
		}
	}
	if len(named) != 1 || !strings.Contains(named[0], fmt.Sprintf(" status=%d ", status)) {
		t.Errorf("the access lines of %s %s are %q, want one with status=%d", method, route, named, status)
	}
}

func requireAnsweredInternalError(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := refusalOf(t, answer); answer.Code != http.StatusInternalServerError || code != apicode.InternalError.V1Name() {
		t.Errorf("the request its client closed was answered %d %s, want the 500 %s it met", answer.Code, answer.Body.String(), apicode.InternalError.V1Name())
	}
}

type closeRigRequestKey struct{}

type heldRequest struct {
	mu    sync.Mutex
	pids  []uint32
	ended []error
}

func (h *heldRequest) ran(pid uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.pids, pid) {
		h.pids = append(h.pids, pid)
	}
}

func (h *heldRequest) end(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ended = append(h.ended, err)
}

func (h *heldRequest) backends() []uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.pids)
}

func (h *heldRequest) endedWith() []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ended)
}

type heldRequestTrace struct{}

func heldRequestOf(ctx context.Context) *heldRequest {
	held, _ := ctx.Value(closeRigRequestKey{}).(*heldRequest)
	return held
}

func (heldRequestTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if held := heldRequestOf(ctx); held != nil {
		held.ran(conn.PgConn().PID())
	}
	return ctx
}

func (heldRequestTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if held := heldRequestOf(ctx); held != nil {
		held.end(data.Err)
	}
}

func (heldRequestTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if held := heldRequestOf(ctx); held != nil {
		held.ran(conn.PgConn().PID())
	}
	return ctx
}

func (heldRequestTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if held := heldRequestOf(ctx); held != nil {
		held.end(data.Err)
	}
}

func (heldRequestTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
