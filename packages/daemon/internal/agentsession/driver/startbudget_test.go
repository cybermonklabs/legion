package driver

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// startWindow is the PostgreSQL response bytes, on a counting proxy's total, from the commit of a
// reply and its plan to the commit of that call's tool_started, and the log calls made between.
type startWindow struct {
	received *atomic.Int64
	mu       sync.Mutex
	call     string
	from     int64
	calls    []string
	ends     []startEnd
}

type startEnd struct {
	call  string
	seq   int64
	from  int64
	bytes int64
	calls []string
}

func (w *startWindow) open(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call, w.from, w.calls = call, w.received.Load(), nil
}

func (w *startWindow) note(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.call != "" {
		w.calls = append(w.calls, name)
	}
}

func (w *startWindow) close(call string, seq int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.call == call {
		w.ends = append(w.ends, startEnd{call: call, seq: seq, from: w.from, bytes: w.received.Load() - w.from, calls: w.calls})
	}
	w.call = ""
}

func (w *startWindow) windows() []startEnd {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ends)
}

// driverWindowLog is the driver's log through the proxy. Its Wake reaches the database directly,
// so the notices the LISTEN connection takes stay out of the count.
type driverWindowLog struct {
	sessionlog.Log
	direct sessionlog.Log
	w      *startWindow
}

func (l driverWindowLog) Wake(ctx context.Context) (<-chan sessionlog.Notice, error) {
	return l.direct.Wake(ctx)
}

func (l driverWindowLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	l.w.note("driver Range")
	return l.Log.Range(ctx, sid, from, to)
}

func (l driverWindowLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	l.w.note("driver Write")
	seqs, err := l.Log.Write(ctx, sid, epoch, evs...)
	if err == nil && len(evs) == 2 && evs[0].Kind == event.KindModelReply && evs[1].Kind == event.KindToolPlanned {
		if plan, derr := event.Decode[event.ToolPlanned](evs[1].Body); derr == nil {
			l.w.open(plan.CallID)
		}
	}
	return seqs, err
}

// executorWindowLog is the executor's whole log, through the proxy.
type executorWindowLog struct {
	log executor.Log
	w   *startWindow
}

func (l executorWindowLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	l.w.note("executor Write")
	seqs, err := l.log.Write(ctx, sid, epoch, evs...)
	if err == nil && len(evs) == 1 && evs[0].Kind == event.KindToolStarted {
		if st, derr := event.Decode[event.ToolStarted](evs[0].Body); derr == nil {
			l.w.close(st.CallID, seqs[0])
		}
	}
	return seqs, err
}

func (l executorWindowLog) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	l.w.note("executor AppendResult")
	return l.log.AppendResult(ctx, sid, evs...)
}

func (l executorWindowLog) FullChunks(ctx context.Context, sid uuid.UUID, callID string, size int) (int, error) {
	l.w.note("executor FullChunks")
	return l.log.FullChunks(ctx, sid, callID, size)
}

// startWindowBytes is what the driver reads of the committed reply and plan, and what the
// executor's fenced tool_started reads back, less the decimal transaction ID its opening batch
// returns: a fixed workload's tool start, from the commit of the reply and plan to that of
// tool_started. 167 of these bytes are the reply's replay_scope and replay_head, which bind its
// history to the route that received it, and 16 are the body_version of the reply and the plan
// (sessionlog's TestToolStartLogCallExchanges).
const startWindowBytes = 1040

// TestToolStartWireBudget runs tool steps through the real driver and executor, both on one log
// reached through a byte-counting proxy, and counts the PostgreSQL response bytes from the commit
// of the second step's reply and plan to the commit of its tool_started. One more query on either
// side, or a wider read, changes the count.
func TestToolStartWireBudget(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	ctx := testwait.Context(t)
	tape := &wireTape{}
	testdb.WireTap = tape.tap
	proxy, received := testdb.Counted(t, r.dsn)
	// The driver and the executor each get one pooled connection through the proxy, as two
	// processes do. The first step then prepares on that connection every statement the second
	// uses; on a shared pool the second step's Write could land on a connection that has not
	// prepared the append, and pay a Parse/Describe exchange (105 bytes) the count would include.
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
	w := &startWindow{received: received}
	if err := r.exec.Close(); err != nil {
		t.Fatal(err)
	}
	r.execCfg.Log = executorWindowLog{log: executorLog, w: w}
	r.openExecutor()
	r.registerExecutor("http://127.0.0.1:1", "token")
	r.agent("coder", "You code.")
	// The first step warms the connection; the second is counted.
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if n := len(req.results()); n < 2 {
			return calls(toolCall{fmt.Sprintf("call_%d", n), "bash", `{"command":"true"}`}), nil
		}
		return say("done"), nil
	}
	// No renewal falls inside a window.
	r.start("wire-driver", func(c *Config) {
		c.Log = driverWindowLog{Log: driverLog, direct: r.log, w: w}
		c.Renew, c.Stop = 10*time.Second, 20*time.Second
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "run true twice")
	if end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); end.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %s, want done", end.Code)
	}
	windows := w.windows()
	if len(windows) != 2 {
		t.Fatalf("windows from a reply and plan to its tool_started: %+v; want one for each of the two steps; log: %v", windows, kinds(r.events(sid)))
	}
	got := windows[1]
	pool, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// The opening batch's pg_current_xact_id() is epoch-qualified: the row's xmin in the current epoch.
	var xid string
	if err := pool.QueryRow(ctx, `select (div(pg_snapshot_xmax(pg_current_snapshot())::text::numeric, 4294967296) * 4294967296 + xmin::text::numeric)::text
  from events where session_id = $1 and seq = $2`, sid, got.seq).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	for _, line := range tape.report(got.from, got.from+got.bytes) {
		t.Log(line)
	}
	t.Errorf("wire probe: %s's window is %d bytes from %d in log calls [%s]; transaction %s; the first window was %d bytes in [%s]",
		got.call, got.bytes, got.from, strings.Join(got.calls, ", "), xid, windows[0].bytes, strings.Join(windows[0].calls, ", "))
	if want := []string{"driver Range", "executor Write"}; !slices.Equal(got.calls, want) || got.bytes != startWindowBytes+int64(len(xid)) {
		t.Fatalf("%s's start read %d PostgreSQL response bytes in log calls [%s]; want %d (%d and the %d digits of transaction %s) in [%s]",
			got.call, got.bytes, strings.Join(got.calls, ", "), startWindowBytes+int64(len(xid)), startWindowBytes, len(xid), xid, strings.Join(want, ", "))
	}
}
