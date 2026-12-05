package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// This sink implements ResponseWriter without wrapping an HTTP response writer.
// ServeHTTP reads the upstream response through a real TLS transport.
type ghRelayCopySink struct {
	header     http.Header
	body       bytes.Buffer
	short      bool
	writeErr   error
	flushErrAt int
	flushes    int
}

func (w *ghRelayCopySink) Header() http.Header { return w.header }
func (w *ghRelayCopySink) WriteHeader(int)     {}

func (w *ghRelayCopySink) Write(data []byte) (int, error) {
	if w.short {
		data = data[:len(data)-1]
	}
	n, _ := w.body.Write(data)
	return n, w.writeErr
}

func (w *ghRelayCopySink) FlushError() error {
	w.flushes++
	if w.flushes == w.flushErrAt {
		return io.ErrClosedPipe
	}
	return nil
}

func TestTheRelayHandlesResponseCopyFailures(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("<script>\x00\xff&opaque\r\n", 4096)
	for _, row := range []struct {
		name             string
		unknown, event   bool
		truncated, short bool
		writeErr         error
		flushErrAt       int
		abort            bool
	}{
		{name: "complete known length"},
		{name: "complete unknown length with trailers", unknown: true},
		{name: "complete event stream with known length", event: true},
		{name: "truncated upstream body", truncated: true, abort: true},
		{name: "short downstream write", short: true, abort: true},
		{name: "downstream write returns bytes and error", writeErr: io.ErrClosedPipe, abort: true},
		{name: "completed known-length flush error", flushErrAt: 1, abort: true},
		{name: "initial flush error", unknown: true, flushErrAt: 1, abort: true},
		{name: "chunk flush error", unknown: true, flushErrAt: 2, abort: true},
		{name: "event stream flush error", event: true, flushErrAt: 2, abort: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			upstream, roots := ghRelayUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", ghRelayETag)
				w.Header().Set("Content-Type", "application/octet-stream")
				if row.event {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if row.unknown {
					w.Header().Set("Trailer", "X-Fixture-Trailer")
					w.(http.Flusher).Flush()
				} else {
					length := len(body)
					if row.truncated {
						length++
					}
					w.Header().Set("Content-Length", strconv.Itoa(length))
				}
				_, _ = io.WriteString(w, body)
				if row.unknown {
					w.Header().Set("X-Fixture-Trailer", "complete")
				}
			})
			relays, _ := ghRelayPeer(t, roots)
			child := relays.children[0]
			child.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			}
			cache := ghCacheBoundary(t)
			relays.cache = cache
			request := ghCacheBoundaryRequest(t, "/copy-body").WithContext(testwait.Context(t))
			sink := &ghRelayCopySink{header: make(http.Header), short: row.short,
				writeErr: row.writeErr, flushErrAt: row.flushErrAt}
			var failure any
			func() {
				defer func() { failure = recover() }()
				child.ServeHTTP(sink, request)
			}()
			if row.abort {
				if failure != http.ErrAbortHandler {
					t.Fatalf("copy failure returned %v, want ErrAbortHandler", failure)
				}
			} else {
				if failure != nil || sink.body.String() != body {
					t.Fatalf("complete copy changed the body: bytes=%d, panic=%v", sink.body.Len(), failure)
				}
				if row.unknown && sink.header.Get("X-Fixture-Trailer") != "complete" {
					t.Error("complete copy lost the upstream trailer")
				}
				if (row.unknown || row.event) && sink.flushes < 2 {
					t.Errorf("stream received %d flushes, want an initial flush and chunk flushes", sink.flushes)
				}
			}
			if row.truncated && sink.body.String() != body {
				t.Error("read error discarded the upstream's final bytes")
			}
			if (row.unknown || row.event) && row.flushErrAt == 1 && sink.body.Len() != 0 {
				t.Error("initial flush failure did not stop the body copy")
			}
			cached := cache.request(request, relays.call.cacheError)
			if (cached.entry != nil) == row.abort {
				t.Fatalf("stored answer=%t after aborted copy=%t", cached.entry != nil, row.abort)
			}
			if cached.entry != nil && (string(cached.entry.body) != body ||
				(row.unknown && cached.entry.answer.Trailer.Get("X-Fixture-Trailer") != "complete")) {
				t.Error("stored answer changed the body or EOF trailer")
			}
			if errors := relays.call.gh.CacheErrors; errors != 0 {
				t.Errorf("unexpected cache errors: %d", errors)
			}
		})
	}
}
