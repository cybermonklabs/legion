package auditreader

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fenceCredential = "fence-credential-sentinel"
	fenceRequest    = "fence-request-sentinel"
	fenceResponse   = "fence-response-sentinel"
)

type fencePeer struct {
	mu           sync.Mutex
	conn         net.Conn
	sid          string
	blocked      bool
	waiting      int
	replies      [][]string
	terminal     []string
	ended        chan struct{}
	closeOnUnsub bool
}

func newFenceLink(t *testing.T, capacity int) (*link, *fencePeer) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	peer := &fencePeer{ended: make(chan struct{})}
	t.Cleanup(func() {
		_ = listener.Close()
		peer.mu.Lock()
		if peer.conn != nil {
			_ = peer.conn.Close()
		}
		peer.mu.Unlock()
		testwait.Receive(t, "the fence peer to stop", peer.ended)
	})
	go func() {
		defer close(peer.ended)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		peer.mu.Lock()
		peer.conn = conn
		_, err = io.WriteString(conn, "INFO {\"server_id\":\"fence-server\",\"server_name\":\"fence-server\",\"version\":\"2.15.4\",\"proto\":1,\"client_id\":7,\"max_payload\":1048576}\r\n")
		peer.mu.Unlock()
		if err != nil {
			return
		}
		reader := bufio.NewReader(conn)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			peer.mu.Lock()
			switch fields[0] {
			case "SUB":
				peer.sid = fields[len(fields)-1]
			case "UNSUB":
				if peer.closeOnUnsub {
					_ = conn.Close()
				}
				for _, id := range peer.terminal {
					peer.message(id)
				}
				peer.terminal = nil
			case "PING":
				if len(peer.replies) != 0 {
					reply := peer.replies[0]
					peer.replies = peer.replies[1:]
					for _, id := range reply {
						peer.message(id)
					}
				}
				if peer.blocked {
					peer.waiting++
				} else {
					_, _ = io.WriteString(conn, "PONG\r\n")
				}
			}
			peer.mu.Unlock()
		}
	}()
	closed := make(chan closure, 1)
	conn, err := nats.Connect("nats://"+listener.Addr().String(),
		nats.Token(fenceCredential),
		nats.NoReconnect(), nats.PingInterval(time.Hour), nats.Timeout(2*time.Second), nats.FlusherTimeout(2*time.Second),
		nats.NoCallbacksAfterClientClose(), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}),
		nats.ClosedHandler(func(conn *nats.Conn) { closed <- closure{at: at("55s"), err: conn.LastError()} }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	events := make(chan *nats.Msg, capacity)
	sub, err := conn.ChanSubscribe("audit", events)
	require.NoError(t, err)
	require.NoError(t, conn.FlushTimeout(2*time.Second))
	return &link{
		conn: conn, sub: sub, server: conn.ConnectedServerName(), events: events, closed: closed, lame: make(chan struct{}, 1),
		started: noon, confirmed: noon, checked: noon, ids: map[string]struct{}{}, missing: map[string]struct{}{},
	}, peer
}

