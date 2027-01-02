//go:build linux

package driver

// This file is a probe, never merged. It checks what TestToolStartWireBudget's window holds:
// 1325 bytes plus the digits of the transaction IDs that the window's three executor write
// transactions (reserve, consume, tool_started) return from their opening batch. It shows that an
// extra executor query moves that count by exactly its own bytes; that widening the driver's own
// Range by one existing row, dropped before the driver sees it, keeps the same queries and adds
// exactly one DataRow and its bytes; that a clean run matches it; and that it holds across a digit
// rollover of the transaction IDs. The shipping assertion is reported beside it, unchanged.

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const diagBaseBytes = 1325

func (w *startWindow) current() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.call
}

// diagInjected is what the injected faults read, by the window they fell in, measured with the
// proxy's own counter around each injected call. It also keeps each driver Range inside a window.
type diagInjected struct {
	mu     sync.Mutex
	bytes  map[string]int64
	what   map[string][]string
	ranges map[string][]diagRange
}

// diagRange is one driver Range inside a window: the from the driver asked for, its response bytes
// by the proxy's own counter around the call, and the sequence numbers the widened Range dropped
// before the result returned to the driver.
type diagRange struct {
	from    int64
	bytes   int64
	dropped []int64
}

func (d *diagInjected) ranged(call string, r diagRange) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ranges[call] = append(d.ranges[call], r)
}

func (d *diagInjected) rangesOf(call string) []diagRange {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.ranges[call])
}

func (d *diagInjected) add(call, what string, n int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bytes[call] += n
	d.what[call] = append(d.what[call], fmt.Sprintf("%s: %d bytes", what, n))
}

func (d *diagInjected) of(call string) (int64, []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bytes[call], slices.Clone(d.what[call])
}

// diagDriverLog widens the driver's own Range inside a window when widen is set: the same single
// statement reads from the row before the one the driver asks for, and that one existing row is
// dropped before the result returns, so the driver gets exactly the events it asked for and the log
// gets no extra query. Each Range inside a window is noted, in every mode.
type diagDriverLog struct {
	driverWindowLog
	widen    bool
	received *atomic.Int64
	injected *diagInjected
}

func (l diagDriverLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	call := l.w.current()
	if call == "" {
		return l.driverWindowLog.Range(ctx, sid, from, to)
	}
	lo := from
	if l.widen && from > 1 {
		lo = from - 1
	}
	before := l.received.Load()
	evs, err := l.driverWindowLog.Range(ctx, sid, lo, to)
	seen := diagRange{from: from, bytes: l.received.Load() - before}
	if err == nil && lo < from {
		var kept []event.Event
		for _, ev := range evs {
			if ev.Seq < from {
				seen.dropped = append(seen.dropped, ev.Seq)
				continue
			}
			kept = append(kept, ev)
		}
		evs = kept
	}
	l.injected.ranged(call, seen)
	return evs, err
}

// diagExecutorLog makes one more query inside a window when extra is set: a Head read just before
// tool_started, through the same connection and not noted as a log call. When burn is set, it
// burns transaction IDs on a direct connection, outside the proxy, just before the second
// window's call reserve, so the window's own transactions cross a power of ten.
type diagExecutorLog struct {
	executorWindowLog
	extra    bool
	received *atomic.Int64
	injected *diagInjected
	burn     func(context.Context) error
	burned   *sync.Once
}

func (l diagExecutorLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if call := l.w.current(); l.extra && call != "" && len(evs) == 1 && evs[0].Kind == event.KindToolStarted {
		before := l.received.Load()
		if _, err := l.log.Head(ctx, sid); err != nil {
			return nil, err
		}
		l.injected.add(call, "executor Head (not noted)", l.received.Load()-before)
	}
	return l.executorWindowLog.Write(ctx, sid, epoch, evs...)
}

func (l diagExecutorLog) ReserveToolAttempt(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, req sessionlog.LaunchRequest) (sessionlog.LaunchTicket, error) {
	if l.burn != nil && req.LaunchKind == "call" && l.w.current() != "" && len(l.w.windows()) == 1 {
		var err error
		l.burned.Do(func() { err = l.burn(ctx) })
		if err != nil {
			return sessionlog.LaunchTicket{}, err
		}
	}
	return l.executorWindowLog.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
}

