//go:build testhooks

package apitest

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type UploadRaceFixture struct {
	Handler     http.Handler
	Database    *store.Store
	Persistence *HeldAppendStore
	Document    model.Artifact
}

func (f *UploadRaceFixture) Request(ctx context.Context, method, target string, body any) *httptest.ResponseRecorder {
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, request)
	return response
}

func AwaitWithin(t *testing.T, responses <-chan *httptest.ResponseRecorder, cancel context.CancelFunc, name string) *httptest.ResponseRecorder {
	t.Helper()
	testcleanup.Add(t, cancel)
	return testwait.Receive(t, name+" to answer", responses)
}

type HeldAppendStore struct {
	*docs.PgVersioned
	mu       sync.Mutex
	hold     bool
	held     chan struct{}
	releaser chan struct{}
}

func (s *HeldAppendStore) HoldNextAppend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold = true
	s.held = make(chan struct{})
	s.releaser = make(chan struct{})
}

func (s *HeldAppendStore) WaitHeld(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	held := s.held
	s.mu.Unlock()
	testwait.Receive(t, "the upload to reach its transactional append", held)
}

func (s *HeldAppendStore) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.releaser != nil {
		CloseTestGate(s.releaser)
	}
}

func (s *HeldAppendStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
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
