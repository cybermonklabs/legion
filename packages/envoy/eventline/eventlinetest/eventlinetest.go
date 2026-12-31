// Package eventlinetest installs an eventline Log for a test and reads back the lines it writes.
// It is apart from eventline so that eventline's own files import no testing, and outside
// internal so that the daemon's tests use it too.
package eventlinetest

import (
	"bytes"
	"encoding/json"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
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

// SessionEnds is how many end lines (envoy.session_end) of sessionID the Log has written, by how
// each says the session ended.
func (l *Lines) SessionEnds(t testing.TB, sessionID string) map[eventline.SessionEndHow]int {
	t.Helper()
	ends := map[eventline.SessionEndHow]int{}
	for _, entry := range l.Entries(t) {
		if entry["event"] == "envoy.session_end" && entry["session"] == sessionID {
			how, _ := entry["how"].(string)
			ends[eventline.SessionEndHow(how)]++
		}
	}
	return ends
}

// RequireSessionEnds fails t, and lets it go on, unless the Log has written exactly want of
// sessionID's end lines (SessionEnds), a nil want being none, once what has happened.
func (l *Lines) RequireSessionEnds(t testing.TB, sessionID, what string, want map[eventline.SessionEndHow]int) {
	t.Helper()
	if got := l.SessionEnds(t, sessionID); !maps.Equal(got, want) {
		t.Errorf("%s: the end lines of %s are %v, want %v", what, sessionID, got, want)
	}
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
func Install(t testing.TB, program eventline.Program, replica string, markEvery time.Duration, opts ...eventline.Option) *Lines {
	t.Helper()
	lines := &Lines{}
	opts = append([]eventline.Option{eventline.MarkEvery(markEvery)}, opts...)
	log, restore := eventline.InstallForTest(program, replica, lines, opts...)
	lines.log = log
	t.Cleanup(func() {
		restore()
		lines.ended.Store(true)
	})
	return lines
}
