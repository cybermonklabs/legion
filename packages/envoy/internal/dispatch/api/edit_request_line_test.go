package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type timedLoadStore struct {
	docs.VersionedStore
	loading func()
}

func (s timedLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	s.loading()
	return s.VersionedStore.Load(ctx, room)
}

func editLineFields(line string) map[string]string {
	fields := make(map[string]string)
	for _, field := range strings.Fields(line) {
		if key, value, found := strings.Cut(field, "="); found && strings.HasPrefix(key, "edit_") {
			fields[key] = value
		}
	}
	return fields
}

func requireEditLineFields(t *testing.T, line string, want map[string]string) {
	t.Helper()
	if got := editLineFields(line); !maps.Equal(got, want) {
		t.Errorf("the edit's request line has the edit fields %v, want %v:\n%s", got, want, line)
	}
}

func storedHistoryBytesOf(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	total := 0
	for _, update := range updates {
		total += len(update)
	}
	if total == 0 {
		t.Fatalf("document %s has no stored history, so nothing here is tested", artifactID)
	}
	return strconv.Itoa(total)
}

func TestAnEditsRequestLineShowsWhereItsTimeWent(t *testing.T) {
	t.Parallel()
	const (
		otherWriter = 3 * time.Second
		load        = 200 * time.Millisecond
		commit      = 50 * time.Millisecond
	)
	requests := clocktest.New(time.Now())
	logged, logger := serverLog()
	handler, database, deps := newTestServer(t, testServerOptions{
		clock: requests, documentClock: clocktest.New(time.Now()), logger: logger, noCompactionQueue: true, browserPeers: true,
		persistence: func(database *store.Store) docs.VersionedStore {
			return timedLoadStore{VersionedStore: docs.NewPgVersioned(database), loading: func() { requests.Advance(load) }}
		},
	})
	replaceSecond := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Second.", "with": "Changed."}}}

	for _, test := range []struct {
		name        string
		project     string
		body        map[string]any
		open        bool
		otherWrites string
		clientLeft  bool
		status      int
		want        map[string]string
	}{
		{
			name: "a document that is not open", project: "SHUT", body: replaceSecond, status: http.StatusOK,
			want: map[string]string{
				"edit_lock_wait_ms": "3000", "edit_lock_held_ms": "250", "edit_load_ms": "200", "edit_document_open": "false",
			},
		},
		{
			name: "a document that a page has open", project: "OPEN", open: true, body: replaceSecond, status: http.StatusOK,
			want: map[string]string{"edit_lock_wait_ms": "3000", "edit_lock_held_ms": "50", "edit_document_open": "true"},
		},
		{
			name: "refused on the document it loaded", project: "FIND", status: http.StatusNotFound,
			body: map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Nowhere.", "with": "Changed."}}},
			want: map[string]string{
				"edit_lock_wait_ms": "3000", "edit_lock_held_ms": "200", "edit_load_ms": "200", "edit_document_open": "false",
			},
		},
		{
			name: "refused under the lock before it read the document", project: "DONE", body: replaceSecond, status: http.StatusConflict,
			otherWrites: `update issues set status = 'done', closed_at = now() where key = $1`,
			want:        map[string]string{"edit_lock_wait_ms": "3000", "edit_lock_held_ms": "0"},
		},
		{
			name: "ended by its client before it had the lock", project: "LEFT", body: replaceSecond, clientLeft: true, status: http.StatusInternalServerError,
			want: map[string]string{"edit_lock_wait_ms": "3000"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := createInteractionIssue(t, handler, test.project, "Timed edit", "First.\n\nSecond.\n")
			if test.open {
				testcleanup.Add(t, connectBrowserPeer(t, deps.Docs.(*docs.Service), issue.PrimaryArtifactID).close)
			}
			before := len(accessLines(t, logged))
			for _, line := range accessLines(t, logged) {
				if fields := editLineFields(line); !strings.Contains(line, "route=/api/v1/artifacts/{id}/edits ") && len(fields) != 0 {
					t.Errorf("the line of a request that edits no document has the edit fields %v:\n%s", fields, line)
				}
			}
			test.want["edit_history_bytes"] = storedHistoryBytesOf(t, database, issue.PrimaryArtifactID)

			hold, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the other writer: %v", err)
			}
			defer hold.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), hold, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("take the issue's lock for the other writer: %v", err)
			}
			editHandler, pid := oneConnectionHandler(t, deps)
			ctx, closeRequest := context.WithCancel(store.WithBeforeCommit(t.Context(), func(context.Context, pgx.Tx) error {
				requests.Advance(commit)
				return nil
			}))
			defer closeRequest()
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", test.body, "alice").WithContext(ctx)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				editHandler.ServeHTTP(response, request)
				answered <- response
			}()
			if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
				t.Fatalf("the edit answered %d before it waited for the lock: %s", response.Code, response.Body.String())
			}
			requests.Advance(otherWriter)
			if test.otherWrites != "" {
				if _, err := hold.Exec(t.Context(), test.otherWrites, issue.Key); err != nil {
					t.Fatalf("write under the held lock: %v", err)
				}
			}
			if test.clientLeft {
				closeRequest()
			} else if err := hold.Commit(t.Context()); err != nil {
				t.Fatalf("commit the other writer: %v", err)
			}
			if response := awaitResponse(t, answered); response.Code != test.status {
				t.Fatalf("edit = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			requireEditLineFields(t, oneAccessLogLine(t, logged, before), test.want)
		})
	}
}

func TestAnEditsRequestLineCountsItsWaitForASilentServer(t *testing.T) {
	t.Parallel()
	const answerWait = 500 * time.Millisecond
	requests, documents := clocktest.New(time.Now()), clocktest.New(time.Now())
	logged, logger := serverLog()
	handler, database, deps := newTestServer(t, testServerOptions{clock: requests, documentClock: documents, logger: logger, noCompactionQueue: true})
	issue := createInteractionIssue(t, handler, "TEST", "Edit beside a silent server", "First.\n\nSecond.\n")
	runDocumentRoomSync(t, database, deps.Docs.(*docs.Service))
	silent, err := database.Pool.Dedicated(t.Context(), docs.ListenerApplicationPrefix+"silent")
	if err != nil {
		t.Fatalf("connect the silent server's listener: %v", err)
	}
	testcleanup.Add(t, func() { _ = silent.Close(context.Background()) })
	before := len(accessLines(t, logged))
	historyBytes := storedHistoryBytesOf(t, database, issue.PrimaryArtifactID)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- editDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
			"ops": []map[string]any{{"op": "replace", "find": "Second.", "with": "Changed."}},
		})
	}()
	for _, question := range []struct {
		what   string
		waited time.Duration
	}{
		{"the flush before the edit reads the document", 400 * time.Millisecond},
		{"the question for text the edit would lose", 300 * time.Millisecond},
		{"the flush after the edit's commit", time.Second},
	} {
		documents.AwaitArmedAt(t, question.what+", its wait for the silent server", documents.Now().Add(answerWait))
		requests.Advance(question.waited)
		documents.Advance(answerWait)
	}
	if response := awaitResponse(t, answered); response.Code != http.StatusOK {
		t.Fatalf("edit beside a silent server = %d: %s", response.Code, response.Body.String())
	}
	requireEditLineFields(t, oneAccessLogLine(t, logged, before), map[string]string{
		"edit_lock_wait_ms": "0", "edit_lock_held_ms": "700", "edit_load_ms": "0", "edit_servers_wait_ms": "700",
		"edit_document_open": "false", "edit_history_bytes": historyBytes,
	})
}
