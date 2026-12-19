package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A project document upload and another write to the same document, started together, both
// finish. The upload is held inside its transactional append, holding whatever it took before
// it, until the second request has either entered its document operation (it holds the owner
// row by then) or queued behind the upload. A write that waits for the in-memory writer slot while
// holding a lock the slot's holder needs is a cycle Postgres cannot see, so both would hang. The
// upload and the write each run on a connection of their own, so the wait watches the write's
// backend queue behind the upload's (storetest.QueuedBehindBackend), and no other session waiting
// on a lock is taken for it.
func TestProjectDocumentUploadAndAConcurrentWriteBothFinish(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(f *uploadRaceFixture, ctx context.Context, token string) *httptest.ResponseRecorder
		want  int
	}{
		{
			name: "conditional edit",
			write: func(f *uploadRaceFixture, ctx context.Context, token string) *httptest.ResponseRecorder {
				return f.request(ctx, http.MethodPost, "/api/v1/artifacts/"+f.document.ID+"/edits", map[string]any{
					"ops":          []map[string]string{{"op": "replace", "find": "before", "with": "edited"}},
					"precondition": map[string]string{"document": token},
				})
			},
			// The token predates the upload, which the edit sees committed.
			want: http.StatusConflict,
		},
		{
			name: "unconditional edit",
			write: func(f *uploadRaceFixture, ctx context.Context, _ string) *httptest.ResponseRecorder {
				return f.request(ctx, http.MethodPost, "/api/v1/artifacts/"+f.document.ID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "replace", "find": "before", "with": "edited"}},
				})
			},
			want: http.StatusOK,
		},
		{
			name: "anchored comment",
			write: func(f *uploadRaceFixture, ctx context.Context, _ string) *httptest.ResponseRecorder {
				return f.request(ctx, http.MethodPost, "/api/v1/artifacts/"+f.document.ID+"/comments", map[string]any{
					"body":   "Why before?",
					"anchor": map[string]string{"artifact": f.document.Slug, "quote": "before"},
				})
			},
			want: http.StatusCreated,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newUploadRaceFixture(t)
			token := readDocumentPrecondition(t, f.handler, f.document.ID).Token
			ctx, cancel := context.WithCancel(context.Background())
			testcleanup.Add(t, cancel)

			uploading, writing := *f, *f
			var uploadPID, writePID uint32
			uploading.handler, uploadPID = oneConnectionHandler(t, f.deps)
			writing.handler, writePID = oneConnectionHandler(t, f.deps)
			f.persistence.holdNextAppend()
			uploads := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				uploads <- uploading.request(ctx, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
					"name": f.document.Name, "content": "before\n\nuploaded",
					"precondition": map[string]string{"document": token},
				})
			}()
			f.persistence.waitHeld(t)
			f.docs.arm()
			writes := make(chan *httptest.ResponseRecorder, 1)
			go func() { writes <- test.write(&writing, ctx, token) }()
			f.waitForWriteToEngage(t, uploadPID, writePID)
			f.persistence.release()

			upload := awaitWithin(t, uploads, cancel, "project document upload")
			write := awaitWithin(t, writes, cancel, test.name)
			if upload.Code != http.StatusCreated {
				t.Fatalf("upload: status=%d body=%s", upload.Code, upload.Body.String())
			}
			if write.Code != test.want {
				t.Fatalf("%s: status=%d body=%s, want %d", test.name, write.Code, write.Body.String(), test.want)
			}
		})
	}
}

type uploadRaceFixture struct {
	handler     http.Handler
	database    *store.Store
	deps        Deps
	docs        *engagingDocs
	persistence *heldAppendStore
	probe       *pgx.Conn
	document    model.Artifact
}

