//go:build testhooks

package accesslog

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/logform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRequestStartEvidenceAcrossCutoff(t *testing.T) {
	logged := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	clk := clocktest.New(time.Unix(0, 0))
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := HandlerOn("/probe/{number}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/probe/1" {
			close(entered)
			<-release
		}
		clk.Advance(37*time.Millisecond + 900*time.Microsecond)
		w.WriteHeader(http.StatusNoContent)
	}), clk, logger, nil)
	handler = RecordRequestStart(handler)

	opened := time.Now()
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/probe/1", nil))
	}()
	<-entered
	cutoff := time.Now().Truncate(time.Millisecond).Add(time.Millisecond)
	testwait.Span(t, time.Until(cutoff.Add(time.Millisecond)), "the wall clock passes the cutoff, which the start stamps are read against")
	close(release)
	<-done
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/probe/2", nil))
	finished := time.Now()

	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 2 {
		t.Fatalf("want two completed requests, got %d:\n%s", len(lines), logged.String())
	}
	field := func(logLine, key string) string {
		for attr := range strings.FieldsSeq(logLine) {
			if value, ok := strings.CutPrefix(attr, key+"="); ok {
				return value
			}
		}
		return ""
	}
	timestamp := func(logLine, key string) time.Time {
		value := field(logLine, key)
		stamp, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t.Errorf("%s: invalid %s timestamp %q: %v", field(logLine, "path"), key, value, err)
		}
		return stamp
	}
	t.Logf("window=[%s, %s)\n%s", opened.UTC().Format(time.RFC3339Nano), cutoff.UTC().Format(time.RFC3339Nano), logged.String())
	for i, path := range []string{"/probe/1", "/probe/2"} {
		logLine := lines[i]
		if got := field(logLine, "path"); got != path {
			t.Fatalf("request %d: got path %q, want %q", i, got, path)
		}
		if got := field(logLine, "elapsed_ms"); got != "37" {
			t.Errorf("%s: elapsed_ms = %q, want 37 from the injected clock", path, got)
		}
		if completion := timestamp(logLine, "time"); !completion.After(cutoff) {
			t.Errorf("%s: completion-only probe must put the request after the cutoff, got %s", path, completion)
		}
	}
	for i, path := range []string{"/probe/1", "/probe/2"} {
		start := timestamp(lines[i], "request_started_at")
		if start.IsZero() {
			continue
		}
		inWindow := !start.Before(opened) && start.Before(cutoff)
		if start.Before(opened) || start.After(finished) || inWindow != (i == 0) {
			t.Errorf("%s: request start %s gives in-window=%t, want %t within the real clock bounds", path, start, inWindow, i == 0)
		}
	}
}

func TestRequestStartEvidenceRequiresTestHooks(t *testing.T) {
	for _, path := range []struct {
		name   string
		route  string
		status int
		serve  http.Handler
	}{
		{"normal", "/probe", 204, HandlerFunc("/probe", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}, nil)},
		{"refused", RefusedRoute, 400, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Refused(w, r, logform.WordsOf(), func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
			}, nil)
		})},
	} {
		t.Run(path.name, func(t *testing.T) {
			for _, gate := range []struct {
				name    string
				enabled bool
			}{{"on", true}, {"off", false}} {
				t.Run(gate.name, func(t *testing.T) {
					logged := capture(t)
					handler := path.serve
					if gate.enabled {
						handler = RecordRequestStart(handler)
					}
					handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/probe", nil))
					got := line(t, logged)
					carries(t, got, "route="+path.route, fmt.Sprintf("status=%d", path.status))
					t.Log(got)
					if hasStart := accesslogtest.Field(got, "request_started_at") != ""; hasStart != gate.enabled {
						t.Errorf("request_started_at present = %t, want %t", hasStart, gate.enabled)
					}
				})
			}
		})
	}
}
