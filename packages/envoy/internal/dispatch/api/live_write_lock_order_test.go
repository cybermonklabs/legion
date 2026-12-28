package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			t.Parallel()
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
		// The service's timers run on a fake clock nothing moves, so no settlement runs by itself
		// and takes the document's owner row behind the race.
		service := docs.New(docs.Deps{
			Store:       database,
			Persistence: f.persistence,
			Identity:    headerIdentity(database),
			Clock:       clocktest.Held(),
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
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

func (f *uploadRaceFixture) waitForWriteToEngage(t *testing.T, uploader, writer uint32) {
	t.Helper()
	testwait.Until(t, "the second write to enter its document operation or queue behind the upload (whether its backend has queued)", func() (bool, bool) {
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

func awaitWithin(t *testing.T, responses <-chan *httptest.ResponseRecorder, cancel context.CancelFunc, name string) *httptest.ResponseRecorder {
	t.Helper()
	testcleanup.Add(t, cancel)
	return testwait.Receive(t, name+" to answer", responses)
}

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