// diagXids are the transaction IDs the window's write transactions return from their opening
// batch: a one-column DataRow right after the BindComplete that follows CommandComplete BEGIN.
func (w *wireTape) diagXids(from, to int64) []string {
	type xid struct {
		at int64
		v  string
	}
	var xs []xid
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		for i := 2; i < len(msgs); i++ {
			m := msgs[i]
			if m.at < from || m.at >= to || m.typ != 'D' || msgs[i-1].typ != '2' ||
				msgs[i-2].typ != 'C' || !strings.HasPrefix(string(msgs[i-2].body), "BEGIN") {
				continue
			}
			b := m.body
			if len(b) < 6 || binary.BigEndian.Uint16(b) != 1 || int(int32(binary.BigEndian.Uint32(b[2:]))) != len(b)-6 {
				continue
			}
			v := string(b[6:])
			if _, err := strconv.ParseUint(v, 10, 64); err != nil {
				continue
			}
			xs = append(xs, xid{m.at, v})
		}
	}
	slices.SortFunc(xs, func(a, b xid) int { return cmp.Compare(a.at, b.at) })
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		out = append(out, x.v)
	}
	return out
}

// diagCounts is what the server sent in [from, to) on all connections: the requests (each answered
// by one ReadyForQuery) with a message in it, the statements completed (CommandComplete), the
// DataRows, the asynchronous messages, and the bytes of all of them.
type diagCounts struct {
	requests, statements, dataRows, async int
	bytes                                 int64
}

func (w *wireTape) diagCount(from, to int64) diagCounts {
	var c diagCounts
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		touched := false
		for _, m := range msgs {
			if m.at >= from && m.at < to {
				c.bytes += wireSize(m)
				switch m.typ {
				case 'A':
					c.async++
				case 'C':
					c.statements++
				case 'D':
					c.dataRows++
				}
				touched = touched || m.typ != 'A'
			}
			if m.typ == 'Z' {
				if touched {
					c.requests++
				}
				touched = false
			}
		}
		if touched {
			c.requests++
		}
	}
	return c
}

// diagEventRows are the wire sizes of the events rows of sequence number seq that the server sent in
// [from, to): a ten-column DataRow whose first column is seq as an eight-byte integer.
func (w *wireTape) diagEventRows(from, to, seq int64) []int64 {
	var out []int64
	for _, conn := range w.conns() {
		msgs, _ := w.stream(conn, true)
		for _, m := range msgs {
			b := m.body
			if m.at < from || m.at >= to || m.typ != 'D' || len(b) < 14 || binary.BigEndian.Uint16(b) != 10 ||
				binary.BigEndian.Uint32(b[2:]) != 8 || int64(binary.BigEndian.Uint64(b[6:])) != seq {
				continue
			}
			out = append(out, wireSize(m))
		}
	}
	return out
}

// diagResult is one case's second window, kept for the comparison after all cases ran.
type diagResult struct {
	bytes, want int64
	calls       []string
	counts      diagCounts
	ranges      []diagRange
	// rows are the wire sizes of the DataRows, inside the window, of the row before the one the
	// window's driver Range asks for.
	rows []int64
}

