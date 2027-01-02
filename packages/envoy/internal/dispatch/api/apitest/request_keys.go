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
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func KeyedRequest(t testing.TB, handler http.Handler, method, target string, body any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		data = encoded
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

const KeyedRigPattern = "/test/{thing}/writes"

func CountRequestKeys(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from request_keys`).Scan(&count); err != nil {
		t.Fatalf("count request keys: %v", err)
	}
	return count
}

func Replayed(response *httptest.ResponseRecorder) bool {
	return response.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"
}

// RequireAnswerAgain holds that repeat is the kept answer of the write that first answered.
func RequireAnswerAgain(t testing.TB, what string, first, repeat *httptest.ResponseRecorder) {
	t.Helper()
	if repeat.Code != first.Code || !Replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Errorf("%s answered %d %s (replayed: %t), want the first answer again: %d %s",
			what, repeat.Code, repeat.Body.String(), Replayed(repeat), first.Code, first.Body.String())
	}
}

func HeldUntilReleased(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	release := make(chan struct{})
	once := sync.OnceFunc(func() { close(release) })
	heldReleases.Lock()
	heldReleases.byTest[t] = append(heldReleases.byTest[t], once)
	heldReleases.Unlock()
	testcleanup.Add(t, func() {
		once()
		heldReleases.Lock()
		delete(heldReleases.byTest, t)
		heldReleases.Unlock()
	})
	return release, once
}

// HoldRoom answers a hook that holds the first call for room until release, and reached, which closes
// once that call has come. The test's end releases it too.
func HoldRoom(t *testing.T, room string) (hook func(string), reached <-chan struct{}, release func()) {
	t.Helper()
	held, release := HeldUntilReleased(t)
	at := make(chan struct{})
	var once sync.Once
	return func(name string) {
		if name == room {
			once.Do(func() { close(at); <-held })
		}
	}, at, release
}

var heldReleases = struct {
	sync.Mutex
	byTest map[testing.TB][]func()
}{byTest: map[testing.TB][]func(){}}

func ReleaseHeld(t testing.TB) {
	heldReleases.Lock()
	releases := heldReleases.byTest[t]
	heldReleases.Unlock()
	for _, release := range releases {
		release()
	}
}

func LoseAnswer(t *testing.T, database *store.Store, key string) {
	t.Helper()
	LoseAnswerWithin(t, database, key, 2*time.Minute)
}

// LoseAnswerWithin takes the stored answer out of key, or out of the key of the invocation's step that key names. Its
// server renewed the lease of the key the time leasedAgo ago.
func LoseAnswerWithin(t *testing.T, database *store.Store, key string, leasedAgo time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update request_keys set status = null, headers = null, response = null,
		       leased_at = now() - make_interval(secs => $2)
		where idempotency_key = coalesce((select physical_key from request_invocation_steps where step_key = $1), $1)
	`, key, leasedAgo.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lose %s's answer: %v (%d rows)", key, err, tag.RowsAffected())
	}
}

func CommittedAt(t *testing.T, database *store.Store, key string) bool {
	t.Helper()
	var committed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select committed_at is not null from request_keys where idempotency_key = $1`, key,
	).Scan(&committed); err != nil {
		t.Fatalf("read %s's mark: %v", key, err)
	}
	return committed
}

type HeldKey struct {
	Login, Key string
	Request    *http.Request
	Pattern    string
	LeasedAgo  time.Duration
	Status     *int
	Recovery   any
}

func JsonRequest(t *testing.T, method, target string, body any, pathValues map[string]string) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	for name, value := range pathValues {
		request.SetPathValue(name, value)
	}
	return request
}
