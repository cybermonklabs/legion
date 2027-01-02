package accesslog

import (
	"bufio"
	"io"
	"net"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (rec *recorder) WriteHeader(status int) {
	first := rec.status == 0 && (status >= http.StatusOK || status == http.StatusSwitchingProtocols)
	if first {
		rec.startResponse(status)
	}
	rec.ResponseWriter.WriteHeader(status)
	if first && rec.observer != nil {
		if status == http.StatusSwitchingProtocols {
			rec.observeNow()
		}
		rec.sent()
	}
}

func (rec *recorder) startResponse(status int) {
	rec.status = status
	ProbeAnswer(status)
	if !rec.timing.RefusedWait() {
		rec.timing.Unbound()
	}
	if rec.observer != nil {
		rec.streaming = streams(status, rec.Header())
	}
	if !rec.browserTiming || rec.closedByClient.Load() || rec.request.Err() != nil {
		return
	}
	if status != http.StatusNotModified && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		return
	}
	rec.mu.Lock()
	person := rec.caller.kind == KindUser
	rec.mu.Unlock()
	if !person {
		return
	}
	header := rec.Header()
	if len(header.Values(contracts.IdempotencyReplayedHeader)) > 0 {
		return
	}
	rec.browserTimingID = uuid.NewString()
	header.Set(contracts.DispatchTimingIDHeader, rec.browserTimingID)
}

// Write passes body on to the server's writer and counts what it took. A write puts its bytes in
// the server's buffer, where they wait for a flush, so on a streamed answer it marks no first byte
// (FlushError does).
func (rec *recorder) Write(body []byte) (int, error) {
	if rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	rec.sending()
	written, err := rec.ResponseWriter.Write(body)
	rec.written += int64(written)
	rec.sent()
	if err != nil {
		rec.browserTimingID = ""
	}
	return written, err
}

// ReadFrom keeps the server's own copy (sendfile, and its buffer reuse) for a handler that
// streams a body with io.Copy, such as an artifact download.
func (rec *recorder) ReadFrom(body io.Reader) (int64, error) {
	from, ok := rec.ResponseWriter.(io.ReaderFrom)
	var written int64
	var err error
	if !ok || (rec.browserTiming && rec.status == 0) {
		written, err = io.Copy(writerOnly{rec}, body)
	} else {
		if rec.status == 0 {
			rec.startResponse(http.StatusOK)
		}
		source := body
		if rec.observer != nil && rec.streaming && !rec.observed {
			rec.source = sourceRead{rec: rec, body: body}
			source = &rec.source
		}
		written, err = from.ReadFrom(source)
		rec.written += written
		rec.sent()
	}
	if err != nil {
		rec.browserTimingID = ""
	}
	return written, err
}

type writerOnly struct{ io.Writer }

// FlushError flushes the underlying response writer and returns its error, so
// http.ResponseController.Flush sees failures through this layer. A flush before any write sends
// the implicit 200's headers where the writer beneath can flush, so there it starts the response
// as that write would; through one that cannot, it sends nothing, and the status the handler
// writes after it is still the answer's. It notes that the answer has been flushed, which
// serveLogged's last flush reads. On a streamed answer (StartStream) the first flush that
// succeeds after a body byte was written is the answer's first byte, read on the request's clock:
// the client has the byte from then on, and not from the write that buffered it. A HEAD answer,
// whose body net/http drops, has no first byte.
func (rec *recorder) FlushError() error {
	if !flushes(rec.ResponseWriter) {
		return http.ErrNotSupported
	}
	if rec.status == 0 {
		rec.startResponse(http.StatusOK)
	}
	rec.flushed = true
	rec.sending()
	err := http.NewResponseController(rec.ResponseWriter).Flush()
	if err == nil && rec.written > 0 && rec.stream.streamed && !rec.head && rec.stream.firstByte.IsZero() {
		rec.stream.firstByte = rec.clock.Now()
	}
	rec.sent()
	if err != nil {
		rec.browserTimingID = ""
	}
	return err
}

func (rec *recorder) Flush() {
	_ = rec.FlushError()
}

func flushes(w http.ResponseWriter) bool {
	for {
		switch layer := w.(type) {
		case interface{ FlushError() error }, http.Flusher:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return false
		}
	}
}

// Hijack serves the websocket upgrade, which writes its own answer on the connection it takes.
// The line records the upgrade as the 101 it is; the frames that follow are not its bytes, and
// the request is timed to the upgrade (Observer).
func (rec *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := rec.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buffered, err := hijacker.Hijack()
	if err == nil {
		rec.hijacked = true
		rec.timing.Unbound()
		if rec.status == 0 {
			rec.status = http.StatusSwitchingProtocols
		}
	}
	if err == nil && rec.observer != nil {
		rec.streaming = true
		rec.observeNow()
	}
	return conn, buffered, err
}

func (rec *recorder) sending() {
	if rec.observer != nil && rec.streaming {
		rec.observeNow()
	}
}

func (rec *recorder) sent() {
	if rec.observer == nil || (rec.observed && rec.priorities.api == 0) {
		return
	}
	now := rec.clock.Now()
	if !rec.observed {
		rec.lastWrite = now
	}
	if rec.priorities.api != 0 {
		rec.prioritiesLastWrite = now
	}
}

func (rec *recorder) observeNow() {
	if rec.observed {
		return
	}
	rec.observed = true
	status := rec.status
	if EndedByReadDeadline(rec.request) {
		status = http.StatusServiceUnavailable
	}
	rec.observer.observe(rec.method, rec.observedRoute(), status, rec.clock.Now().Sub(rec.start))
}

type sourceRead struct {
	rec  *recorder
	body io.Reader
}

func (s *sourceRead) Read(p []byte) (int, error) {
	n, err := s.body.Read(p)
	if n > 0 {
		s.rec.observeNow()
	}
	return n, err
}

// Unwrap gives http.ResponseController the server's own writer, so a handler that moves its
// connection's deadlines reaches it through this wrapper.
func (rec *recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }
