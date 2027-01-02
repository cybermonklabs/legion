//go:build linux

package driver

// This file is a probe, never merged. It checks what TestToolStartWireBudget's window holds:
// 1325 bytes plus the digits of the transaction IDs that the window's three executor write
// transactions (reserve, consume, tool_started) return from their opening batch. It shows that an
// extra executor query and a wider driver read each move that count by exactly their own bytes,
// that a clean run matches it, and that it holds across a digit rollover of the transaction IDs.
// The shipping assertion is reported beside it, unchanged.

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
// proxy's own counter around each injected call.
type diagInjected struct {
	mu    sync.Mutex
	bytes map[string]int64
	what  map[string][]string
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

// diagDriverLog reads one more row inside a window when widen is set: a separate Range of the row
// before the one the driver asks for. Its result is dropped, so the driver is fed nothing twice.
type diagDriverLog struct {
	driverWindowLog
	widen    bool
	received *atomic.Int64
	injected *diagInjected
}

func (l diagDriverLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	if call := l.w.current(); l.widen && call != "" && from > 1 {
		before := l.received.Load()
		if _, err := l.driverWindowLog.Log.Range(ctx, sid, from-1, from-1); err != nil {
			return nil, err
		}
		l.injected.add(call, fmt.Sprintf("driver Range of seq %d (dropped)", from-1), l.received.Load()-before)
	}
	return l.driverWindowLog.Range(ctx, sid, from, to)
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

// TestToolStartWireDiagnostic runs the injected faults first and the clean run last.
func TestToolStartWireDiagnostic(t *testing.T) {
	for _, mode := range []string{"extra_query", "wider_read", "rollover", "clean"} {
		t.Run(mode, func(t *testing.T) { wireDiag(t, mode) })
	}
}

func wireDiag(t *testing.T, mode string) {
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
	injected := &diagInjected{bytes: map[string]int64{}, what: map[string][]string{}}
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
			widen:           mode == "wider_read",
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
	if len(xids) != 3 || xids[2] != rowXid {
		t.Fatalf("%s: the window's write transactions returned %v; want three, the last the tool_started row's %s", mode, xids, rowXid)
	}
	switch mode {
	case "extra_query", "wider_read":
		if inj == 0 {
			t.Errorf("%s: the injected fault read no bytes inside the window", mode)
		}
		if got.bytes == want {
			t.Errorf("%s: the diagnostic comparison did not fire: %d bytes", mode, got.bytes)
		}
		if got.bytes-want != inj {
			t.Errorf("%s: the count moved by %d bytes, but the injected fault read %d", mode, got.bytes-want, inj)
		}
	case "clean", "rollover":
		if inj != 0 || got.bytes != want {
			t.Errorf("%s: window %d bytes, want %d (injected %d)", mode, got.bytes, want, inj)
		}
		if mode == "rollover" && len(xids[0]) == len(xids[1]) && len(xids[1]) == len(xids[2]) {
			t.Errorf("rollover: the window's transaction IDs %v did not cross a power of ten (burned from %q to %q)", xids, burnedFrom, burnedTo)
		}
	}
}
