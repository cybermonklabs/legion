//go:build testhooks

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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheProductionServerQueuesItsPanicLinesOnTheAccessWriter(t *testing.T) {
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
	read := make(chan string, 2)
	go func() {
		scanner := bufio.NewScanner(reader)
		for range cap(read) {
			if !scanner.Scan() {
				return
			}
			read <- scanner.Text()
		}
	}()
	t.Cleanup(pmdoc.PanicOnTextForTest("broken text"))
	handler := state.httpServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		_, err := pmdoc.Parse("broken text")
		panic(err)
	}), nil).Handler
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if recorder.Code != 500 {
		t.Fatalf("status=%d, want 500", recorder.Code)
	}
	testwait.Until(t, "the production panics to be counted by the ERROR writer", func() (string, bool) {
		text := string(state.met.Text(accesslog.LinesMetric))
		return text, strings.Contains(text, `envoy_dispatch_access_lines_total{kind="error",outcome="written"} 2`+"\n")
	})
	for _, want := range []string{
		`level=ERROR msg="pmdoc: reading markdown panicked" panic="a test panics on the text broken text" stack=`,
		`level=ERROR msg="dispatch: a handler panicked" method=GET route=unmatched panic="panic: reading markdown: a test panics on the text broken text" stack=`,
	} {
		if line := testwait.Receive(t, "a production ERROR line", read); !strings.Contains(line, want) {
			t.Fatalf("the production ERROR writer wrote %s, want the unchanged line %s", line, want)
		}
	}
	state.accessLines.Close(time.Second)
}
