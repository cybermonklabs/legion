//go:build linux && e2e

package claudebridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

// servedLoadSink is a bridge's journal store, timed: each Append and Replace it passes on is one
// transaction of the store, and its time is the store's commit time for that batch.
type servedLoadSink struct {
	store  *ompsessions.JournalStore
	copyID int
	calls  atomic.Int64
	out    *servedLoadOut
}

func (s *servedLoadSink) timed(op string, size int, call func() error) error {
	start := time.Now()
	err := call()
	s.calls.Add(1)
	s.out.write(map[string]any{
		"event": "commit", "copy": s.copyID, "op": op, "bytes": size,
		"ms": float64(time.Since(start).Microseconds()) / 1000, "at_ms": start.UnixMilli(), "error": errText(err),
	})
	return err
}

func (s *servedLoadSink) Append(ctx context.Context, batch []byte) error {
	return s.timed("append", len(batch), func() error { return s.store.Append(ctx, batch) })
}

func (s *servedLoadSink) Load(ctx context.Context) ([]byte, error) {
	return s.store.Load(ctx)
}

func (s *servedLoadSink) Replace(ctx context.Context, lines []byte) error {
	return s.timed("replace", len(lines), func() error { return s.store.Replace(ctx, lines) })
}

type servedLoadOut struct {
	mu  sync.Mutex
	enc *json.Encoder
	buf *bufio.Writer
}

func (o *servedLoadOut) write(fields map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.enc.Encode(fields)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// servedLoadStep is one Append call of the template turn: the records a bridge appended together
// (one `at`), and when after the turn's handover.
type servedLoadStep struct {
	after   time.Duration
	records []JournalRecord
}

// servedLoadTemplate reads one turn of a real session's journal and groups its records into the
// Append calls that made them: the journal stamps each record of one call with that call's time.
func servedLoadTemplate(t *testing.T, path string) []servedLoadStep {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var steps []servedLoadStep
	var first, last time.Time
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var r JournalRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("the template %s: %v", path, err)
		}
		if first.IsZero() {
			first = r.At
		}
		if len(steps) == 0 || !r.At.Equal(last) {
			steps = append(steps, servedLoadStep{after: r.At.Sub(first)})
		}
		last = r.At
		r.Seq, r.At = 0, time.Time{}
		steps[len(steps)-1].records = append(steps[len(steps)-1].records, r)
	}
	return steps
}

// servedLoadIDs is the identities of one copy's turn, in place of the template's.
type servedLoadIDs struct {
	id, uuid, row, message, capture string
	request                         uint64
}

func servedLoadTurnIDs(copyID, turn int) servedLoadIDs {
	id := fmt.Sprintf("%08x-%04x-4000-8000-%012x", copyID, turn&0xffff, rand.Uint64()&0xffffffffffff)
	last := "f"
	if id[35] == 'f' {
		last = "e"
	}
	return servedLoadIDs{
		id:      id,
		uuid:    id[:35] + last,
		row:     fmt.Sprintf("%08x-%04x-4000-9000-%012x", copyID, turn&0xffff, rand.Uint64()&0xffffffffffff),
		message: fmt.Sprintf("msg_load_%d_%d", copyID, turn),
		capture: fmt.Sprintf("%032x", copyID),
		request: uint64(2*turn + 1),
	}
}

// substitute gives the template's records the turn's identities, in every field and line that
// names them, so each turn is an attempt of its own, as a person's next Send is.
func (ids servedLoadIDs) substitute(records []JournalRecord, from servedLoadIDs) []JournalRecord {
	swap := func(s string) string {
		switch s {
		case from.id:
			return ids.id
		case from.uuid:
			return ids.uuid
		case from.row:
			return ids.row
		case from.message:
			return ids.message
		case from.capture:
			return ids.capture
		}
		return s
	}
	out := make([]JournalRecord, len(records))
	for i, r := range records {
		r.ID, r.UUID, r.LegacyUUID, r.DispatchMessageID = swap(r.ID), swap(r.UUID), swap(r.LegacyUUID), swap(r.DispatchMessageID)
		r.Row, r.RowUUID, r.MessageID, r.CaptureID = swap(r.Row), swap(r.RowUUID), swap(r.MessageID), swap(r.CaptureID)
		r.Handovers = []JournalAttempt{}
		for _, a := range records[i].Handovers {
			r.Handovers = append(r.Handovers, JournalAttempt{ID: swap(a.ID), UUID: swap(a.UUID)})
		}
		if len(r.Handovers) == 0 {
			r.Handovers = nil
		}
		if r.Line != nil {
			line := bytes.ReplaceAll(r.Line, []byte(from.id), []byte(ids.id))
			r.Line = bytes.ReplaceAll(line, []byte(from.uuid), []byte(ids.uuid))
		}
		if r.Kind == JournalResponse {
			r.Request = ids.request
		}
		out[i] = r
	}
	return out
}

// templateIDs are the identities the template's turn carries, read from its handover and its
// observed row.
func templateIDs(steps []servedLoadStep) servedLoadIDs {
	var ids servedLoadIDs
	for _, step := range steps {
		for _, r := range step.records {
			switch r.Kind {
			case JournalHandover:
				ids.id, ids.uuid, ids.message, ids.capture = r.ID, r.UUID, r.DispatchMessageID, r.CaptureID
			case JournalObservedRow:
				if ids.row == "" {
					ids.row = r.Row
				}
			case JournalResponse:
				if r.MessageID != "" {
					ids.message = r.MessageID
				}
			}
		}
	}
	return ids
}

