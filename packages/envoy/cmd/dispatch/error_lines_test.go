package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheProductionBoundaryQueuesItsPanicLineOnTheAccessWriter(t *testing.T) {
	reader, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = output
	state := &startupState{met: metrics.New()}
	restore := state.startAccessLines()
	os.Stderr = previous
	t.Cleanup(func() {
		_ = reader.Close()
		_ = output.Close()
		restore()
	})
	read := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(reader)
		if scanner.Scan() {
			read <- scanner.Text()
		}
	}()
	handler := state.httpServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("production writer fixture") }), nil).Handler
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if recorder.Code != 500 {
		t.Fatalf("status=%d, want 500", recorder.Code)
	}
	testwait.Until(t, "the production panic to be counted by the ERROR writer", func() (string, bool) {
		text := string(state.met.Text(accesslog.LinesMetric))
		return text, strings.Contains(text, `envoy_dispatch_access_lines_total{kind="error",outcome="written"} 1`+"\n")
	})
	line := testwait.Receive(t, "the production ERROR line", read)
	if !strings.Contains(line, `level=ERROR msg="dispatch: a handler panicked" method=GET route=unmatched panic="production writer fixture" stack=`) {
		t.Fatalf("the production ERROR writer has no unchanged panic line: %s", line)
	}
	state.accessLines.Close(time.Second)
}
