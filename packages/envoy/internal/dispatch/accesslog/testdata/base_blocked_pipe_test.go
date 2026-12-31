package accesslog_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
)

// This control is copied into the synchronous base's accesslog package.
// It stays outside the current package because the asynchronous writer must not stall.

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
	}), nil))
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
