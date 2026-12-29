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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type UploadRaceFixture struct {
	Handler     http.Handler
	Database    *store.Store
	Docs        *EngagingDocs
	Persistence *HeldAppendStore
	Probe       *pgx.Conn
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

func (f *UploadRaceFixture) WaitForWriteToEngage(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the second write to enter its document operation or wait on a database lock (the backends waiting on a lock)", func() (int, bool) {
		select {
		case <-f.Docs.Engaged:
			return 0, true
		default:
		}
		var waiting int
		if err := f.Probe.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+`
		`).Scan(&waiting); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return waiting, waiting > 0
	})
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

type EngagingDocs struct {
	docs.API
	arming  bool
	mu      sync.Mutex
	Engaged chan struct{}
	once    sync.Once
}

func (d *EngagingDocs) Arm() {
	d.mu.Lock()
	d.arming = true
	d.mu.Unlock()
}

func (d *EngagingDocs) engage() {
	d.mu.Lock()
	armed := d.arming
	d.mu.Unlock()
	if armed {
		d.once.Do(func() { close(d.Engaged) })
	}
}

func (d *EngagingDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	d.engage()
	return d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
}

func (d *EngagingDocs) MarkQuote(ctx context.Context, artifactID string, mark docs.MarkSpec, quote string, occurrence *int) (docs.Anchored, error) {
	d.engage()
	return d.API.MarkQuote(ctx, artifactID, mark, quote, occurrence)
}
