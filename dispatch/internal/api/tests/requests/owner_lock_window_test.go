//go:build testhooks

package requests_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/files/filestest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type sourceWindow struct {
	path             func(project, repo string) string
	table, eventType string
}

var (
	architectureSourceWindow = sourceWindow{apitest.SourcePath, "architecture_sources", "settings.architecture_source.updated"}
	specSourceWindow         = sourceWindow{func(project, repo string) string {
		return "/api/v2/projects/" + project + "/spec-sources/" + repo
	}, "spec_sources", "settings.spec_source.updated"}
)

func (w sourceWindow) adds(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	return w.write(t, base, http.MethodPut, false)
}

func (w sourceWindow) moves(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	return w.write(t, base, http.MethodPut, true)
}

func (w sourceWindow) removes(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	return w.write(t, base, http.MethodDelete, true)
}

func (w sourceWindow) write(t *testing.T, base testserver.RouteFixture, method string, stored bool) apitest.LockedItemWrite {
	t.Helper()
	base.Options = testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake("acme/app"))
	fixture := base.Issue(t, "Source")
	target := w.path("LOCK", "acme/app")
	if stored {
		if seeded := apitest.DispatchRequest(t, fixture.Handler, http.MethodPut, target, map[string]string{"branch": "main"}, "alice"); seeded.Code != http.StatusOK {
			t.Fatalf("name the source: status=%d body=%s", seeded.Code, seeded.Body.String())
		}
	}
	body, branch, status, rows := any(map[string]string{"branch": "release"}), "release", http.StatusOK, 1
	if method == http.MethodDelete {
		body, branch, status, rows = nil, "main", http.StatusNoContent, 0
	}
	testserver.AwaitSettledDocuments(t, fixture.Database)
	after := apitest.LastEventID(t, fixture.Database)
	write := fixture.RouteWrite(t, "the row of "+w.table,
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, method, target, body, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != status {
				t.Fatalf("%s %s once the lock was released: status=%d body=%s, want %d", method, target, answer.Code, answer.Body.String(), status)
			}
			if left := fixture.RowCount(t, `select count(*) from `+w.table+` where project_key = 'LOCK' and repo = 'acme/app' and branch = $1`, branch); left != rows {
				t.Fatalf("%s holds %d rows of acme/app on %s, want %d", w.table, left, branch, rows)
			}
			apitest.RequireOnlyEvent(t, fixture.Database, after, w.eventType, store.ProjectOwner("LOCK"), map[string]any{
				"deleted": method == http.MethodDelete, "source": map[string]any{"repo": "acme/app", "branch": branch},
			})
		})
	write.Owner = store.ProjectOwner("LOCK")
	return write
}

func TestASpecSourceWriteThatMeetsTheEarlierLockOrderIsStoredOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(*testing.T, testserver.RouteFixture) apitest.LockedItemWrite
	}{
		{"a source moved", specSourceWindow.moves},
		{"a source removed", specSourceWindow.removes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			apitest.CrossEarlierLockOrder(t, row.ready(t, testserver.RouteFixture{}),
				`select 1 from spec_sources where project_key = 'LOCK' and repo = 'acme/app' for update`)
		})
	}
}

func readyDecisionKeep(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Keep a decision")
	apitest.RequireAgentWrite(t, "the agent's decisions", apitest.SessionRequest(t, fixture.Handler, http.MethodPost,
		"/api/v1/issues/"+fixture.IssueKey+"/artifacts", map[string]any{
			"name": "choices.md", "content": apitest.KeptDocument, "actor": apitest.SessionActor(),
		}), http.StatusCreated)
	testserver.AwaitSettledDocuments(t, fixture.Database)
	artifactID, blockID := apitest.ReadDecisionDocument(t, fixture.Database, fixture.IssueKey, "choices-md").Id, "d1"
	document, err := api.ServerLoadArtifactForTest(fixture.Served, t.Context(), fixture.Database.Pool, artifactID)
	if err != nil {
		t.Fatalf("load the document: %v", err)
	}
	decision, err := issuekit.Of(fixture.Served.Server).KeptDecision(t.Context(), fixture.Database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, blockID)
	if err != nil {
		t.Fatalf("read the decision %q: %v", blockID, err)
	}
	after := apitest.LastEventID(t, fixture.Database)
	return fixture.RouteWrite(t, "the decision's keep",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/blocks/"+blockID+"/keep",
				map[string]any{"text_sha256": decision.TextSHA256}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("keep the decision once the lock was released: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if keeps := fixture.RowCount(t, `select count(*) from agreements where artifact_id = $1::uuid and login = 'alice'`, artifactID); keeps != 1 {
				t.Fatalf("the document holds %d keeps, want alice's one", keeps)
			}
			apitest.RequireOnlyEvent(t, fixture.Database, after, "decision.kept", store.IssueOwner(fixture.IssueKey),
				map[string]any{"artifact_id": artifactID, "block_id": blockID})
		})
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
			return apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"name": "notes.md", "content": "The notes.\n"}, "alice")
		}},
		{"file", func(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
			return apitest.MultipartRequest(t, handler, path, map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", []byte{0, 1, 2}, "alice")
		}},
		{"image", func(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
			return apitest.MultipartRequest(t, handler, path, map[string]string{"name": "notes.png"}, "notes.png", "image/png", apitest.PngBytes("the notes"), "alice")
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{Files: filestest.NewMemory()}, "Upload", "A spec.\n")
			testserver.AwaitSettledDocuments(t, fixture.Database)
			after := apitest.LastEventID(t, fixture.Database)
			holder := apitest.BeginGateHold(t, fixture.Database, "the new document's owner lock")
			defer holder.Release()
			type hold struct {
				owner store.Owner
				err   error
			}
			held := make(chan hold, 1)
			config := fixture.Database.Pool.Config()
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, &newDocumentTrace{hold: func(owner store.Owner) {
				held <- hold{owner, store.LockOwner(context.Background(), holder.Tx, owner)}
			}})
			_, handler, pid := testserver.OneConnectionServerOn(t, fixture.Deps, config)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- row.upload(t, handler) }()

			document := testwait.Receive(t, "the upload to ask for its new document's owner lock", held)
			if document.err != nil {
				t.Fatalf("hold %s: %v", document.owner.LockKey(), document.err)
			}
			if answer, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
				t.Fatalf("the upload answered %d %s while this test held %s", answer.Code, answer.Body.String(), document.owner.LockKey())
			}
			if apitest.HoldsTransactionID(t, holder.Tx, pid()) {
				t.Fatalf("the upload waits for %s, the owner of its event, with a transaction id already open", document.owner.LockKey())
			}
			holder.Release()

			answer := testwait.Receive(t, "the upload to answer once its document was released", answered)
			if answer.Code != http.StatusCreated {
				t.Fatalf("the upload answered %d %s, want 201", answer.Code, answer.Body.String())
			}
			if stored := fixture.RowCount(t, `select count(*) from artifacts where id = $1::uuid and project_key = 'LOCK' and kind = '`+row.kind+`'`, document.owner.Key); stored != 1 {
				t.Fatalf("the project holds %d documents %s of kind %s, want 1", stored, document.owner.Key, row.kind)
			}
			apitest.RequireOnlyEvent(t, fixture.Database, after, "artifact.created", document.owner,
				map[string]any{"artifact": map[string]any{"id": document.owner.Key, "kind": row.kind}})
		})
	}
}
