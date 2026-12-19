package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/clock"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Under Deps.TestHooksEnabled a route's handler runs on a context that records its listener sends,
// and the line its context's end writes names each send still in flight under its key: ended for
// one made on the handler's own context, which the hook cancels before it reads, and live for one
// made on context.WithoutCancel of it.
func TestATestHookedServersContextEndLineNamesEachSendInFlight(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	reached := make(chan struct{}, 2)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		select {
		case <-release:
			_, _ = w.Write([]byte(`{"event_id":"e1","recipient":"s1"}`))
		case <-r.Context().Done():
		}
	}))
	defer listener.Close()
	client := dispatchenvoy.New(listener.URL, dispatchenvoy.WithSendRecorder(),
		dispatchenvoy.WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))),
		dispatchenvoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listener.URL)))
	var logs logtest.Buffer
	s := &server{deps: Deps{TestHooksEnabled: true, Logger: slog.New(slog.NewTextHandler(&logs, nil))}}
	cut, cutClient := context.WithCancel(context.Background())
	defer cutClient()
	request := httptest.NewRequestWithContext(cut, http.MethodPost, "/api/v1/agents/a-session/messages", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.routeOwnHandler(apiRoute{routeRow: routeRow{Handler: func(_ http.ResponseWriter, r *http.Request) {
			var sends sync.WaitGroup
			for key, ctx := range map[string]context.Context{
				"on-request:steer": r.Context(),
				"detached:steer":   context.WithoutCancel(r.Context()),
			} {
				sends.Go(func() {
					_, _ = client.Send(ctx, dispatchenvoy.SendInput{TargetSession: "s1", Message: "held", IdempotencyKey: key})
				})
			}
			sends.Wait()
		}}}).ServeHTTP(httptest.NewRecorder(), request)
	}()
	defer func() {
		close(release)
		<-done
	}()
	for range 2 {
		testwait.Receive(t, "a send to reach the listener", reached)
	}

	cutClient()
	line := testwait.Until(t, "the line that the request's context ended", func() (string, bool) {
		got := logs.Lines(contextEndLine)
		return got, got != ""
	})
	for _, want := range []string{"sends.on-request:steer=ended", "sends.detached:steer=live"} {
		if !slices.Contains(strings.Fields(line), want) {
			t.Errorf("the line %q does not name %s", line, want)
		}
	}
}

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