func envInt(t *testing.T, name string) int {
	n, err := strconv.Atoi(os.Getenv(name))
	if err != nil || n < 0 {
		t.Fatalf("%s is %q, not a count", name, os.Getenv(name))
	}
	return n
}

// TestServedRowsLoad runs SERVED_ROWS_LOAD_COPIES copies of the bridge's journal, each over its
// own journal store (one connection to the store, as a bridge holds) and its own local file in
// SERVED_ROWS_LOAD_DIR. Each copy plays the template turn SERVED_ROWS_LOAD_TURNS times, one turn
// every SERVED_ROWS_LOAD_PERIOD_MS, its Append calls at the template's times, its journal's own
// rewrites dropping each settled attempt. Each commit and each turn goes to SERVED_ROWS_LOAD_OUT.
// Run by hand, it skips.
func TestServedRowsLoad(t *testing.T) {
	outPath := os.Getenv("SERVED_ROWS_LOAD_OUT")
	if outPath == "" {
		t.Skip("runs only as the served rows' Load harness")
	}
	copies, first := envInt(t, "SERVED_ROWS_LOAD_COPIES"), envInt(t, "SERVED_ROWS_LOAD_FIRST")
	turns, period := envInt(t, "SERVED_ROWS_LOAD_TURNS"), time.Duration(envInt(t, "SERVED_ROWS_LOAD_PERIOD_MS"))*time.Millisecond
	dir := os.Getenv("SERVED_ROWS_LOAD_DIR")
	steps := servedLoadTemplate(t, os.Getenv("SERVED_ROWS_LOAD_TEMPLATE"))
	from := templateIDs(steps)
	file, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	buf := bufio.NewWriterSize(file, 1<<20)
	out := &servedLoadOut{enc: json.NewEncoder(buf), buf: buf}
	defer func() {
		out.mu.Lock()
		_ = buf.Flush()
		_ = file.Close()
		out.mu.Unlock()
	}()
	env := os.Environ()
	ctx := t.Context()
	// Oh My Pi's tables exist before any bridge writes, as the launcher's keeper makes them first:
	// PostgreSQL refuses CREATE TABLE IF NOT EXISTS racing on one name from several connections.
	prepare, err := ompsessions.OpenJournalStore(env, filepath.Join(dir, "prepare.jsonl"))
	if err != nil || prepare == nil {
		t.Fatalf("open the store: %v (store %v)", err, prepare != nil)
	}
	if _, err := prepare.Load(ctx); err != nil {
		t.Fatalf("make Oh My Pi's tables: %v", err)
	}
	var wg sync.WaitGroup
	for i := range copies {
		wg.Add(1)
		go func(copyID int) {
			defer wg.Done()
			path := filepath.Join(dir, fmt.Sprintf("copy-%05d.jsonl", copyID))
			store, err := ompsessions.OpenJournalStore(env, path)
			if err != nil || store == nil {
				out.write(map[string]any{"event": "copy_failed", "copy": copyID, "error": fmt.Sprint("open the store: ", err, store == nil)})
				return
			}
			sink := &servedLoadSink{store: store, copyID: copyID, out: out}
			opened := time.Now()
			j, err := OpenJournal(ctx, JournalOptions{Path: path, Sink: sink, Holds: func(JournalAttempt) (bool, error) { return false, nil }})
			if err != nil {
				out.write(map[string]any{"event": "copy_failed", "copy": copyID, "error": "open the journal: " + err.Error()})
				return
			}
			defer j.Close()
			out.write(map[string]any{"event": "copy_open", "copy": copyID, "ms": time.Since(opened).Milliseconds()})
			capture := servedLoadTurnIDs(copyID, 0).capture
			if err := j.Append(JournalRecord{Kind: JournalCaptureStart, CaptureID: capture}); err != nil {
				out.write(map[string]any{"event": "copy_failed", "copy": copyID, "error": "capture_start: " + err.Error()})
				return
			}
			// Copies start spread over one period, as sessions do not turn in step.
			time.Sleep(time.Duration(rand.Int64N(int64(period))))
			for turn := range turns {
				ids := servedLoadTurnIDs(copyID, turn)
				begin, before := time.Now(), sink.calls.Load()
				failed := 0
				for _, step := range steps {
					if wait := time.Until(begin.Add(step.after)); wait > 0 {
						time.Sleep(wait)
					}
					if err := j.Append(ids.substitute(step.records, from)...); err != nil {
						failed++
						out.write(map[string]any{"event": "append_failed", "copy": copyID, "turn": turn, "error": err.Error()})
					}
				}
				out.write(map[string]any{
					"event": "turn", "copy": copyID, "turn": turn, "commits": sink.calls.Load() - before,
					"appends_failed": failed, "ms": time.Since(begin).Milliseconds(),
				})
				if wait := time.Until(begin.Add(period)); wait > 0 {
					time.Sleep(wait)
				}
			}
		}(first + i)
	}
	wg.Wait()
}