func (p *fencePeer) message(id string) {
	body := fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"subject":%q,"request":%q,"response":%q}`,
		id, "$JS.API.STREAM.DELETE."+id, fenceRequest, `{"body":"`+fenceResponse+`"}`)
	_, _ = fmt.Fprintf(p.conn, "MSG audit %s %d\r\n%s\r\n", p.sid, len(body), body)
}

func (p *fencePeer) send(ids ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		p.message(id)
	}
}

func (p *fencePeer) block() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocked = true
}

func (p *fencePeer) unblock() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range p.waiting {
		_, _ = io.WriteString(p.conn, "PONG\r\n")
	}
	p.waiting, p.blocked = 0, false
}

func fenceDriven(t *testing.T) (*driven, *fencePeer, *bytes.Buffer) {
	t.Helper()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	log := &bytes.Buffer{}
	d := &driven{out: &written{}, at: noon}
	d.Reader = New(Config{Out: d.out, Replica: "reader-0", Makers: makers, Log: slog.New(slog.NewJSONHandler(log, nil)), Timing: Deployed()})
	d.now, d.dialNext = func() time.Time { return d.at }, at("24h")
	var peer *fencePeer
	d.current, peer = newFenceLink(t, 8)
	d.ledger.reading(noon)
	return d, peer, log
}

func (d *driven) receives(t *testing.T, peer *fencePeer, clock, id string) {
	t.Helper()
	d.at = at(clock)
	peer.send(id)
	d.read(d.current, testwait.Receive(t, "the actual subscription event "+id, d.current.events))
}

func requireFenceDiagnostic(t *testing.T, log *bytes.Buffer, connection *link, end time.Time, phase, outcome string) {
	t.Helper()
	for _, sensitive := range []string{fenceCredential, fenceRequest, fenceResponse} {
		require.NotContains(t, log.String(), sensitive)
	}
	decoder := json.NewDecoder(bytes.NewReader(log.Bytes()))
	count := 0
	for {
		var diagnostic struct {
			MinuteEnd         time.Time `json:"minute_end"`
			Server            string    `json:"server"`
			ConnectionStarted time.Time `json:"connection_started"`
			Phase             string    `json:"phase"`
			Outcome           string    `json:"outcome"`
		}
		err := decoder.Decode(&diagnostic)
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		if diagnostic.MinuteEnd.IsZero() {
			continue
		}
		count++
		require.Equal(t, end, diagnostic.MinuteEnd)
		require.Equal(t, connection.server, diagnostic.Server)
		require.Equal(t, connection.started, diagnostic.ConnectionStarted)
		require.Equal(t, phase, diagnostic.Phase)
		require.Equal(t, outcome, diagnostic.Outcome)
	}
	require.Equal(t, 1, count)
}

func TestEachMinuteNeedsItsOwnConnectionFence(t *testing.T) {
	t.Parallel()
	t.Run("a quiet minute with an early event qualifies", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "EARLY")
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.NoError(t, d.ledger.ready(d.at))
		require.Empty(t, log.String())
	})
	t.Run("failure preserves zero and dropped heartbeats", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			reads bool
			drops int
			want  []string
		}{
			{"zero", false, 0, []string{"12:00:00 to 12:01:00 read 0 dropped 0"}},
			{"dropped", true, 2, []string{"12:00:00 to 12:01:00 read 1 dropped 2"}},
			{"unproved positive", true, 0, nil},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				if row.reads {
					d.receives(t, peer, "1s", "READ")
				}
				if row.drops > 0 {
					d.ledger.dropped(at("2s"), at("3s"), row.drops)
				}
				peer.block()
				d.at = at("60s")
				d.ledger.roll(d.at)
				require.Equal(t, row.want, d.out.heartbeats(t))
				require.Error(t, d.ledger.ready(d.at))
				requireFenceDiagnostic(t, log, d.current, at("60s"), "minute", "timeout")
				if row.drops == 0 {
					require.Empty(t, d.out.gaps(t))
				}
			})
		}
	})
	t.Run("old and other connection evidence cannot replace current evidence", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "READ")
		require.NoError(t, d.current.conn.FlushTimeout(2*time.Second))
		d.next, _ = newFenceLink(t, 8)
		d.next.started = at("20s")
		require.NoError(t, d.next.conn.FlushTimeout(2*time.Second))
		peer.block()
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Empty(t, d.out.heartbeats(t))
		require.Error(t, d.ledger.ready(d.at))
		requireFenceDiagnostic(t, log, d.current, at("60s"), "minute", "timeout")
	})
	t.Run("a failed replacement withholds nothing", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "READ")
		var replacement *fencePeer
		d.next, replacement = newFenceLink(t, 8)
		replacement.block()
		d.retire(d.next)
		d.next = nil
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.NoError(t, d.ledger.ready(d.at))
		require.Empty(t, log.String())
	})
	t.Run("recovery needs a later whole qualified minute", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "BASELINE")
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.NoError(t, d.ledger.ready(d.at))
		d.receives(t, peer, "70s", "BEFORE_FAILURE")
		peer.block()
		d.at = at("125s")
		d.ledger.roll(d.at)
		require.Error(t, d.ledger.ready(d.at))
		requireFenceDiagnostic(t, log, d.current, at("120s"), "minute", "timeout")
		peer.unblock()
		d.receives(t, peer, "131s", "RECOVERY")
		d.at = at("180s")
		d.ledger.roll(d.at)
		require.NoError(t, d.ledger.ready(d.at))
		d.receives(t, peer, "181s", "WHOLE_RECOVERY")
		d.at = at("240s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{
			"12:00:00 to 12:01:00 read 1 dropped 0",
			"12:02:00 to 12:03:00 read 1 dropped 0",
			"12:03:00 to 12:04:00 read 1 dropped 0",
		}, d.out.heartbeats(t))
		require.NoError(t, d.ledger.ready(d.at))
		require.Empty(t, d.out.gaps(t))
	})
	t.Run("output delay and catchup require a fresh fence each time", func(t *testing.T) {
		t.Parallel()
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "1s", "EARLY")
		peer.mu.Lock()
		peer.replies = [][]string{{"FIRST_PREFIX"}, {"SECOND_PREFIX"}, {"THIRD_PREFIX"}}
		peer.mu.Unlock()
		d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("190s") }}
		d.at = at("60s")
		d.ledger.roll(d.at)
		d.ledger.roll(d.at)
		require.Equal(t, []string{
			"12:00:00 to 12:01:00 read 2 dropped 0",
			"12:01:00 to 12:02:00 read 1 dropped 0",
			"12:02:00 to 12:03:00 read 1 dropped 0",
		}, d.out.heartbeats(t))
		require.Len(t, d.out.lines(t, "write"), 4)
		require.Empty(t, d.out.gaps(t))
	})
	t.Run("reading and stopped cannot bypass the fence", func(t *testing.T) {
		for _, close := range []string{"reading", "stopped"} {
			t.Run(close, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.receives(t, peer, "1s", "READ")
				peer.block()
				d.at = at("60s")
				if close == "reading" {
					d.ledger.reading(d.at)
				} else {
					d.ledger.stopped(d.at)
				}
				require.Empty(t, d.out.heartbeats(t))
				require.Error(t, d.ledger.ready(d.at))
				requireFenceDiagnostic(t, log, d.current, at("60s"), "minute", "timeout")
			})
		}
	})
	t.Run("natural closure retains its real gap and heartbeat", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "READ")
		peer.mu.Lock()
		require.NoError(t, peer.conn.Close())
		peer.mu.Unlock()
		closed := testwait.Receive(t, "the natural connection close", d.current.closed)
		d.current.closed <- closed
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.Equal(t, []string{"disconnect 12:00:01 to 12:01:00"}, d.out.gaps(t))
		require.Error(t, d.ledger.ready(d.at))
		require.Less(t, strings.Index(d.out.String(), `"kind":"gap"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
		require.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("a close after minute end does not defer its heartbeat", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "59s", "READ")
		d.current.closed <- closure{at: at("61s"), err: io.EOF}
		d.at = at("62s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.Empty(t, d.out.gaps(t), "the gap starts after this heartbeat's end")
		require.Error(t, d.ledger.ready(d.at))
		require.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("an earlier gap does not excuse a failed live fence at minute end", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "BEFORE_GAP")
		d.lose(closure{at: at("20s"), err: io.EOF})
		var second *fencePeer
		d.current, second = newFenceLink(t, 8)
		d.current.started = at("25s")
		d.receives(t, second, "30s", "AFTER_GAP")
		d.ledger.reading(at("30s"))
		second.block()
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"disconnect 12:00:01 to 12:00:30"}, d.out.gaps(t))
		require.Empty(t, d.out.heartbeats(t))
		require.Error(t, d.ledger.ready(d.at))
		requireFenceDiagnostic(t, log, d.current, at("60s"), "minute", "timeout")
	})
	t.Run("a connection that closes as it starts to read leaves the gap open", func(t *testing.T) {
		t.Parallel()
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "10s", "BEFORE_GAP")
		d.lose(closure{at: at("20s"), err: nats.ErrStaleConnection})
		var second *fencePeer
		d.current, second = newFenceLink(t, 8)
		d.current.reads = true
		second.mu.Lock()
		require.NoError(t, second.conn.Close())
		second.mu.Unlock()
		closed := testwait.Receive(t, "the second connection's close", d.current.closed)
		d.current.closed <- closed
		d.at = at("61s")
		d.resume()
		require.Nil(t, d.current)
		d.at = at("120s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{
			"disconnect 12:00:10 to 12:01:00", "disconnect 12:01:00 to 12:02:00",
		}, d.out.gaps(t), "nothing reads, so the gap has no end yet")
	})
	t.Run("withholding does not erase a later real disconnect", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "READ")
		peer.block()
		d.at = at("60s")
		d.ledger.roll(d.at)
		requireFenceDiagnostic(t, log, d.current, at("60s"), "minute", "timeout")
		d.lose(closure{at: at("65s"), err: io.EOF})
		d.at = at("120s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{
			"disconnect 12:00:01 to 12:01:00", "disconnect 12:01:00 to 12:02:00",
		}, d.out.gaps(t))
		require.Equal(t, []string{"12:01:00 to 12:02:00 read 0 dropped 0"}, d.out.heartbeats(t))
	})
}

