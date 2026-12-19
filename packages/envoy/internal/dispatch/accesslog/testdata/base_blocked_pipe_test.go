package accesslog_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// This file is the negative control of TestABlockedLogPipeDelaysNoRequest, and Go builds nothing
// under testdata: it is copied into a checkout of the base, which writes the access line
// synchronously on the default logger (cmd/dispatch/main.go sets that logger's handler to stderr's
// text handler, accesslog.(*recorder).write calls slog.Info), and run there. It uses only the API
// the base has: slog and accesslog.Handler. It passes when the first of the same 1,000 requests
// is not answered within a second while the log pipe is blocked.
//
// From the workspace root, with LEGION_WORKSPACE the workspace, in a subshell that exits with the
// status of the setup or the test, never of the cleanup:
//
//	( set -o pipefail; d=$(mktemp -d "$TMPDIR/base.XXXXXX") || exit 1; \
//	  git -C "$LEGION_WORKSPACE" archive f13508c74ee08a9483b0a5edc19dabd458ea40e0 | tar -x -C "$d" && \
//	  cp packages/envoy/internal/dispatch/accesslog/testdata/base_blocked_pipe_test.go "$d/packages/envoy/internal/dispatch/accesslog/" && \
//	  (cd "$d/packages/envoy" && go test -count=1 -v -run '^TestABlockedLogPipeStallsTheBaseLogger$' ./internal/dispatch/accesslog/); \
//	  s=$?; rm -rf -- "$d"; exit "$s" )
//
// It passes only when that status is 0 and the output holds `--- PASS:
// TestABlockedLogPipeStallsTheBaseLogger`: a -run that matches no test also exits 0.

// blockedPipe is a log writer whose every Write blocks until it is released, as a full pipe's
// does (an operating-system pipe would take 64 KiB before it blocked).
type blockedPipe struct {
	gate    chan struct{}
	release sync.Once
}

func (p *blockedPipe) Write(line []byte) (int, error) {
	<-p.gate
	return len(line), nil
}

func (p *blockedPipe) open() { p.release.Do(func() { close(p.gate) }) }

func TestABlockedLogPipeStallsTheBaseLogger(t *testing.T) {
	const requests = 1000
	pipe := &blockedPipe{gate: make(chan struct{})}
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(pipe, nil)))
	server := httptest.NewServer(accesslog.Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})))
	t.Cleanup(server.Close)
	first, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		for n := range requests {
			response, err := server.Client().Get(server.URL + "/r")
			if err == nil {
				_ = response.Body.Close()
			}
			if n == 0 {
				first <- err
			}
			if err != nil {
				return
			}
		}
	}()
	// Released before the server closes, which waits for the requests in flight, and waited for
	// before the default logger is put back.
	t.Cleanup(func() {
		pipe.open()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("the requests did not end once the log pipe was released")
		}
	})
	select {
	case err := <-first:
		t.Fatalf("the first request was answered (error %v) with the log pipe blocked, want it stalled on the access line's write", err)
	case <-time.After(time.Second):
	}
}
