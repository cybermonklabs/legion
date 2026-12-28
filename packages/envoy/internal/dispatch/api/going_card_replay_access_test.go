package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func shortCardReplayFixtureRun(t *testing.T, f projectAccessFixture, login, kind, id, marker string) string {
	t.Helper()
	run, err := f.served.recordGoingRequest(store.WithSystemWork(t.Context()), model.Actor{Kind: "user", ID: login}, "", "Where is it?")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []going.Event{going.Text(marker), going.Item(going.Hit{Kind: kind, ID: id, Title: marker, Href: "/source/" + id})} {
		if _, err := appendGoingEvent(t.Context(), f.database.Pool, run.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := endGoingRun(t.Context(), f.database.Pool, run.ID, going.End(3, 1)); err != nil {
		t.Fatal(err)
	}
	return run.ID
}

type firstShortCardReplayFlush struct {
	*httptest.ResponseRecorder
	once  sync.Once
	flush func()
}

func (w *firstShortCardReplayFlush) Flush() {
	w.once.Do(w.flush)
	w.ResponseRecorder.Flush()
}

func TestShortCardSweptRunNeverAuthorizesBufferedFrames(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	key := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	run := shortCardReplayFixtureRun(t, f, "bob", "issue", key, "swept private source marker")
	setVaultVisibility(t, f, model.ProjectPrivate)
	firstFlush, proceed := make(chan struct{}), make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(proceed) }) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer unblock()
	response := &firstShortCardReplayFlush{ResponseRecorder: httptest.NewRecorder(), flush: func() { close(firstFlush); <-proceed }}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+run+"/stream", nil).WithContext(ctx)
	request.Header.Set("X-Dispatch-User", "bob")
	done := make(chan bool, 1)
	go func() { f.handler.ServeHTTP(response, request); done <- true }()
	select {
	case <-firstFlush:
	case <-done:
		t.Fatalf("stream ended before its first flush: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	lock, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(ctx, `lock table project_access in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	unblock()
	testwait.UntilBeforeAnswer(t, "the stream source check blocked in fresh viewer resolution", "stream", done, func() (bool, bool) {
		var blocked bool
		err := f.database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and query like '/* project access: VisibleProjectsSQL%')`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if gone, err := goRunGone(ctx, f.database.Pool, run); err != nil || !gone.removed {
		t.Fatalf("sweep the buffered run: %+v, error %v", gone, err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the swept stream finishes", func() (bool, bool) {
		select {
		case <-done:
			return true, true
		default:
			return false, false
		}
	})
	if body := response.Body.String(); strings.Contains(body, "swept private source marker") || strings.Contains(body, key) {
		t.Errorf("stream emitted its buffered revoked text or item after sweep: %s", body)
	}
}