func TestRetiringAConnectionAccountsItsTerminalPrefix(t *testing.T) {
	t.Parallel()
	t.Run("a successful old terminal prefix is written before close", func(t *testing.T) {
		t.Parallel()
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "1s", "EARLY")
		d.next, _ = newFenceLink(t, 8)
		old := d.current
		peer.mu.Lock()
		peer.terminal = []string{"OLD_QUEUED_ONE", "OLD_QUEUED_TWO"}
		peer.mu.Unlock()
		d.at = at("30s")
		d.handOver()
		require.True(t, old.conn.IsClosed())
		require.Len(t, d.out.lines(t, "write"), 3)
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 3 dropped 0"}, d.out.heartbeats(t))
		require.Empty(t, d.out.gaps(t))
	})
	t.Run("a failed terminal fence remains uncertain after cleanup close", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "EARLY")
		d.next, _ = newFenceLink(t, 8)
		d.next.started = at("20s")
		old := d.current
		peer.mu.Lock()
		peer.terminal = []string{"OLD_FINAL"}
		peer.blocked = true
		peer.mu.Unlock()
		d.at = at("30s")
		began := time.Now()
		d.handOver()
		require.Less(t, time.Since(began), 4*time.Second)
		require.True(t, old.conn.IsClosed())
		require.Len(t, d.out.lines(t, "write"), 2)
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Empty(t, d.out.heartbeats(t))
		require.Empty(t, d.out.gaps(t))
		require.Error(t, d.ledger.ready(d.at))
		requireFenceDiagnostic(t, log, old, at("60s"), "terminal", "timeout")
	})
	t.Run("an unread promoted current still needs its own fence", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "OLD")
		var replacement *fencePeer
		d.next, replacement = newFenceLink(t, 8)
		d.next.started = at("20s")
		d.at = at("30s")
		d.handOver()
		replacement.block()
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Empty(t, d.out.heartbeats(t))
		require.Empty(t, d.out.gaps(t))
		requireFenceDiagnostic(t, log, d.current, at("60s"), "minute", "timeout")
	})
	t.Run("a hub close during terminal flush is not successful evidence", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "EARLY")
		d.next, _ = newFenceLink(t, 8)
		d.next.started = at("20s")
		old := d.current
		peer.mu.Lock()
		peer.closeOnUnsub = true
		peer.mu.Unlock()
		d.at = at("30s")
		d.handOver()
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Empty(t, d.out.heartbeats(t))
		require.Empty(t, d.out.gaps(t), "a retirement failure is not an independent disconnect")
		require.Error(t, d.ledger.ready(d.at))
		requireFenceDiagnostic(t, log, old, at("60s"), "terminal", nats.ErrConnectionClosed.Error())
	})
	t.Run("natural close during handover keeps replacement current and writes real gap", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "OLD")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.reads = true
		d.next = replacement
		peer.mu.Lock()
		require.NoError(t, peer.conn.Close())
		peer.mu.Unlock()
		closed := testwait.Receive(t, "the old connection natural close", d.current.closed)
		d.current.closed <- closed
		d.at = at("56s")
		d.handOver()
		require.Same(t, replacement, d.current)
		require.Nil(t, d.next)
		d.receives(t, nextPeer, "59s", "NEW")
		d.at = at("60s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"disconnect 12:00:01 to 12:00:56"}, d.out.gaps(t))
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 2 dropped 0"}, d.out.heartbeats(t))
		require.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("stop keeps all terminal drops across its fixed cutoff", func(t *testing.T) {
		t.Parallel()
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "10s", "EARLY")
		d.ledger.heartbeatFrom = at("60s")
		d.current.checked = at("118s")
		d.current.events = make(chan *nats.Msg, 2)
		require.NoError(t, d.current.sub.Unsubscribe())
		var err error
		d.current.sub, err = d.current.conn.ChanSubscribe("audit", d.current.events)
		require.NoError(t, err)
		require.NoError(t, d.current.conn.FlushTimeout(2*time.Second))
		peer.mu.Lock()
		peer.terminal = []string{"FINAL_ONE", "FINAL_TWO", "DROP_ONE", "DROP_TWO", "DROP_THREE"}
		peer.mu.Unlock()
		d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("121s") }}
		d.at = at("119s")
		require.NoError(t, d.stop())
		require.Empty(t, d.out.heartbeats(t))
		gaps := d.out.lines(t, "gap")
		require.Len(t, gaps, 2)
		require.Equal(t, "12:01:59", clockOf(gaps[0]["start"]))
		require.Equal(t, "12:02:00", clockOf(gaps[0]["end"]))
		require.Equal(t, "12:02:00", clockOf(gaps[1]["start"]))
		require.Equal(t, "12:02:01", clockOf(gaps[1]["end"]))
		require.Equal(t, float64(3), gaps[0]["events_dropped"].(float64)+gaps[1]["events_dropped"].(float64))
		require.Len(t, d.out.lines(t, "write"), 3)
	})
}
