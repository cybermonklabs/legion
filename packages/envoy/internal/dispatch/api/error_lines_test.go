package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type errorPipe struct {
	io.Writer
	entered chan struct{}
}

func (p errorPipe) Write(line []byte) (int, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	return p.Writer.Write(line)
}

func TestAFullErrorQueueDelaysNeitherFailuresNorHealthyRequests(t *testing.T) {
	reader, output := io.Pipe()
	entered := make(chan struct{}, 16)
	registry := metrics.New()
	lines := accesslog.NewLines(errorPipe{Writer: output, entered: entered}, registry, 2, 8192)
	requestWriter, errorWriter := lines.Writer(accesslog.RequestLine), lines.Writer(accesslog.ErrorLine)
	logger := slog.New(slog.NewTextHandler(errorWriter, nil))
	logtest.SetDefault(t, slog.NewTextHandler(output, nil))
	t.Cleanup(accesslog.SetOutput(requestWriter))
	t.Cleanup(func() {
		_ = reader.Close()
		_ = output.Close()
		lines.Close(time.Second)
	})
	_, _ = io.WriteString(requestWriter, "held\n")
	testwait.Receive(t, "the pipe writer to block", entered)
	_, _ = io.WriteString(errorWriter, "queued error\n")
	_, _ = io.WriteString(requestWriter, "queued request\n")
	served := &server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/failure", func(w http.ResponseWriter, r *http.Request) {
		served.writeHandlerError(w, r, errors.New("a handler fixture failed"))
	})
	mux.HandleFunc("/panic-before", func(http.ResponseWriter, *http.Request) { panic("before header") })
	mux.HandleFunc("/panic-after", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "partial\n")
		_ = http.NewResponseController(w).Flush()
		panic("after header")
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.Handle("/metrics", registry.Handler())
	logged := accesslog.Handler("/fixture", mux, nil)
	listener := httptest.NewServer(httpanswer.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logged.ServeHTTP(w, r.WithContext(errorlines.WithLogger(r.Context(), logger)))
	}), httpanswer.Options{Logger: logger, Metrics: registry}))
	defer func() {
		_ = reader.Close()
		_ = output.Close()
		listener.Close()
	}()
	client := listener.Client()
	client.Timeout = time.Second
	for _, row := range []struct {
		path    string
		status  int
		aborted bool
	}{{"/failure", 500, false}, {"/panic-before", 500, false}, {"/panic-after", 202, true}, {"/ok", 200, false}} {
		response, err := client.Get(listener.URL + row.path)
		if err != nil {
			t.Fatalf("%s waited for stderr or failed: %v", row.path, err)
		}
		_, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != row.status || (readErr != nil) != row.aborted {
			t.Fatalf("%s status=%d body error=%v, want status %d aborted=%t", row.path, response.StatusCode, readErr, row.status, row.aborted)
		}
	}
	response, err := client.Get(listener.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []string{
		`envoy_dispatch_access_lines_total{kind="error",outcome="dropped"} 3`,
		`envoy_dispatch_access_lines_total{kind="request",outcome="dropped"} 4`,
	} {
		if !strings.Contains(string(text), sample+"\n") {
			t.Errorf("/metrics has no %s:\n%s", sample, text)
		}
	}
	testwait.Until(t, "the metrics request's access line to be counted before reopening output", func() (string, bool) {
		text := string(registry.Text(accesslog.LinesMetric))
		return text, strings.Contains(text, `envoy_dispatch_access_lines_total{kind="request",outcome="dropped"} 5`+"\n")
	})
	scanner := bufio.NewScanner(reader)
	for index, want := range []string{"held", `level=WARN msg="dispatch: access lines dropped" request=5 error=3`, "queued error", "queued request"} {
		if !scanner.Scan() {
			t.Fatalf("output ended before line %d: %v", index, scanner.Err())
		}
		if got := scanner.Text(); !strings.HasSuffix(got, want) {
			t.Fatalf("output line %d=%q, want suffix %q", index, got, want)
		}
	}
}

func TestHandlerErrorUsesTheRequestLoggerWithoutChangingItsText(t *testing.T) {
	direct, queued := &logtest.Buffer{}, &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(direct, nil))
	logger := slog.New(slog.NewTextHandler(queued, nil))
	served := &server{}
	request := httptest.NewRequest(http.MethodGet, "/error", nil)
	request = request.WithContext(errorlines.WithLogger(request.Context(), logger))
	served.writeHandlerError(httptest.NewRecorder(), request, fmt.Errorf("fixture: %w", context.DeadlineExceeded))
	if got := queued.String(); !strings.Contains(got, `level=ERROR msg="dispatch: API handler failed" error.sentinel="context deadline exceeded" error.types=`) {
		t.Errorf("the request logger lost the existing ERROR text: %s", got)
	}
	if got := direct.String(); got != "" {
		t.Errorf("the request still wrote directly: %s", got)
	}
}
