package accesslog

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// The causes of a stream's early end that its line names as stream_end (Stream.End). A line of
// one also reads aborted=true, since the stream ends its body by panicking with
// http.ErrAbortHandler.
const (
	// StreamEndDatabase is a fetch that failed: the database's error, a fetch over its
	// statement_timeout, or a row the listing could not resolve.
	StreamEndDatabase = "database"
	// StreamEndTimeout is the stream's bound. The line also names it, whatever cause the stream
	// recorded, where the request's context ended at or after the deadline the stream recorded
	// (Stream.Deadline).
	StreamEndTimeout = "timeout"
	// StreamEndWrite is a write of the answer that failed while the request's context was live.
	StreamEndWrite = "write"
)

type streamFacts struct {
	streamed           bool
	holdStart, holdEnd time.Time
	fetches            int64
	firstByte          time.Time
	rowsAfterFirstByte bool
	end                string
	deadline           time.Time
	cancelled          chan time.Time
	cancelledAt        time.Time
	stopWatch          func() bool
}

// Stream is a streamed answer's hand on its request's line, which StartStream gives the stream.
// The line names what the stream reports after the four timings, so status, elapsed_ms and bytes
// stay one run. Each moment is read on the clock the request is timed on (HandlerOn), as
// elapsed_ms is, and measured from the request's start. stream_hold_start_ms is when the stream
// took its pooled connection (Hold) and stream_hold_ms how long it held it (Release): a reader
// builds each hold's interval from the line's time less elapsed_ms, never from the line's end,
// which a gzip trailer written after the release moves. stream_fetches counts the blocks it
// fetched (Fetched). first_byte_ms is the first flush that carried a body byte to the client, a
// moment the recorder reads itself (FlushError), named only where the stream reported that a fetch
// after that flush returned a row (RowsAfterFirstByte): an answer whose every row was read before
// its first byte, or whose bytes no flush carried before it ended, is judged to its
// last. stream_end is the cause of an early end (End). The zero
// Stream, which a context that carries no line gets, records nothing. Call its methods on the
// handler's goroutine, where the recorder's writes are made: the line reads what they recorded
// when the handler returns.
type Stream struct{ rec *recorder }

// StartStream says that ctx's request answers with a stream, and gives the stream its hand on the
// line: a streamed answer's line names stream_fetches and the fields Stream's methods record, and
// the line of any other answer names none of them. The stream calls it before it writes, writes
// its body through the writer's Write and flushes it through its Flush, whose first flush after a
// body byte is the answer's first byte. A context that carries no line, or one Detached masks,
// gets the zero Stream.
func StartStream(ctx context.Context) Stream {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec != nil {
		rec.stream.streamed = true
	}
	return Stream{rec: rec}
}

// Hold records that the stream took its pooled connection now, the start of its transaction. A
// stream that never takes one names no hold.
func (s Stream) Hold() {
	if s.rec != nil {
		s.rec.stream.holdStart = s.rec.clock.Now()
	}
}

// Release records that the stream gave its connection back now, the end of its transaction. A hold
// not released by the time the line is written is held to that time.
func (s Stream) Release() {
	if s.rec != nil {
		s.rec.stream.holdEnd = s.rec.clock.Now()
	}
}

// Fetched counts one block the stream fetched, whether or not it returned a row.
func (s Stream) Fetched() {
	if s.rec != nil {
		s.rec.stream.fetches++
	}
}

// RowsAfterFirstByte records that a fetch which returned a row ended after the answer's first
// byte: the client had bytes before the stream read the list's last row, so its line names
// first_byte_ms. The stream calls it after each fetch that returns a row; a call before the first
// flush that carried a byte records nothing.
func (s Stream) RowsAfterFirstByte() {
	if s.rec != nil && !s.rec.stream.firstByte.IsZero() {
		s.rec.stream.rowsAfterFirstByte = true
	}
}

// End records why the stream ended before its last byte, StreamEndDatabase, StreamEndTimeout or
// StreamEndWrite, before it panics with http.ErrAbortHandler; a later call replaces the earlier.
// Where the request's context ended at or after the deadline the stream recorded (Deadline), the
// line names StreamEndTimeout whatever the cause, as it does for a stream that panics with no end
// recorded.
func (s Stream) End(cause string) {
	if s.rec != nil {
		s.rec.stream.end = cause
	}
}

// NoteStreamEnd records why an answer's body ended before its last byte (StreamEndDatabase,
// StreamEndTimeout or StreamEndWrite) on ctx's request's line without marking the answer as a
// streamed listing: CompressAnswers calls it when a gzip trailer fails on any route, so the line
// names stream_end beside aborted=true without adding stream_fetches to a non-stream route. On a
// streamed answer, Stream.End and NoteStreamEnd write the same field, and a cancel at or after
// the stream's deadline still names StreamEndTimeout.
func NoteStreamEnd(ctx context.Context, cause string) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.stream.end = cause
	}
}

// NoteCutBody records why the body that w writes ended before its last byte, for a writer that holds no
// context of the request: its client closed it (MarkClosedByClient), which NoteCutBody reports, or a write
// or the encoding failed (StreamEndWrite).
func NoteCutBody(w http.ResponseWriter) (closedByClient bool) {
	if MarkClosedByClient(w) {
		return true
	}
	if rec, part := requestRecorder(w); rec != nil && !part {
		rec.stream.end = StreamEndWrite
	}
	return false
}

// Deadline records the deadline the stream sets for reads and writes on its connection.
// The deadline uses the real clock, and a later call replaces it. net/http cancels the
// request's context if a read or write meets the deadline. The recorder compares the
// time of the cancel with the deadline and logs stream_end=timeout and aborted=true
// if the deadline cuts the stream short. A cancel before the deadline is a client close.
func (s Stream) Deadline(at time.Time) {
	if s.rec == nil {
		return
	}
	stream := &s.rec.stream
	s.rec.mu.Lock()
	stream.deadline = at
	s.rec.mu.Unlock()
	if stream.cancelled == nil {
		cancelled := make(chan time.Time, 1)
		stream.cancelled = cancelled
		stream.stopWatch = context.AfterFunc(s.rec.request, func() { cancelled <- time.Now() })
	}
}

func (rec *recorder) timedOut() bool {
	stream := &rec.stream
	if stream.cancelled == nil || rec.request.Err() == nil {
		return false
	}
	if stream.cancelledAt.IsZero() {
		stream.cancelledAt = <-stream.cancelled
	}
	return !stream.cancelledAt.Before(stream.deadline)
}

func (rec *recorder) streamAttrs(attrs []slog.Attr, end time.Time, aborted bool) []slog.Attr {
	stream := &rec.stream
	if !stream.holdStart.IsZero() {
		released := stream.holdEnd
		if released.IsZero() {
			released = end
		}
		attrs = append(attrs,
			slog.Int64(fieldStreamHoldStartMS, stream.holdStart.Sub(rec.start).Milliseconds()),
			slog.Int64(fieldStreamHoldMS, released.Sub(stream.holdStart).Milliseconds()))
	}
	attrs = append(attrs, slog.Int64(fieldStreamFetches, stream.fetches))
	if stream.rowsAfterFirstByte {
		attrs = append(attrs, slog.Int64(fieldFirstByteMS, stream.firstByte.Sub(rec.start).Milliseconds()))
	}
	cause := stream.end
	if (aborted || cause != "") && rec.timedOut() {
		cause = StreamEndTimeout
	}
	if cause != "" {
		attrs = append(attrs, slog.String(fieldStreamEnd, cause))
	}
	return attrs
}