func newUploadRaceFixture(t *testing.T) *uploadRaceFixture {
	t.Helper()
	f := &uploadRaceFixture{}
	f.handler, f.database, f.deps = newInteractionDeps(t, func(database *store.Store) docs.API {
		f.persistence = &heldAppendStore{PgVersioned: docs.NewPgVersioned(database)}
		service := docs.New(docs.Deps{
			Store:       database,
			Persistence: f.persistence,
			Identity:    headerIdentity(database),
			Settle:      time.Hour,
		})
		// Runs before the service shuts down: a failed assertion must not leave the upload
		// held inside its transaction.
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		testcleanup.Add(t, f.persistence.release)
		f.docs = &engagingDocs{API: service, engaged: make(chan struct{})}
		return f.docs
	})
	if response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	f.document = createProjectDocument(t, f.handler, "TEST", "notes", "before")
	probe, err := pgx.ConnectConfig(context.Background(), f.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect database probe: %v", err)
	}
	testcleanup.Add(t, func() { _ = probe.Close(context.Background()) })
	f.probe = probe
	return f
}

func (f *uploadRaceFixture) request(ctx context.Context, method, target string, body any) *httptest.ResponseRecorder {
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

// waitForWriteToEngage returns once the second request has entered its document operation or its
// backend, writer, waits behind the upload's, uploader, directly or behind an earlier waiter
// (storetest.QueuedBehindBackend). Its one bound is the test binary's deadline
// (testwait.UntilPolling).
func (f *uploadRaceFixture) waitForWriteToEngage(t *testing.T, uploader, writer uint32) {
	t.Helper()
	testwait.UntilPolling(t, 5*time.Millisecond, "the second write to enter its document operation or queue behind the upload (whether its backend has queued)", func() (bool, bool) {
		select {
		case <-f.docs.engaged:
			return false, true
		default:
		}
		queued, err := storetest.QueuedBehindBackend(context.Background(), f.database, uploader, writer)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
}

// awaitWithin waits for a request that must not hang. Its one bound is the test binary's deadline
// (testwait.Receive): a deadlocked pair fails the test by name there. cancel, which cancels every
// request the test started, is registered as a cleanup after the fixture's, so it runs before them
// and a deadlocked pair is cut loose before the fixture shuts its services down.
func awaitWithin(t *testing.T, responses <-chan *httptest.ResponseRecorder, cancel context.CancelFunc, name string) *httptest.ResponseRecorder {
	t.Helper()
	testcleanup.Add(t, cancel)
	return testwait.Receive(t, name+" to answer", responses)
}

// heldAppendStore holds the next transactional append it sees, once asked to, until release.
type heldAppendStore struct {
	*docs.PgVersioned
	mu       sync.Mutex
	hold     bool
	held     chan struct{}
	releaser chan struct{}
}

func (s *heldAppendStore) holdNextAppend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold = true
	s.held = make(chan struct{})
	s.releaser = make(chan struct{})
}

// waitHeld waits for the held append to be reached. Its one bound is the test binary's deadline
// (testwait.Receive).
func (s *heldAppendStore) waitHeld(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	held := s.held
	s.mu.Unlock()
	testwait.Receive(t, "the upload to reach its transactional append", held)
}

func (s *heldAppendStore) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.releaser != nil {
		closeTestGate(s.releaser)
	}
}

func (s *heldAppendStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	s.mu.Lock()
	hold := s.hold
	s.hold = false
	held, releaser := s.held, s.releaser
	s.mu.Unlock()
	if hold {
		close(held)
		<-releaser
	}
	return s.PgVersioned.AppendUpdateTx(ctx, tx, room, update, contentChanged)
}

// engagingDocs reports, once armed, the first edit or anchor mark that reaches the document
// service: the handler making it has locked the document's owner row by then.
type engagingDocs struct {
	docs.API
	arming  bool
	mu      sync.Mutex
	engaged chan struct{}
	once    sync.Once
}

func (d *engagingDocs) arm() {
	d.mu.Lock()
	d.arming = true
	d.mu.Unlock()
}

func (d *engagingDocs) engage() {
	d.mu.Lock()
	armed := d.arming
	d.mu.Unlock()
	if armed {
		d.once.Do(func() { close(d.engaged) })
	}
}

func (d *engagingDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	d.engage()
	return d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
}

func (d *engagingDocs) MarkQuote(ctx context.Context, artifactID string, mark docs.MarkSpec, quote string, occurrence *int) (docs.Anchored, error) {
	d.engage()
	return d.API.MarkQuote(ctx, artifactID, mark, quote, occurrence)
}
