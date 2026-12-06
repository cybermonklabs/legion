package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	standardlog "log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/klog/v2"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// These are regression tests of the real output gate, pipe and PostgreSQL queue. The daemon
// scene below also runs the real daemon/store/API with a runtime launch stand-in. Neither is
// c-daemon-output's shipped-process/actual-issue-launcher proof; that scene belongs to the e2e rig.
type daemonOutputRun struct {
	gate   *privacy.OutputGate
	store  *store.HeldOutputStore
	input  *os.File
	output testlog.Buffer
	held   atomic.Bool
	done   chan struct{}
	err    error
}

func newDaemonOutputRun(t *testing.T, dsn string, options privacy.OutputOptions) *daemonOutputRun {
	t.Helper()
	r := &daemonOutputRun{done: make(chan struct{})}
	var err error
	if !options.Disabled {
		r.store, err = store.OpenHeldOutput(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.store.Close)
		options.Store = r.store
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.input = writer
	options.Output = &r.output
	options.Project = "OUTP"
	options.RetryMin = time.Millisecond
	options.RetryMax = 10 * time.Millisecond
	if options.StopAfter == 0 {
		options.StopAfter = privacy.StopFlushAfter
	}
	control := options.Hold
	options.Hold = func(held bool) {
		r.held.Store(held)
		if control != nil {
			control(held)
		}
	}
	r.gate = privacy.NewOutputGate(options)
	go func() { r.err = r.gate.Copy(reader); close(r.done) }()
	t.Cleanup(func() {
		r.gate.Stop()
		_ = writer.Close()
		_ = reader.Close()
		testwait.Receive(t, "the output reader's cleanup", r.done)
	})
	return r
}

func (r *daemonOutputRun) write(t *testing.T, line []byte) {
	t.Helper()
	if _, err := r.input.Write(line); err != nil {
		t.Fatal(err)
	}
}
func (r *daemonOutputRun) finish(t *testing.T, childExited bool) {
	t.Helper()
	if childExited {
		r.gate.Stop()
	}
	if err := r.input.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "every byte of the child's pipe is written or kept", r.done)
	if r.err != nil {
		t.Fatalf("output copy: %v", r.err)
	}
}
func outputRead(state dispatch.PrivacyState) privacy.Read {
	return privacy.Read{At: time.Now(), Privacy: dispatch.Privacy{Project: "OUTP", State: state}}
}
func outputContent(sequence int, text string) []byte {
	line, err := json.Marshal(map[string]any{
		"time": "2026-12-01T00:00:00Z", "level": "INFO", "msg": "output test work",
		"project": "OUTP", "issue": "OUTP-1", "sequence": sequence, "text": text,
	})
	if err != nil {
		panic(err)
	}
	return append(line, '\n')
}
func outputIdentifiers() []byte {
	return []byte("{\"time\":\"2026-12-01T00:00:00Z\",\"level\":\"INFO\",\"msg\":\"output barrier\",\"project\":\"OUTP\",\"sequence\":999999}\n")
}
func outputStats(t *testing.T, held *store.HeldOutputStore, count, size int64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("held output contains %d lines and %d bytes", count, size), func() bool {
		n, b, err := held.Stats(testwait.Context(t))
		return err == nil && n == count && b == size
	})
}
func outputWorkGate(t *testing.T) *privacy.Gate {
	t.Helper()
	public := privacyFixture(t, "public")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { public.serve(w) }))
	t.Cleanup(server.Close)
	work := privacy.New(public.project(t), dispatch.New(server.URL, server.Client().Transport), privacy.Options{})
	if read := work.Fresh(testwait.Context(t)); read.Err != nil {
		t.Fatal(read.Err)
	}
	return work
}

