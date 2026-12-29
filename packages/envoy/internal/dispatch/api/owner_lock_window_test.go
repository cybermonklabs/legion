package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireOnlyEvent(t *testing.T, database *store.Store, after int64, eventType string, owner store.Owner, payload any) {
	t.Helper()
	encoded, err := encodeJSON(payload)
	if err != nil {
		t.Fatal(err)
	}
	var appended string
	var events, matching int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(to_jsonb(e)::text, E'\n' order by id), 'none'), count(*), count(*) filter (
			where type = $2 and coalesce('issue:' || issue_key, 'artifact:' || artifact_id, 'project:' || project_key) = $3 and payload @> $4::jsonb)
		from events e where id > $1
	`, after, eventType, owner.LockKey(), encoded).Scan(&appended, &events, &matching); err != nil {
		t.Fatalf("read the events after %d: %v", after, err)
	}
	if events != 1 || matching != 1 {
		t.Fatalf("the write appended %d events, %d of them %s of %s with %s, want that one alone:\n%s",
			events, matching, eventType, owner.LockKey(), encoded, appended)
	}
}

type sourceWindow struct {
	path             func(project, repo string) string
	table, eventType string
}

var (
	architectureSourceWindow = sourceWindow{sourcePath, "architecture_sources", "settings.architecture_source.updated"}
	specSourceWindow         = sourceWindow{specSourcePath, "spec_sources", "settings.spec_source.updated"}
)

func (w sourceWindow) adds(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return w.write(t, base, http.MethodPut, false)
}

func (w sourceWindow) moves(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return w.write(t, base, http.MethodPut, true)
}

func (w sourceWindow) removes(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return w.write(t, base, http.MethodDelete, true)
}

func (w sourceWindow) write(t *testing.T, base routeFixture, method string, stored bool) lockedItemWrite {
	t.Helper()
	base.options = architectureAppOptions(t, specSourceFake("acme/app"))
	fixture := base.issue(t, "Source")
	target := w.path("LOCK", "acme/app")
	if stored {
		if seeded := dispatchRequest(t, fixture.handler, http.MethodPut, target, map[string]string{"branch": "main"}, "alice"); seeded.Code != http.StatusOK {
			t.Fatalf("name the source: status=%d body=%s", seeded.Code, seeded.Body.String())
		}
	}
	body, branch, status, rows := any(map[string]string{"branch": "release"}), "release", http.StatusOK, 1
	if method == http.MethodDelete {
		body, branch, status, rows = nil, "main", http.StatusNoContent, 0
	}
	awaitSettledDocuments(t, fixture.database)
	after := lastEventID(t, fixture.database)
	write := fixture.routeWrite(t, "the row of "+w.table,
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, method, target, body, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != status {
				t.Fatalf("%s %s once the lock was released: status=%d body=%s, want %d", method, target, answer.Code, answer.Body.String(), status)
			}
			if left := fixture.rowCount(t, `select count(*) from `+w.table+` where project_key = 'LOCK' and repo = 'acme/app' and branch = $1`, branch); left != rows {
				t.Fatalf("%s holds %d rows of acme/app on %s, want %d", w.table, left, branch, rows)
			}
			requireOnlyEvent(t, fixture.database, after, w.eventType, store.ProjectOwner("LOCK"), map[string]any{
				"deleted": method == http.MethodDelete, "source": map[string]any{"repo": "acme/app", "branch": branch},
			})
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func readyDecisionNodeKeep(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Keep a decision")
	requireAgentWrite(t, "the agent's decisions", sessionRequest(t, fixture.handler, http.MethodPost,
		"/api/v1/issues/"+fixture.issueKey+"/artifacts", map[string]any{
			"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
		}), http.StatusCreated)
	awaitSettledDocuments(t, fixture.database)
	return decisionKeepWrite(t, fixture, readDecisionDocument(t, fixture.database, fixture.issueKey, "choices-md").id, "d1")
}

func readyDecisionHeadingKeep(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Keep a heading")
	const heading = "## Transport"
	document := seedDecisionsDocument(t, fixture.database, fixture.deps.Docs.(*docs.Service), fixture.issueKey,
		"# Decisions\n\n"+heading+"\n\nHTTP it is.\n")
	block := blockIDsByText(t, fixture.handler, document)[heading]
	awaitQuietDatabase(t, fixture.database, false)
	return decisionKeepWrite(t, fixture, document, block)
}

func decisionKeepWrite(t *testing.T, fixture itemRowFixture, artifactID, blockID string) lockedItemWrite {
	t.Helper()
	document, err := fixture.served.loadArtifact(t.Context(), fixture.database.Pool, artifactID)
	if err != nil {
		t.Fatalf("load the document: %v", err)
	}
	decision, _, err := fixture.served.keptDecision(t.Context(), model.Actor{Kind: "user", ID: "alice"}, document, blockID)
	if err != nil {
		t.Fatalf("read the decision %q: %v", blockID, err)
	}
	after := lastEventID(t, fixture.database)
	return fixture.routeWrite(t, "the decision's keep",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/blocks/"+blockID+"/keep",
				map[string]any{"text_sha256": decision.TextSHA256}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("keep the decision once the lock was released: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if keeps := fixture.rowCount(t, `select count(*) from decision_keeps where artifact_id = $1::uuid and kept_by = 'alice'`, artifactID); keeps != 1 {
				t.Fatalf("the document holds %d keeps, want alice's one", keeps)
			}
			requireOnlyEvent(t, fixture.database, after, "decision.kept", store.IssueOwner(fixture.issueKey),
				map[string]any{"artifact_id": artifactID, "block_id": blockID})
		})
}

func readyIssueAskSnooze(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Ask snooze")
	return askSnoozeWrite(t, fixture, "/api/v1/issues/"+fixture.issueKey+"/asks", false)
}

func readyIssueAskUnsnooze(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Ask un-snooze")
	return askSnoozeWrite(t, fixture, "/api/v1/issues/"+fixture.issueKey+"/asks", true)
}

func readyDocumentAskSnooze(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Document ask snooze")
	document := createProjectDocument(t, fixture.handler, "LOCK", "Snooze notes", "# Snooze notes\n")
	return askSnoozeWrite(t, fixture, "/api/v1/artifacts/"+document.ID+"/asks", false)
}

func readyDocumentAskUnsnooze(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Document ask un-snooze")
	document := createProjectDocument(t, fixture.handler, "LOCK", "Snooze notes", "# Snooze notes\n")
	return askSnoozeWrite(t, fixture, "/api/v1/artifacts/"+document.ID+"/asks", true)
}

func askSnoozeWrite(t *testing.T, fixture itemRowFixture, asks string, snoozed bool) lockedItemWrite {
	t.Helper()
	askID := createSnoozeAsk(t, fixture.handler, asks, "When should this be considered?")
	target := "/api/v1/me/asks/" + askID + "/snooze"
	method, body, status, rows := http.MethodPut, any(map[string]any{
		"snoozed_until": databaseNow(t, fixture.database.Pool).Add(3 * time.Hour).UTC().Format(time.RFC3339),
	}), http.StatusOK, 1
	if snoozed {
		if seeded := dispatchRequest(t, fixture.handler, method, target, body, "alice"); seeded.Code != http.StatusOK {
			t.Fatalf("snooze the ask: status=%d body=%s", seeded.Code, seeded.Body.String())
		}
		method, body, status, rows = http.MethodDelete, nil, http.StatusNoContent, 0
	}
	awaitSettledDocuments(t, fixture.database)
	after := lastEventID(t, fixture.database)
	write := fixture.routeWrite(t, "the caller's snooze of the ask",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, method, target, body, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != status {
				t.Fatalf("%s %s once the lock was released: status=%d body=%s, want %d", method, target, answer.Code, answer.Body.String(), status)
			}
			if left := fixture.rowCount(t, `select count(*) from user_ask_snooze where login = 'alice' and ask_id = $1`, askID); left != rows {
				t.Fatalf("alice holds %d snoozes of the ask, want %d", left, rows)
			}
			requireOnlyEvent(t, fixture.database, after, "user_state.updated", store.ProjectOwner("LOCK"),
				map[string]any{"login": "alice", "changed": []string{"snoozed"}})
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func crossEarlierLockOrder(t *testing.T, write lockedItemWrite, row string, args ...any) {
	t.Helper()
	ctx := context.Background()
	earlier := holdGateRow(t, write.database, "the row as the earlier build locks it", row, args...)
	if _, err := earlier.tx.Exec(ctx, `set local deadlock_timeout = '1min'`); err != nil {
		t.Fatalf("leave the deadlock to the write under test: %v", err)
	}
	answered := make(chan string, 1)
	go func() { answered <- write.call() }()
	if answer, early := storetest.WaitForQueuedBehind(t, earlier.tx, write.pid, answered); early {
		t.Fatalf("the write answered %s while the earlier build held its row", answer)
	}
	err := store.LockOwner(ctx, earlier.tx, write.owner)
	if err != nil && !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		t.Fatalf("take %s as the earlier build does: %v", write.owner.LockKey(), err)
	}
	earlier.release()
	answer := testwait.Receive(t, "the write to answer once the earlier build let go", answered)
	if ended := !strings.HasPrefix(answer, "status=2"); ended == (err != nil) {
		t.Fatalf("the earlier build's take of the owner ended with %v and the write answered %s, want exactly one of them ended", err, answer)
	} else if ended {
		write.call()
	}
	write.wrote(t)
}

func TestASourceWriteThatMeetsTheEarlierLockOrderLeavesNothingAndLandsWhenRepeated(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		table string
		ready func(*testing.T, routeFixture) lockedItemWrite
	}{
		{"an architecture source moved", "architecture_sources", architectureSourceWindow.moves},
		{"an architecture source removed", "architecture_sources", architectureSourceWindow.removes},
		{"a spec source moved", "spec_sources", specSourceWindow.moves},
		{"a spec source removed", "spec_sources", specSourceWindow.removes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			crossEarlierLockOrder(t, row.ready(t, routeFixture{}),
				`select 1 from `+row.table+` where project_key = 'LOCK' and repo = 'acme/app' for update`)
		})
	}
}

type newDocumentTrace struct {
	once sync.Once
	hold func(store.Owner)
}

func (trace *newDocumentTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*newDocumentTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *newDocumentTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if !strings.Contains(query.SQL, "owner_lock") {
			continue
		}
		for _, argument := range query.Arguments {
			keys, _ := argument.([]string)
			if key, single := argument.(string); single {
				keys = []string{key}
			}
			for _, key := range keys {
				if id, found := strings.CutPrefix(key, string(store.OwnerArtifact)+":"); found {
					trace.once.Do(func() { trace.hold(store.ArtifactOwner(id)) })
				}
			}
		}
	}
	return ctx
}

func (*newDocumentTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*newDocumentTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAnUploadOfANewProjectDocumentWaitsForItsOwnerHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/projects/LOCK/artifacts"
	for _, row := range []struct {
		kind   string
		upload func(*testing.T, http.Handler) *httptest.ResponseRecorder
	}{
		{"doc", func(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"name": "notes.md", "content": "The notes.\n"}, "alice")
		}},
		{"file", func(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
			return multipartRequest(t, handler, path, map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", []byte{0, 1, 2}, "alice")
		}},
		{"image", func(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
			return multipartRequest(t, handler, path, map[string]string{"name": "notes.png"}, "notes.png", "image/png", pngBytes("the notes"), "alice")
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			fixture := newItemRowFixture(t, testServerOptions{}, "Upload", "A spec.\n")
			awaitSettledDocuments(t, fixture.database)
			after := lastEventID(t, fixture.database)
			holder := beginGateHold(t, fixture.database, "the new document's owner lock")
			defer holder.release()
			type hold struct {
				owner store.Owner
				err   error
			}
			held := make(chan hold, 1)
			config := fixture.database.Pool.Config()
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, &newDocumentTrace{hold: func(owner store.Owner) {
				held <- hold{owner, store.LockOwner(context.Background(), holder.tx, owner)}
			}})
			_, handler, pid := oneConnectionServerOn(t, fixture.deps, config)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- row.upload(t, handler) }()

			document := testwait.Receive(t, "the upload to ask for its new document's owner lock", held)
			if document.err != nil {
				t.Fatalf("hold %s: %v", document.owner.LockKey(), document.err)
			}
			if answer, early := storetest.WaitForQueuedBehind(t, holder.tx, pid, answered); early {
				t.Fatalf("the upload answered %d %s while this test held %s", answer.Code, answer.Body.String(), document.owner.LockKey())
			}
			if holdsTransactionID(t, holder.tx, pid) {
				t.Fatalf("the upload waits for %s, the owner of its event, with a transaction id already open", document.owner.LockKey())
			}
			holder.release()

			answer := testwait.Receive(t, "the upload to answer once its document was released", answered)
			if answer.Code != http.StatusCreated {
				t.Fatalf("the upload answered %d %s, want 201", answer.Code, answer.Body.String())
			}
			if stored := fixture.rowCount(t, `select count(*) from artifacts where id = $1::uuid and project_key = 'LOCK' and kind = '`+row.kind+`'`, document.owner.Key); stored != 1 {
				t.Fatalf("the project holds %d documents %s of kind %s, want 1", stored, document.owner.Key, row.kind)
			}
			requireOnlyEvent(t, fixture.database, after, "artifact.created", document.owner,
				map[string]any{"artifact": map[string]any{"id": document.owner.Key, "kind": row.kind}})
		})
	}
}
