package accesslog

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

//nolint:paralleltest // it sets the process-wide slog.SetDefault.
func TestTheServerLogsOneLineAMinuteWhileItRefusesConnectionWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logged bytes.Buffer
		before := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
		defer slog.SetDefault(before)
		observer := NewObserver(metrics.New(), []TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
		refuse := func(wait RefusedWait) {
			observer.refused(http.MethodGet, "/r", http.StatusServiceUnavailable, overloadRefusal{code: "DATABASE_BUSY", wait: wait})
		}

		refuse(TurnWait)
		time.Sleep(2 * refusedWaitsEvery)
		if logged.Len() != 0 {
			t.Errorf("a refused turn alone logged\n%s", logged.String())
		}

		refuse(FirstWait)
		refuse(LaterWait)
		time.Sleep(refusedWaitsEvery / 2)
		refuse(LaterWait)
		time.Sleep(refusedWaitsEvery)
		refuse(FirstWait)
		time.Sleep(5 * refusedWaitsEvery)
		synctest.Wait()
		lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("two minutes with refusals logged %d lines, want 2:\n%s", len(lines), logged.String())
		}
		for i, want := range []map[string]string{
			{"level": "WARN", "refused": "3", "first_wait": "1", "later_wait": "2"},
			{"level": "WARN", "refused": "1", "first_wait": "1", "later_wait": "0"},
		} {
			for key, value := range want {
				if got := accesslogtest.Field(lines[i], key); got != value {
					t.Errorf("line %d has %s=%s, want %s: %s", i+1, key, got, value, lines[i])
				}
			}
		}
	})
}
