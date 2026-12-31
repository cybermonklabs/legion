package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/metrics"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	firstConnectionWaitSetting: func(t *testing.T) {
		for value, want := range map[string]time.Duration{"": 500 * time.Millisecond, " ": 500 * time.Millisecond, " 750ms ": 750 * time.Millisecond, "2s": 2 * time.Second} {
			got := resolveWith(t, map[string]string{firstConnectionWaitSetting: value}).ConnectionWaits
			if want := (connwait.Bounds{First: want, Later: 2 * time.Second}); got != want {
				t.Errorf("%s=%q: got %+v, want %+v", firstConnectionWaitSetting, value, got, want)
			}
		}
		for _, value := range []string{"0s", "-1s", "1", "soon"} {
			refusedWith(t, map[string]string{firstConnectionWaitSetting: value}, firstConnectionWaitSetting+`="`+value+`" (expected a positive Go duration`)
		}
		refusedWith(t, map[string]string{firstConnectionWaitSetting: "3s"}, firstConnectionWaitSetting+"=3s is longer than "+laterConnectionWaitSetting+"=2s")
	},
	laterConnectionWaitSetting: func(t *testing.T) {
		for value, want := range map[string]time.Duration{"": 2 * time.Second, " ": 2 * time.Second, "1s": time.Second, " 2500ms ": 2500 * time.Millisecond} {
			got := resolveWith(t, map[string]string{laterConnectionWaitSetting: value}).ConnectionWaits
			if want := (connwait.Bounds{First: 500 * time.Millisecond, Later: want}); got != want {
				t.Errorf("%s=%q: got %+v, want %+v", laterConnectionWaitSetting, value, got, want)
			}
		}
		for _, value := range []string{"0s", "-1s", "2", "soon"} {
			refusedWith(t, map[string]string{laterConnectionWaitSetting: value}, laterConnectionWaitSetting+`="`+value+`" (expected a positive Go duration`)
		}
	},
})

func TestTheBoundsOfAConnectionWaitAreMetrics(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	registerConnectionWaitMetrics(registry, connwait.Bounds{First: 1250 * time.Millisecond, Later: 2 * time.Second})
	answer := httptest.NewRecorder()
	registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{"dispatch_db_first_connection_wait_bound_seconds 1.25\n", "dispatch_db_later_connection_wait_bound_seconds 2\n"} {
		if !strings.Contains(answer.Body.String(), want) {
			t.Errorf("GET /metrics has no line %q:\n%s", want, answer.Body)
		}
	}
}
