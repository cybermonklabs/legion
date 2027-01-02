//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func ServeRequest(t *testing.T, handler http.Handler, method, target string, body any, login string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := NewDispatchRequest(t, method, target, body, login)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func AwaitMarkTurnPlaces(
	t *testing.T, database *store.Store, holder pgx.Tx, atLock, inMemory int, answers ...<-chan *httptest.ResponseRecorder,
) {
	t.Helper()
	type places struct{ AtLock, InMemory int }
	testwait.Until(t, "the writers to wait in their exact turn places", func() (places, bool) {
		for _, answered := range answers {
			select {
			case early := <-answered:
				t.Fatalf("the writer answered %d %s before its holder released", early.Code, early.Body.String())
			default:
			}
		}
		var waiting int
		var err error
		if holder != nil {
			waiting, err = storetest.LockWaiters(testwait.ReadingContext(t), holder)
		} else {
			err = database.Pool.QueryRow(testwait.ReadingContext(t), `
				select count(*) from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'
			`).Scan(&waiting)
		}
		if err != nil {
			t.Fatalf("read the writers waiting in Postgres: %v", err)
		}
		got := places{waiting, database.Pool.WritersInMemoryForTest()}
		return got, got == (places{atLock, inMemory})
	})
}