// TestToolStartWireDiagnostic runs the injected faults first and the clean run last, with the
// widened Range just before the clean run. After all cases it compares the widened Range with the
// clean run: the same requests and statements, exactly one more DataRow, and a window that moved by
// that DataRow's bytes over the base.
func TestToolStartWireDiagnostic(t *testing.T) {
	results := map[string]diagResult{}
	for _, mode := range []string{"extra_query", "rollover", "widened_range", "clean"} {
		t.Run(mode, func(t *testing.T) { results[mode] = wireDiag(t, mode) })
	}
	wide, wideDone := results["widened_range"]
	clean, cleanDone := results["clean"]
	if !wideDone || !cleanDone {
		t.Fatalf("widened_range finished: %v; clean finished: %v; both must finish to be compared", wideDone, cleanDone)
	}
	extra := int64(-1)
	if len(wide.rows) == 1 {
		extra = wide.rows[0]
	}
	t.Logf("widened_range against clean: requests %d and %d; statements %d and %d; DataRows %d and %d; window %d and %d bytes (raw difference %d); over the 1325-plus-digits base %d and %d; driver Ranges %+v and %+v; extra DataRow %d bytes; log calls [%s] and [%s]",
		wide.counts.requests, clean.counts.requests, wide.counts.statements, clean.counts.statements, wide.counts.dataRows, clean.counts.dataRows,
		wide.bytes, clean.bytes, wide.bytes-clean.bytes, wide.bytes-wide.want, clean.bytes-clean.want, wide.ranges, clean.ranges, extra,
		strings.Join(wide.calls, ", "), strings.Join(clean.calls, ", "))
	if wide.counts.requests != clean.counts.requests || wide.counts.statements != clean.counts.statements {
		t.Errorf("widened_range made %d requests and %d statements in the window; the clean run made %d and %d", wide.counts.requests, wide.counts.statements, clean.counts.requests, clean.counts.statements)
	}
	if !slices.Equal(wide.calls, clean.calls) {
		t.Errorf("widened_range made log calls [%s]; the clean run made [%s]", strings.Join(wide.calls, ", "), strings.Join(clean.calls, ", "))
	}
	if wide.counts.dataRows != clean.counts.dataRows+1 || len(wide.rows) != 1 || len(clean.rows) != 0 {
		t.Errorf("widened_range read %d DataRows, %d of them the row before the Range's from; the clean run read %d and %d; want exactly one more, that row", wide.counts.dataRows, len(wide.rows), clean.counts.dataRows, len(clean.rows))
	}
	if moved := (wide.bytes - wide.want) - (clean.bytes - clean.want); moved != extra {
		t.Errorf("the proxy counted %d bytes more over the base with the widened Range; the extra DataRow is %d", moved, extra)
	}
	if wide.counts.bytes != wide.bytes || clean.counts.bytes != clean.bytes {
		t.Errorf("the tape holds %d and %d bytes in the windows; the proxy counted %d and %d", wide.counts.bytes, clean.counts.bytes, wide.bytes, clean.bytes)
	}
}

