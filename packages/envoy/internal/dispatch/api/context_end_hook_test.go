package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/logtest"
)

// A server under Deps.TestHooksEnabled writes contextEndLine, naming the request's method, path and
// remote address, for a request whose context ends while its route's handler runs, and no line
// for a request whose handler returned first. A server without test hooks writes no such line
// for either. Each row runs in a testing/synctest bubble: the line is written on a goroutine of
// its own once the context ends, and synctest.Wait returns only once that goroutine, where there
// is one, has ended, so a line that is absent after it is never written.
func TestATestHookedServerLogsARequestWhoseContextEndsWhileItsHandlerRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		hooks bool
		lines int
	}{
		{"with test hooks", true, 1},
		{"without test hooks", false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var logs logtest.Buffer
				s := &server{deps: Deps{TestHooksEnabled: row.hooks, Logger: slog.New(slog.NewTextHandler(&logs, nil))}}
				serve := func(ctx context.Context, handler http.HandlerFunc) (done chan struct{}) {
					request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/agents/a-session/messages", nil)
					request.RemoteAddr = "192.0.2.7:4242"
					done = make(chan struct{})
					go func() {
						defer close(done)
						s.routeOwnHandler(apiRoute{routeRow: routeRow{Handler: handler}}).ServeHTTP(httptest.NewRecorder(), request)
					}()
					return done
				}

				returned, endReturned := context.WithCancel(context.Background())
				<-serve(returned, func(http.ResponseWriter, *http.Request) {})
				endReturned()
				synctest.Wait()
				if got := logs.Lines(contextEndLine); got != "" {
					t.Fatalf("a request whose handler returned before its context ended was logged:\n%s", got)
				}

				entered, release := make(chan struct{}), make(chan struct{})
				cut, cutClient := context.WithCancel(context.Background())
				done := serve(cut, func(_ http.ResponseWriter, r *http.Request) {
					close(entered)
					<-r.Context().Done()
					<-release
				})
				<-entered
				cutClient()
				synctest.Wait()
				got := logs.Lines(contextEndLine)
				if n := strings.Count(got, "\n"); n != row.lines {
					t.Fatalf("a request whose context ended while its handler ran was logged %d times, want %d:\n%s", n, row.lines, logs.String())
				}
				for _, part := range []string{"method=POST", "path=/api/v1/agents/a-session/messages", "remote=192.0.2.7:4242"} {
					if row.lines > 0 && !strings.Contains(got, part) {
						t.Errorf("the line %q does not name %s", got, part)
					}
				}
				close(release)
				<-done
			})
		})
	}
}