func outputRows(t *testing.T, dsn string) [][]byte {
	t.Helper()
	st, err := store.Open(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.Pool().Query(testwait.Context(t), `select line from held_output_lines order by seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines [][]byte
	for rows.Next() {
		var line []byte
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}
func requireOutputBytes(t *testing.T, got string, want []byte) {
	t.Helper()
	if !bytes.Equal([]byte(got), want) {
		t.Fatalf("output bytes differ: got %d bytes %q; want %d bytes %q", len(got), got, len(want), want)
	}
}
func requireOutputRows(t *testing.T, dsn string, want [][]byte) {
	t.Helper()
	got := outputRows(t, dsn)
	if len(got) != len(want) {
		t.Fatalf("held rows = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("held row %d = %q, want %q", i, got[i], want[i])
		}
	}
}
func requireOutputOnlyIdentifiers(t *testing.T, output string) []map[string]json.RawMessage {
	t.Helper()
	var records []map[string]json.RawMessage
	for line := range strings.Lines(output) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("non-JSON public output %q: %v", line, err)
		}
		for key := range fields {
			if key != "time" && key != "level" && key != "msg" && !privacy.IdentifierKeys[key] {
				t.Errorf("content key %q in public output %s", key, line)
			}
		}
		records = append(records, fields)
	}
	return records
}

// A real kernel pipe, not bytes.Reader, is important here: once the queue is full the producer
// must still be in Write. The payload exceeds both the pipe and the gate's bounded lookahead.
func fillDaemonOutputPipe(t *testing.T, r *daemonOutputRun) ([][]byte, <-chan error) {
	t.Helper()
	lines := make([][]byte, 300)
	for i := range lines {
		lines[i] = outputContent(i, "pipe-full-sentinel-"+strings.Repeat("x", 8192))
	}
	done := make(chan error, 1)
	go func() {
		for _, line := range lines {
			if _, err := r.input.Write(line); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	testwait.Eventually(t, "the full queue holds new work while the producer writes to its pipe", func() bool {
		return r.held.Load() && strings.Contains(r.output.String(), "held output store is full")
	})
	select {
	case err := <-done:
		t.Fatalf("the bounded queue consumed the whole pipe before a read or stop: %v", err)
	default:
	}
	if strings.Contains(r.output.String(), "pipe-full-sentinel") {
		t.Fatal("a bound wrote content before a deciding read")
	}
	return lines, done
}

func TestTheDaemonsOutputFollowsTheStateItReadLast(t *testing.T) {
	t.Parallel()
	t.Run("lastReadPublic", func(t *testing.T) {
		t.Parallel()
		r := newDaemonOutputRun(t, testpg.Clone(t, "legion_output_public"), privacy.OutputOptions{})
		public := outputRead(dispatch.PrivacyPublic)
		public.At = time.Now().Add(-time.Hour)
		r.gate.Observe(public)
		first := outputContent(1, "public-sentinel")
		r.write(t, first)
		testwait.Eventually(t, "the public line before another read", func() bool { return r.output.String() == string(first) })
		r.gate.Observe(privacy.Read{At: time.Now(), Err: errors.New("Dispatch's reply was lost")})
		// Output does not share the launch gate's 15-second freshness rule.
		second := []byte("raw-public-sentinel\x00\r\nfinal-without-newline\x00")
		r.write(t, second)
		r.finish(t, true)
		requireOutputBytes(t, r.output.String(), append(first, second...))
		outputStats(t, r.store, 0, 0)
	})
	t.Run("lastReadClosingOrPrivate", func(t *testing.T) {
		t.Parallel()
		for _, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
			t.Run(string(state), func(t *testing.T) {
				t.Parallel()
				r := newDaemonOutputRun(t, testpg.Clone(t, "legion_output_private"), privacy.OutputOptions{})
				r.gate.Observe(outputRead(state))
				first, second := outputContent(1, "held-private-sentinel"), []byte("raw-private-sentinel\x00\n")
				r.write(t, append(append([]byte{}, first...), second...))
				outputStats(t, r.store, 2, int64(len(first)+len(second)))
				if r.output.Len() != 0 {
					t.Fatalf("a private line was decided before another read: %s", r.output.String())
				}
				r.gate.Observe(privacy.Read{At: time.Now(), Err: errors.New("still unavailable")})
				r.write(t, outputIdentifiers())
				testwait.Eventually(t, "identifiers pass despite the failed read", func() bool { return strings.Contains(r.output.String(), "output barrier") })
				if strings.Contains(r.output.String(), "sentinel") {
					t.Fatal("a failed read decided held content")
				}
				r.gate.Observe(outputRead(state))
				outputStats(t, r.store, 0, 0)
				records := requireOutputOnlyIdentifiers(t, r.output.String())
				if len(records) != 3 || string(records[1]["sequence"]) != "1" || string(records[2]["length"]) != fmt.Sprint(len(second)) {
					t.Fatalf("private replay lost identifiers, order or raw length: %s", r.output.String())
				}
				third := outputContent(3, "return-public-sentinel")
				r.write(t, third)
				outputStats(t, r.store, 1, int64(len(third)))
				r.gate.Observe(outputRead(dispatch.PrivacyPublic))
				r.finish(t, false)
				if !strings.HasSuffix(r.output.String(), string(third)) {
					t.Fatalf("public read did not release exact bytes: %s", r.output.String())
				}
			})
		}
	})
	t.Run("noReadSinceStart", func(t *testing.T) {
		t.Parallel()
		for _, next := range []dispatch.PrivacyState{dispatch.PrivacyPublic, dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
			t.Run(string(next), func(t *testing.T) {
				t.Parallel()
				r := newDaemonOutputRun(t, testpg.Clone(t, "legion_output_unread"), privacy.OutputOptions{})
				id, content := outputIdentifiers(), outputContent(1, "unread-sentinel")
				r.write(t, append(append([]byte{}, id...), content...))
				outputStats(t, r.store, 1, int64(len(content)))
				requireOutputBytes(t, r.output.String(), id)
				r.gate.Observe(outputRead(next))
				r.finish(t, false)
				outputStats(t, r.store, 0, 0)
				if next == dispatch.PrivacyPublic {
					requireOutputBytes(t, r.output.String(), append(id, content...))
				} else {
					records := requireOutputOnlyIdentifiers(t, r.output.String())
					if len(records) != 2 || string(records[1]["sequence"]) != "1" {
						t.Fatalf("unread replay = %s", r.output.String())
					}
					if strings.Contains(r.output.String(), "unread-sentinel") {
						t.Fatal("first private read released content")
					}
				}
			})
		}
	})
	t.Run("storeBound", func(t *testing.T) {
		t.Parallel()
		for _, bound := range []string{"lines", "bytes"} {
			t.Run(bound, func(t *testing.T) {
				t.Parallel()
				work := outputWorkGate(t)
				options := privacy.OutputOptions{MaxLines: 1, Hold: work.SetOutputHeld}
				if bound == "bytes" {
					options.MaxLines = 10000
					options.MaxBytes = int64(len(outputContent(0, "pipe-full-sentinel-"+strings.Repeat("x", 8192))))
				}
				r := newDaemonOutputRun(t, testpg.Clone(t, "legion_output_bound"), options)
				lines, written := fillDaemonOutputPipe(t, r)
				outputStats(t, r.store, 1, int64(len(lines[0])))
				if reason := work.LaunchHold(testwait.Context(t)); reason != privacy.OutputHeld {
					t.Fatalf("full output queue launch hold = %q", reason)
				}
				r.gate.Observe(outputRead(dispatch.PrivacyPublic))
				if err := testwait.Receive(t, "the public read releases the producer", written); err != nil {
					t.Fatal(err)
				}
				r.finish(t, false)
				whole := bytes.Join(lines, nil)
				if !strings.HasSuffix(r.output.String(), string(whole)) {
					t.Fatal("the bound lost, reordered or changed the pipe's original lines")
				}
				if strings.Count(r.output.String(), "pipe-full-sentinel") != len(lines) {
					t.Fatal("the bound duplicated a line")
				}
				outputStats(t, r.store, 0, 0)
				if r.held.Load() {
					t.Fatal("output still holds work after the public drain")
				}
				if reason := work.LaunchHold(testwait.Context(t)); reason != "" {
					t.Fatalf("drained output queue still holds launches: %q", reason)
				}
			})
		}
		t.Run("privateDecisionDrainsAlreadyQueuedBytes", func(t *testing.T) {
			t.Parallel()
			r := newDaemonOutputRun(t, testpg.Clone(t, "legion_output_private_bound"), privacy.OutputOptions{MaxLines: 1})
			first, second := outputContent(1, "private-bound-first-sentinel"), outputContent(2, "private-bound-waiting-sentinel")
			// Both writes fit in the real pipe. The second line is already queued, possibly in
			// bufio lookahead, before the state read that decides the whole waiting batch.
			r.write(t, append(append([]byte{}, first...), second...))
			testwait.Eventually(t, "the private bound stops the consumer", func() bool { return r.held.Load() })
			r.gate.Observe(outputRead(dispatch.PrivacyPrivate))
			r.finish(t, false)
			var sequence []int
			for _, fields := range requireOutputOnlyIdentifiers(t, r.output.String()) {
				if value := fields["sequence"]; value != nil {
					var n int
					if err := json.Unmarshal(value, &n); err != nil {
						t.Fatal(err)
					}
					sequence = append(sequence, n)
				}
			}
			if fmt.Sprint(sequence) != "[1 2]" || strings.Contains(r.output.String(), "sentinel") {
				t.Fatalf("private bound replay = %s", r.output.String())
			}
			outputStats(t, r.store, 0, 0)
		})
	})
	t.Run("failedReadWhilePipeFull", func(t *testing.T) {
		t.Parallel()
		work := outputWorkGate(t)
		r := newDaemonOutputRun(t, testpg.Clone(t, "legion_output_read_full"), privacy.OutputOptions{MaxLines: 1, Hold: work.SetOutputHeld})
		lines, written := fillDaemonOutputPipe(t, r)
		if reason := work.LaunchHold(testwait.Context(t)); reason != privacy.OutputHeld {
			t.Fatalf("full output queue launch hold = %q", reason)
		}
		failed, public := privacyFixture(t, "unavailable"), privacyFixture(t, "public")
		var readable atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if readable.Load() {
				public.serve(w)
			} else {
				failed.serve(w)
			}
		}))
		defer server.Close()
		// The observer is the regression seam for cmd/legion's independent state pipe, not a
		// second stderr consumer. In particular the failed-read diagnostic bypasses that pipe.
		state := privacy.New(public.project(t), dispatch.New(server.URL, server.Client().Transport), privacy.Options{OnRead: func(read privacy.Read) {
			r.gate.Observe(read)
			if read.Err != nil {
				r.gate.Diagnostic(slog.LevelWarn, "privacy state read failed", "project", public.project(t), "code", "STATE_UNREAD")
			}
		}})
		failedRead := make(chan privacy.Read, 1)
		go func() { failedRead <- state.Refresh(testwait.Context(t)) }()
		if read := testwait.Receive(t, "the failed read is independent of full stderr", failedRead); read.Err == nil {
			t.Fatal("the outage answered successfully")
		}
		if !strings.Contains(r.output.String(), "STATE_UNREAD") || strings.Contains(r.output.String(), "pipe-full-sentinel") {
			t.Fatalf("failed read output = %s", r.output.String())
		}
		outputStats(t, r.store, 1, int64(len(lines[0])))
		readable.Store(true)
		if read := state.Refresh(testwait.Context(t)); read.Err != nil {
			t.Fatal(read.Err)
		}
		if err := testwait.Receive(t, "the next actual HTTP read releases stderr", written); err != nil {
			t.Fatal(err)
		}
		r.finish(t, false)
		if !strings.HasSuffix(r.output.String(), string(bytes.Join(lines, nil))) {
			t.Fatal("failed read/recovery lost or changed output")
		}
		if r.held.Load() {
			t.Fatal("held work did not resume")
		}
		if reason := work.LaunchHold(testwait.Context(t)); reason != "" {
			t.Fatalf("the recovered output queue still holds launches: %q", reason)
		}
		outputStats(t, r.store, 0, 0)
	})
	t.Run("stopWhilePipeFull", func(t *testing.T) {
		t.Parallel()
		dsn := testpg.Clone(t, "legion_output_stop_full")
		r := newDaemonOutputRun(t, dsn, privacy.OutputOptions{MaxLines: 1})
		lines, written := fillDaemonOutputPipe(t, r)
		stopBegan := time.Now()
		r.gate.Stop()
		if err := testwait.ReceiveWithin(t, 30*time.Second, "the stop drains past the store bound", "a producer blocked on stderr must finish before the termination grace", written); err != nil {
			t.Fatal(err)
		}
		if err := r.input.Close(); err != nil {
			t.Fatal(err)
		}
		testwait.ReceiveWithin(t, max(0, 30*time.Second-time.Since(stopBegan)), "the output parent finishes its durable drain", "the complete stop, not just the producer's write, must fit in the termination grace", r.done)
		if r.err != nil {
			t.Fatal(r.err)
		}
		requireOutputRows(t, dsn, lines)
		requireOutputOnlyIdentifiers(t, r.output.String())
		if strings.Contains(r.output.String(), "pipe-full-sentinel") {
			t.Fatal("stop without a read wrote a line whole")
		}
	})
	t.Run("stopDuringStoreOutage", func(t *testing.T) {
		t.Parallel()
		dsn := testpg.Clone(t, "legion_output_stop_outage")
		through, fault := testdb.CommitFaults(t, dsn)
		r := newDaemonOutputRun(t, through, privacy.OutputOptions{StopAfter: 50 * time.Millisecond})
		kept := outputContent(0, "already-durable-sentinel")
		r.write(t, kept)
		outputStats(t, r.store, 1, int64(len(kept)))
		fault.Refuse(true)
		var lines [][]byte
		for i := 1; i <= 5; i++ {
			lines = append(lines, outputContent(i, "store-outage-sentinel"))
		}
		r.write(t, bytes.Join(lines, nil))
		testwait.Eventually(t, "the actual database connection refuses the pending insert", func() bool { return r.held.Load() })
		r.gate.Stop()
		r.finish(t, true)
		if strings.Contains(r.output.String(), "sentinel") {
			t.Fatal("stop during an outage wrote content")
		}
		records := requireOutputOnlyIdentifiers(t, r.output.String())
		var sequences []int
		var fallbackErrors int
		for _, fields := range records {
			if value := fields["sequence"]; value != nil {
				var n int
				if err := json.Unmarshal(value, &n); err != nil {
					t.Fatal(err)
				}
				sequences = append(sequences, n)
			}
			if string(fields["msg"]) == `"held lines written as identifiers at stop"` {
				fallbackErrors++
				if string(fields["level"]) != `"ERROR"` || string(fields["count"]) != "5" {
					t.Fatalf("fallback count/level = %s", r.output.String())
				}
			}
		}
		if fmt.Sprint(sequences) != "[1 2 3 4 5]" || fallbackErrors != 1 {
			t.Fatalf("outage lost/reordered lines or repeated its ERROR: %s", r.output.String())
		}
		fault.Refuse(false)
		requireOutputRows(t, dsn, [][]byte{kept})
	})
	t.Run("failedInsert", func(t *testing.T) {
		t.Parallel()
		dsn := testpg.Clone(t, "legion_output_insert")
		through, fault := testdb.CommitFaults(t, dsn)
		r := newDaemonOutputRun(t, through, privacy.OutputOptions{})
		fault.Refuse(true)
		var lines [][]byte
		for i := range 300 {
			lines = append(lines, outputContent(i, "insert-refused-sentinel-"+strings.Repeat("x", 8192)))
		}
		written := make(chan error, 1)
		go func() { _, err := r.input.Write(bytes.Join(lines, nil)); written <- err }()
		testwait.Eventually(t, "an actual refused INSERT holds new work", func() bool { return r.held.Load() })
		select {
		case err := <-written:
			t.Fatalf("a refused insert consumed the whole pipe instead of applying backpressure: %v", err)
		default:
		}
		if strings.Contains(r.output.String(), "sentinel") {
			t.Fatal("a refused insert released content")
		}
		if rows := outputRows(t, dsn); len(rows) != 0 {
			t.Fatalf("refused connection committed %d rows", len(rows))
		}
		fault.Refuse(false)
		if err := testwait.Receive(t, "the recovered connection releases the producer", written); err != nil {
			t.Fatal(err)
		}
		whole := bytes.Join(lines, nil)
		outputStats(t, r.store, int64(len(lines)), int64(len(whole)))
		requireOutputRows(t, dsn, lines)
		if strings.Contains(r.output.String(), "sentinel") {
			t.Fatal("a successful retry decided content without a read")
		}
		r.gate.Observe(outputRead(dispatch.PrivacyPublic))
		r.finish(t, false)
		if !strings.HasSuffix(r.output.String(), string(whole)) {
			t.Fatal("insert retry changed, duplicated or lost bytes")
		}
		outputStats(t, r.store, 0, 0)
		t.Run("publicReadDuringOutage", func(t *testing.T) {
			t.Parallel()
			dsn := testpg.Clone(t, "legion_output_decided_outage")
			through, fault := testdb.CommitFaults(t, dsn)
			r := newDaemonOutputRun(t, through, privacy.OutputOptions{})
			old := outputContent(1, "inaccessible-committed-sentinel")
			r.write(t, old)
			outputStats(t, r.store, 1, int64(len(old)))
			fault.Refuse(true)
			pending := outputContent(2, "public-during-outage-sentinel")
			r.write(t, pending)
			testwait.Eventually(t, "the second INSERT is really refused", func() bool { return r.held.Load() })
			if strings.Contains(r.output.String(), "sentinel") {
				t.Fatal("an undecided refused insert escaped")
			}
			r.gate.Observe(outputRead(dispatch.PrivacyPublic))
			testwait.Eventually(t, "a public read decides the uncommitted line without a database reply", func() bool { return strings.Contains(r.output.String(), string(pending)) })
			if strings.Contains(r.output.String(), "inaccessible-committed-sentinel") {
				t.Fatal("an inaccessible row was fabricated or treated as an empty queue")
			}
			requireOutputRows(t, dsn, [][]byte{old})
			// A public read may release this pending line while old committed rows cannot be
			// read. There is deliberately no ordering claim against those inaccessible rows.
			fault.Refuse(false)
			r.gate.Observe(outputRead(dispatch.PrivacyPublic))
			r.finish(t, false)
			if strings.Count(r.output.String(), "public-during-outage-sentinel") != 1 || strings.Count(r.output.String(), "inaccessible-committed-sentinel") != 1 {
				t.Fatalf("outage/recovery lost or duplicated a line: %s", r.output.String())
			}
			outputStats(t, r.store, 0, 0)
		})
	})
	t.Run("exitWithHeldOutput", func(t *testing.T) {
		t.Parallel()
		dsn := testpg.Clone(t, "legion_output_exit")
		first := newDaemonOutputRun(t, dsn, privacy.OutputOptions{MaxLines: 1})
		lines, written := fillDaemonOutputPipe(t, first)
		first.gate.Stop() // The wrapper observes child exit independently of the blocked stderr.
		if err := testwait.Receive(t, "the exiting child's remaining pipe bytes", written); err != nil {
			t.Fatal(err)
		}
		first.finish(t, true)
		requireOutputRows(t, dsn, lines)
		if strings.Contains(first.output.String(), "pipe-full-sentinel") {
			t.Fatal("child exit released content without a read")
		}
		second := newDaemonOutputRun(t, dsn, privacy.OutputOptions{})
		second.gate.Observe(outputRead(dispatch.PrivacyPublic))
		second.finish(t, false)
		requireOutputBytes(t, second.output.String(), bytes.Join(lines, nil))
		outputStats(t, second.store, 0, 0)
		t.Run("failedStoreWithoutSignal", func(t *testing.T) {
			t.Parallel()
			testOutputNaturalExitDuringStoreOutage(t)
		})
	})
	t.Run("exitBeforeMigration", func(t *testing.T) {
		t.Parallel()
		dsn := testdb.Database(t, "legion_output_unmigrated")
		r := newDaemonOutputRun(t, dsn, privacy.OutputOptions{StopAfter: 50 * time.Millisecond})
		lines := [][]byte{outputContent(1, "before-migration-sentinel"), []byte("raw-before-migration-sentinel\x00\n")}
		r.write(t, bytes.Join(lines, nil))
		testwait.Eventually(t, "a missing table holds rather than pretending the queue is empty", func() bool { return r.held.Load() })
		r.finish(t, true)
		if strings.Contains(r.output.String(), "sentinel") {
			t.Fatal("an unmigrated store leaked the failed boot's content")
		}
		records := requireOutputOnlyIdentifiers(t, r.output.String())
		var count, lengths, fallbackErrors int
		for _, fields := range records {
			if string(fields["sequence"]) == "1" {
				count++
			}
			if string(fields["length"]) == fmt.Sprint(len(lines[1])) {
				lengths++
			}
			if string(fields["msg"]) == `"held lines written as identifiers at stop"` {
				fallbackErrors++
				if string(fields["count"]) != "2" || string(fields["level"]) != `"ERROR"` {
					t.Fatalf("unmigrated fallback count/level = %s", r.output.String())
				}
			}
		}
		if count != 1 || lengths != 1 || fallbackErrors != 1 {
			t.Fatalf("unmigrated exit lost a line or its ERROR: %s", r.output.String())
		}
		child, err := store.Open(testwait.Context(t), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer child.Close()
		if _, err := child.Migrate(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		outputStats(t, r.store, 0, 0)
	})
	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		dsn := testpg.Clone(t, "legion_output_restart")
		lines := [][]byte{[]byte("first\x00\r\n"), outputContent(2, "restart-sentinel"), []byte("last\x00without-newline")}
		first := newDaemonOutputRun(t, dsn, privacy.OutputOptions{})
		first.write(t, bytes.Join(lines, nil))
		first.finish(t, true)
		requireOutputRows(t, dsn, lines)
		if first.output.Len() != 0 {
			t.Fatalf("first parent wrote held bytes: %s", first.output.String())
		}
		first.store.Close()
		second := newDaemonOutputRun(t, dsn, privacy.OutputOptions{})
		second.gate.Observe(outputRead(dispatch.PrivacyPublic))
		second.finish(t, false)
		requireOutputBytes(t, second.output.String(), bytes.Join(lines, nil))
		outputStats(t, second.store, 0, 0)
	})
	t.Run("noDispatchURL", func(t *testing.T) {
		t.Parallel()
		// No store is constructed at all: even an unusable DSN cannot turn this into a hold.
		r := newDaemonOutputRun(t, "not a DSN", privacy.OutputOptions{Disabled: true})
		line := append(outputContent(1, "no-dispatch-sentinel"), []byte("stray\x00print\r\nlast")...)
		r.write(t, line)
		r.finish(t, true)
		requireOutputBytes(t, r.output.String(), line)
		if r.held.Load() {
			t.Fatal("no-dispatch output held work")
		}
	})
}

func TestTheDaemonWritesNoContentWhileItsProjectIsClosingOrPrivate(t *testing.T) {
	// Not parallel: it installs klog's process-global slog adapter, then restores its state.
	defer klog.CaptureState().Restore()
	cfg, board := newPrivacyDaemonBoard(t, "public")
	r := newDaemonOutputRun(t, cfg.PostgresDSN, privacy.OutputOptions{})
	var raw testlog.Buffer
	log := slog.New(slog.NewJSONHandler(io.MultiWriter(&raw, r.input), nil))
	klog.SetSlogLogger(slog.New(privacy.ContentHandler{Handler: log.Handler()}))
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	o.privacyClock = clock
	d := startDaemonLogging(t, cfg, o, log)
	issue := cfg.Project + "-1"
	token := d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "running issue"})
	testwait.Eventually(t, "the issue's runtime launch", func() bool { return privacyStarts(rt) > 0 })
	for index, name := range []string{"closing", "private"} {
		answer := privacyFixture(t, name)
		before := board.reads.Load()
		board.answer.Store(&answer)
		clock.AwaitArmed(t, "the next privacy poll", 1)
		clock.Advance(privacy.PollInterval)
		testwait.Eventually(t, "the running daemon reads "+name, func() bool { return board.reads.Load() > before })
		var state dispatch.Privacy
		if err := json.Unmarshal(answer.Body, &state); err != nil {
			t.Fatal(err)
		}
		r.gate.Observe(privacy.Read{At: clock.Now(), Privacy: state})
		phaseStart := r.output.Len()
		sentinel := "output-content-sentinel-" + name
		// Exercise actual production sites, not test-authored slog messages: agent frame text,
		// a far-side refusal body and an error. The issue has a live recorded runtime claim.
		w := &workflowRuntime{log: log}
		if got := w.agentText(token, "model", sentinel+" with spaces"); got != "" {
			t.Fatal("invalid agent text was accepted")
		}
		refusalPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "STEP_WRITER", "error": sentinel + " refusal body"})
		}))
		_, refusal := dispatch.New(refusalPeer.URL, refusalPeer.Client().Transport).IssueRow(testwait.Context(t), issue)
		refusalPeer.Close()
		if refusal == nil {
			t.Fatal("the HTTP peer did not refuse the issue read")
		}
		out := &outbox{log: log}
		out.recordDropped(record.OutboxRow{Issue: issue}, "step", "step-output-test", refusal)()
		// This error comes through the live daemon's HTTP API and its strict JSON decoder.
		status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", map[string]any{sentinel: true}, true)
		if status != http.StatusBadRequest || !bytes.Contains(body, []byte(sentinel)) {
			t.Fatalf("content-bearing API refusal = %d %s", status, body)
		}
		standardlog.New(privacy.LogWriter{Log: log}, "", 0).Print(sentinel + " standard log")
		klog.Info(sentinel + " klog message")
		if _, err := io.WriteString(io.MultiWriter(&raw, r.input), sentinel+" stray print\x00\n"); err != nil {
			t.Fatal(err)
		}
		// A barrier goes through the same real pipe after every content site.
		log.Info("output content-site barrier", "project", cfg.Project, "claim", token, "state", state.State)
		testwait.Eventually(t, "the pipe reaches the content-site barrier", func() bool { return strings.Count(r.output.String(), "output content-site barrier") == index+1 })
		for _, source := range []string{"with spaces", "refusal body", "standard log", "klog message", "stray print"} {
			if !strings.Contains(raw.String(), sentinel+" "+source) {
				t.Fatalf("the %s production input did not reach the gate", source)
			}
		}
		if strings.Contains(r.output.String(), sentinel) {
			t.Fatalf("%s output disclosed content: %s", name, r.output.String())
		}
		// A repeated private answer decides, in sequence, all held lines as identifiers.
		r.gate.Observe(privacy.Read{At: clock.Now().Add(time.Nanosecond), Privacy: state})
		outputStats(t, r.store, 0, 0)
		if strings.Contains(r.output.String(), sentinel) {
			t.Fatalf("%s replay disclosed content", name)
		}
		phaseOutput := r.output.String()[phaseStart:]
		records := requireOutputOnlyIdentifiers(t, phaseOutput)
		var agent, refused, apiError, standardLine, rawLine, klogLine bool
		for _, fields := range records {
			var msg string
			_ = json.Unmarshal(fields["msg"], &msg)
			if msg == "legion step record leaves out an agent's text outside its form" && string(fields["claim"]) == fmt.Sprintf("%q", token) {
				agent = true
			}
			if msg == "outbox record refused by Dispatch and dropped" && string(fields["issue"]) == fmt.Sprintf("%q", issue) {
				refused = true
			}
			if msg == "api: refused an undecodable request body" {
				apiError = true
			}
			if msg == "standard log output" {
				standardLine = true
			}
			if msg == "daemon output withheld" && fields["length"] != nil {
				rawLine = true
			}
			if msg == "klog output" {
				klogLine = true
			}
		}
		if !agent || !refused || !apiError || !standardLine || !rawLine || !klogLine {
			t.Fatalf("%s output lost source identifiers: %s", name, phaseOutput)
		}
	}
	d.stop()
	r.finish(t, true)
}
