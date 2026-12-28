package accesslog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestClosedByClientInReadsTheRequestOnItsContext(t *testing.T) {
	if ClosedByClientIn(context.Background(), context.Canceled) {
		t.Error("ClosedByClientIn of a context no request made = true, want false")
	}
	closedClient := func(ctx context.Context) context.Context {
		closed, closeClient := context.WithCancel(ctx)
		closeClient()
		return closed
	}
	for _, test := range []struct {
		name   string
		end    func(context.Context) context.Context
		err    error
		hide   bool
		closed bool
	}{
		{"its client closed it", closedClient, fmt.Errorf("read the store: %w", context.Canceled), false, true},
		{"its context is live", func(ctx context.Context) context.Context { return ctx }, context.Canceled, false, false},
		{"its context reached a deadline", func(ctx context.Context) context.Context {
			ended, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
			t.Cleanup(cancel)
			return ended
		}, context.Canceled, false, false},
		{"a dependency's failure", closedClient, errors.New("the store answered 500"), false, false},
		{"its client closed it under a layer that hides the close", closedClient, context.Canceled, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			logged := &lockedBuffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			closed, marked := false, false
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				if test.hide {
					ctx = HideClientClose(ctx)
				}
				closed = ClosedByClientIn(ctx, test.err)
				w.WriteHeader(http.StatusInternalServerError)
				marked = MarkedClosedByClient(r.Context())
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(test.end(context.Background())))
			want, debug := "status=500 ", 0
			if test.closed {
				want, debug = "status=499 ", 1
			}
			if closed != test.closed || marked != test.closed {
				t.Errorf("ClosedByClientIn = %v and the request marked %v, want %v", closed, marked, test.closed)
			}
			carries(t, line(t, logged), " "+want)
			if got := strings.Count(logged.Lines(closedByClientMessage), "\n"); got != debug {
				t.Errorf("%d debug lines %q, want %d", got, closedByClientMessage, debug)
			}
		})
	}
}
