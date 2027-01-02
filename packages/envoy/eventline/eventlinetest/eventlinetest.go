// Package eventlinetest installs an eventline Log for a test and reads back the lines it writes.
// It is apart from eventline so that eventline's own files import no testing, and outside
// internal so that the daemon's tests use it too.
package eventlinetest

import (
	"bytes"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
)

// Lines is what a Log that Install installed has written: one JSON object a line.
type Lines struct {
	log   *eventline.Log
	ended atomic.Bool
	mu    sync.Mutex
	buf   bytes.Buffer
}

// Write takes what the Log writes, which is one whole line at each call.
func (l *Lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// Bytes is a copy of everything written so far, every line written before the call among it: the
// Log's writer has written its queue up to the call first, or up to its end where the Log has ended
// (Install).
func (l *Lines) Bytes() []byte {
	if !l.ended.Load() {
		l.log.Flush()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.buf.Bytes())
}

// Entries is each line written so far, decoded, its numbers as float64; t fails on a line that is
// not one JSON object ended by its newline.
func (l *Lines) Entries(t testing.TB) []map[string]any {
	t.Helper()
	var entries []map[string]any
	rest := l.Bytes()
	for len(rest) > 0 {
		line, after, found := bytes.Cut(rest, []byte("\n"))
		if !found {
			t.Fatalf("the Log wrote %q with no newline after it", line)
		}
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("the Log wrote %q, which is not one JSON object: %v", line, err)
		}
		entries = append(entries, entry)
		rest = after
	}
	return entries
}

// APIError is what one JetStream API error line (envoy.jetstream_api_error) names: the API
// family of the request, the function that handled the answer, and the answer's error code.
type APIError struct {
	Family, Caller string
	Code           int
}

// APIErrors is each JetStream API error line the Log has written so far, in the order it wrote
// them; t fails on such a line without a family, a caller or a code.
func (l *Lines) APIErrors(t testing.TB) []APIError {
	t.Helper()
	var lines []APIError
	for _, entry := range l.Entries(t) {
		if entry["event"] != "envoy.jetstream_api_error" {
			continue
		}
		family, hasFamily := entry["family"].(string)
		caller, hasCaller := entry["caller"].(string)
		code, hasCode := entry["code"].(float64)
		if !hasFamily || !hasCaller || !hasCode {
			t.Fatalf("the Log wrote the API error line %v, want a family, a caller and a code", entry)
		}
		lines = append(lines, APIError{Family: family, Caller: caller, Code: int(code)})
	}
	return lines
}

// Install installs, for t, a Log of program and replica that marks every markEvery, as Start
// would, its first mark included, and answers the lines it writes. When t ends the Log has ended,
// its mark loop stopped and its queue written, and the Log installed before it is the process's
// again. A Log is the process's, so t runs apart from every other test of its binary that writes
// lines.
func Install(t testing.TB, program eventline.Program, replica string, markEvery time.Duration) *Lines {
	t.Helper()
	lines := &Lines{}
	log, restore := eventline.InstallForTest(program, replica, lines, eventline.MarkEvery(markEvery))
	lines.log = log
	t.Cleanup(func() {
		restore()
		lines.ended.Store(true)
	})
	return lines
}