func wireDiag(t *testing.T, mode string) diagResult {
	r := newRig(t, rigOptions{})
	ctx := testwait.Context(t)
	tape := &wireTape{}
	testdb.WireTap = tape.tap
	proxy, received := testdb.Counted(t, r.dsn)
	testdb.WireTap = nil
	oneConnection := func() *sessionlog.PG {
		u, err := url.Parse(proxy)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("pool_max_conns", "1")
		u.RawQuery = q.Encode()
		l, err := sessionlog.Open(ctx, u.String(), sessionlog.Config{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		return l
	}
	driverLog, executorLog := oneConnection(), oneConnection()
	direct, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	w := &startWindow{received: received}
	injected := &diagInjected{bytes: map[string]int64{}, what: map[string][]string{}, ranges: map[string][]diagRange{}}
	var burnedFrom, burnedTo string
	var burn func(context.Context) error
	if mode == "rollover" {
		burn = func(ctx context.Context) error {
			next := func() (uint64, string, error) {
				var v string
				if err := direct.QueryRow(ctx, "select pg_current_xact_id()::text").Scan(&v); err != nil {
					return 0, "", err
				}
				n, err := strconv.ParseUint(v, 10, 64)
				return n, v, err
			}
			n, v, err := next()
			if err != nil {
				return err
			}
			burnedFrom = v
			p := uint64(10)
			for p <= n+2 {
				p *= 10
			}
			for n < p-2 {
				if n, v, err = next(); err != nil {
					return err
				}
			}
			burnedTo = v
			return nil
		}
	}
	if err := r.exec.Close(); err != nil {
		t.Fatal(err)
	}
	r.execCfg.Log = diagExecutorLog{
		executorWindowLog: executorWindowLog{Log: executorLog, log: executorLog, w: w},
		extra:             mode == "extra_query",
		received:          received,
		injected:          injected,
		burn:              burn,
		burned:            &sync.Once{},
	}
	r.openExecutor()
	r.registerExecutor("http://127.0.0.1:1", "token")
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if n := len(req.results()); n < 2 {
			return calls(toolCall{fmt.Sprintf("call_%d", n), "bash", `{"command":"true"}`}), nil
		}
		return say("done"), nil
	}
	r.start("wire-driver", func(c *Config) {
		c.Log = diagDriverLog{
			driverWindowLog: driverWindowLog{Log: driverLog, direct: r.log, w: w},
			widen:           mode == "widened_range",
			received:        received,
			injected:        injected,
		}
		c.Renew, c.Stop = 10*time.Second, 20*time.Second
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run true twice")
	if end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); end.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %s, want done", end.Code)
	}
	windows := w.windows()
	if len(windows) != 2 {
		t.Fatalf("windows: %+v; want one for each of the two steps; log: %v", windows, kinds(r.events(sid)))
	}
	got := windows[1]
	for _, line := range tape.report(got.from, got.from+got.bytes) {
		t.Log(line)
	}
	xids := tape.diagXids(got.from, got.from+got.bytes)
	digits := 0
	for _, x := range xids {
		digits += len(x)
	}
	want := int64(diagBaseBytes + digits)
	inj, what := injected.of(got.call)
	var rowXid string
	if err := direct.QueryRow(ctx, `select (div(pg_snapshot_xmax(pg_current_snapshot())::text::numeric, 4294967296) * 4294967296 + xmin::text::numeric)::text
  from events where session_id = $1 and seq = $2`, sid, got.seq).Scan(&rowXid); err != nil {
		t.Fatal(err)
	}
	shipping := int64(startWindowBytes + len(rowXid))
	t.Logf("%s: shipping assertion, unchanged: %d bytes in log calls [%s]; it wants %d (%d and the %d digits of transaction %s) in [driver Range, executor Write]; equal=%v",
		mode, got.bytes, strings.Join(got.calls, ", "), shipping, startWindowBytes, len(rowXid), rowXid, got.bytes == shipping)
	t.Logf("%s: diagnostic: window %d bytes; %d + digits of transactions %v (%d) = %d; difference %d; injected %d bytes %v; burned transaction IDs from %q to %q; first window %d bytes",
		mode, got.bytes, diagBaseBytes, xids, digits, want, got.bytes-want, inj, what, burnedFrom, burnedTo, windows[0].bytes)
	counts := tape.diagCount(got.from, got.from+got.bytes)
	ranges := injected.rangesOf(got.call)
	var rows []int64
	if len(ranges) > 0 {
		rows = tape.diagEventRows(got.from, got.from+got.bytes, ranges[0].from-1)
	}
	t.Logf("%s: counts: window %d bytes by the proxy, %d by the tape; %d requests, %d statements, %d DataRows, %d async; driver Ranges %+v; DataRows of the row before the first Range's from: %v bytes",
		mode, got.bytes, counts.bytes, counts.requests, counts.statements, counts.dataRows, counts.async, ranges, rows)
	if len(xids) != 3 || xids[2] != rowXid {
		t.Fatalf("%s: the window's write transactions returned %v; want three, the last the tool_started row's %s", mode, xids, rowXid)
	}
	switch mode {
	case "extra_query":
		if inj == 0 {
			t.Errorf("%s: the injected fault read no bytes inside the window", mode)
		}
		if got.bytes == want {
			t.Errorf("%s: the diagnostic comparison did not fire: %d bytes", mode, got.bytes)
		}
		if got.bytes-want != inj {
			t.Errorf("%s: the count moved by %d bytes, but the injected fault read %d", mode, got.bytes-want, inj)
		}
	case "widened_range":
		if len(ranges) != 1 || len(ranges[0].dropped) != 1 || ranges[0].dropped[0] != ranges[0].from-1 {
			t.Errorf("widened_range: driver Ranges in the window %+v; want one, widened by the one row before its from, that row dropped", ranges)
		}
		if len(rows) != 1 {
			t.Errorf("widened_range: the window holds %d DataRows of the dropped row (%v bytes); want exactly one", len(rows), rows)
		} else if got.bytes-want != rows[0] {
			t.Errorf("widened_range: the count moved by %d bytes, but the extra DataRow is %d", got.bytes-want, rows[0])
		}
		if got.bytes == want {
			t.Errorf("widened_range: the diagnostic comparison did not fire: %d bytes", got.bytes)
		}
		if inj != 0 {
			t.Errorf("widened_range: an injected call read %d bytes %v; want none beside the widened Range", inj, what)
		}
	case "clean", "rollover":
		if inj != 0 || got.bytes != want {
			t.Errorf("%s: window %d bytes, want %d (injected %d)", mode, got.bytes, want, inj)
		}
		if mode == "rollover" && len(xids[0]) == len(xids[1]) && len(xids[1]) == len(xids[2]) {
			t.Errorf("rollover: the window's transaction IDs %v did not cross a power of ten (burned from %q to %q)", xids, burnedFrom, burnedTo)
		}
	}
	return diagResult{bytes: got.bytes, want: want, calls: got.calls, counts: counts, ranges: ranges, rows: rows}
}
