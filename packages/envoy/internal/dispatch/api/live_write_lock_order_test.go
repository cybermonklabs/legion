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

			f.persistence.holdNextAppend()
			uploads := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				uploads <- f.request(ctx, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
					"name": f.document.Name, "content": "before\n\nuploaded",
					"precondition": map[string]string{"document": token},
				})
			}()
			f.persistence.waitHeld(t)
			writes := make(chan *httptest.ResponseRecorder, 1)
			go func() { writes <- test.write(f, ctx, token) }()
			if response, early := storetest.AwaitWriterInMemory(t, f.database, test.name+" behind the upload", writes); early {
				t.Fatalf("%s answered while the upload was held: status=%d body=%s", test.name, response.Code, response.Body.String())
			}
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
	persistence *heldAppendStore
	document    model.Artifact
}

func newUploadRaceFixture(t *testing.T) *uploadRaceFixture {
	t.Helper()
	f := &uploadRaceFixture{}
	f.handler, f.database = newInteractionHandler(t, func(database *store.Store) docs.API {
		f.persistence = &heldAppendStore{PgVersioned: docs.NewPgVersioned(database)}
		service := docs.New(docs.Deps{
			Store:       database,
			Persistence: f.persistence,
			Identity:    headerIdentity(database),
			Clock:       clocktest.Held(),
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
		testcleanup.Add(t, f.persistence.release)
		return service
	})
	if response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	f.document = createProjectDocument(t, f.handler, "TEST", "notes", "before")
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
