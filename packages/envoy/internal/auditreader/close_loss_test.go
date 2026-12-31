package auditreader

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type auditSocketGate struct {
	net.Conn
	reader      *bufio.Reader
	resume      func()
	pending     []byte
	mu          sync.Mutex
	id          string
	held        chan []byte
	release     chan struct{}
	beforeClose func()
	afterClose  func()
	holdWrites  bool
}

func (g *auditSocketGate) hold(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.id = id
}

func (g *auditSocketGate) parsed(t *testing.T, conn *nats.Conn, received uint64) {
	t.Helper()
	g.resume()
	testwait.Until(t, "the held server frame to reach the parser", func() (uint64, bool) {
		n := atomic.LoadUint64(&conn.InMsgs)
		return n, n == received
	})
}

func (g *auditSocketGate) overflowBeforeClose(t *testing.T, target *link, pub *nats.Conn) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.beforeClose = func() {
		publishAudit(t, pub, "LATE_W", at("58s"))
		publishAudit(t, pub, "LATE_OVERFLOW", at("58.5s"))
		testwait.Until(t, "an overflow after the last live count and before local close", func() (int, bool) {
			drops, err := target.sub.Dropped()
			return drops, err == nil && drops == 1
		})
	}
}

func (g *auditSocketGate) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	g.Conn, g.reader = conn, bufio.NewReader(conn)
	return g, nil
}

func (g *auditSocketGate) Write(p []byte) (int, error) {
	g.mu.Lock()
	held, hook := g.holdWrites, g.beforeClose
	if len(p) == 0 {
		g.beforeClose = nil
	}
	g.mu.Unlock()
	if len(p) == 0 && hook != nil {
		hook()
	}
	if held {
		return len(p), nil
	}
	return g.Conn.Write(p)
}

func (g *auditSocketGate) Read(p []byte) (int, error) {
	for len(g.pending) == 0 {
		frame, err := g.reader.ReadBytes('\n')
		if err != nil {
			return 0, err
		}
		if string(frame) == "PING\r\n" {
			if _, err := io.WriteString(g.Conn, "PONG\r\n"); err != nil {
				return 0, err
			}
			continue
		}
		fields := bytes.Fields(frame)
		if len(fields) > 0 && (string(fields[0]) == "MSG" || string(fields[0]) == "HMSG") {
			size, err := strconv.Atoi(string(fields[len(fields)-1]))
			if err != nil {
				return 0, err
			}
			body := make([]byte, size+2)
			if _, err := io.ReadFull(g.reader, body); err != nil {
				return 0, err
			}
			frame = append(frame, body...)
			g.mu.Lock()
			id := g.id
			g.mu.Unlock()
			if id != "" && bytes.Contains(body, []byte(`"id":"`+id+`"`)) {
				g.held <- bytes.Clone(body[:size])
				<-g.release
			}
		}
		g.pending = frame
	}
	n := copy(p, g.pending)
	g.pending = g.pending[n:]
	return n, nil
}

func (g *auditSocketGate) Close() error {
	err := g.Conn.Close()
	g.mu.Lock()
	hook := g.afterClose
	g.afterClose = nil
	g.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func realCloseLinks(t *testing.T, d *driven) (*link, *link, *auditSocketGate, *nats.Conn) {
	t.Helper()
	_, url := testnats.Start(t)
	gate := &auditSocketGate{held: make(chan []byte, 1), release: make(chan struct{})}
	gate.resume = sync.OnceFunc(func() { close(gate.release) })
	t.Cleanup(gate.resume)
	connect := func(capacity int, options ...nats.Option) *link {
		conn, err := nats.Connect(url, append(options, nats.NoReconnect(), nats.NoCallbacksAfterClientClose(), nats.PingInterval(time.Hour), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		l := &link{conn: conn, events: make(chan *nats.Msg, capacity), closed: make(chan closure, 1),
			started: noon, confirmed: noon, checked: d.now(), currentSince: noon, earned: noon,
			ids: map[string]struct{}{}, missing: map[string]struct{}{}}
		l.sub, err = conn.ChanSubscribe("audit", l.events)
		require.NoError(t, err)
		l.status = l.sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
		require.NoError(t, l.flush())
		d.countDrops(l)
		return l
	}
	target := connect(1, nats.SetCustomDialer(gate))
	other := connect(8)
	pub, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(pub.Close)
	return target, other, gate, pub
}

func publishAudit(t *testing.T, conn *nats.Conn, id string, sent time.Time) {
	t.Helper()
	data := audited(id, "$JS.API.STREAM.DELETE."+id).Data
	data = append([]byte(`{"timestamp":"`+sent.Format(time.RFC3339Nano)+`",`), data[1:]...)
	require.NoError(t, conn.Publish("audit", data))
	require.NoError(t, conn.FlushTimeout(time.Second))
}

func TestAFrameParsedAfterACloseIsNoDrop(t *testing.T) {
	t.Parallel()
	t.Run("accepted loss boundaries", closeDiscardsStayInsideExistingLossBoundaries)
	t.Run("status histories", dropHistoryDecidesWhetherAFailedCountMayHideAnOverflow)
	t.Run("count concurrent with close", dropSampleRacingCloseRetainsKnownOverflow)
	t.Run("discard samples before and after local close", discardSamplesBeforeAndAfterClose)
	t.Run("close between status drain and count", closeBetweenStatusDrainAndCount)
	t.Run("cleanup Close of a discarded connection has its own final drop read", discardReadsDropsAfterItsCleanupClose)
	t.Run("an independent close counts its own overflow", closeCountsItsOwnOverflow)
	t.Run("the reader's own subscription sees an episode end", readersOwnSubscriptionSeesAnEpisodeEnd)
	t.Run("replacement discard keeps an independently accepted current miss", replacementDiscardPreservesAcceptedCurrentMiss)
	for _, path := range []string{"pending_discard", "failed_retirement", "current_close", "replacement_close"} {
		for _, overflow := range []bool{false, true} {
			for _, before := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/overflow=%t/parsed-before-sample=%t", path, overflow, before), func(t *testing.T) {
					t.Parallel()
					d, _, log := fenceDriven(t)
					target, other, gate, pub := realCloseLinks(t, d)
					d.current = target
					shared := path == "pending_discard" || path == "replacement_close"
					if shared {
						d.current = other
					}
					publishAudit(t, pub, "W", at("58s"))
					if shared {
						d.at = at("58s")
						d.read(other, testwait.Receive(t, "current copy of W", other.events))
					}
					if overflow {
						publishAudit(t, pub, "OVERFLOW", at("58.1s"))
						if shared {
							d.read(other, testwait.Receive(t, "current copy of overflowed event", other.events))
						}
					}
					require.NoError(t, target.flush())
					gate.hold("DISCARDED")
					publishAudit(t, pub, "DISCARDED", at("58.5s"))
					discarded := testwait.Receive(t, "real server frame held before parser delivery", gate.held)
					require.Contains(t, string(discarded), `"id":"DISCARDED"`)
					if shared {
						d.at = at("58.5s")
						d.read(other, testwait.Receive(t, "current connection's independent copy of discarded event", other.events))
					}
					if path != "failed_retirement" {
						target.close()
					}
					received := uint64(2)
					if overflow {
						received++
					}
					if path == "failed_retirement" {
						d.next = other
						gate.mu.Lock()
						gate.holdWrites = true
						if before {
							gate.afterClose = func() { gate.parsed(t, target.conn, received) }
						}
						gate.mu.Unlock()
					} else if before {
						gate.parsed(t, target.conn, received)
					}
					d.at = at("59s")
					switch path {
					case "pending_discard":
						d.pending = target
						d.acceptDial(t.Context(), dialled{link: target, err: io.EOF})
					case "failed_retirement":
						d.handOver()
					case "current_close":
						require.True(t, d.loseClosed())
					case "replacement_close":
						d.next = target
						d.tend(t.Context())
					}
					if overflow {
						require.Positive(t, target.dropped, "the disposal itself accounts the overflow")
					} else {
						require.Zero(t, target.dropped)
					}
					if !before {
						gate.parsed(t, target.conn, received)
					}
					d.countDrops(target)
					reported := target.dropped
					d.countDrops(target)
					require.Equal(t, reported, target.dropped)
					if !overflow {
						require.Zero(t, target.dropped)
					}
					var retained, excluded int
					for _, line := range d.out.lines(t, "write") {
						if line["event_id"] == "W" {
							retained++
						}
						if line["event_id"] == "DISCARDED" {
							excluded++
						}
					}
					require.Equal(t, 1, retained)
					if shared {
						require.Equal(t, 1, excluded)
					} else {
						require.Zero(t, excluded)
					}
					d.at = at("60s")
					d.ledger.roll(d.at)
					beats := d.out.lines(t, "heartbeat")
					if overflow {
						require.Len(t, beats, 1)
						require.Positive(t, beats[0]["events_dropped"])
					} else if path == "failed_retirement" {
						require.Empty(t, beats)
						requireFenceDiagnostic(t, log, target, []time.Time{at("60s")}, "terminal", "timeout")
					} else {
						require.Len(t, beats, 1)
						require.Positive(t, beats[0]["events_read"])
						require.Zero(t, beats[0]["events_dropped"])
					}
					if path == "current_close" {
						require.Contains(t, d.out.gaps(t), "disconnect 12:00:59 to 12:01:00")
					}
				})
			}
		}
	}
}

func closeDiscardsStayInsideExistingLossBoundaries(t *testing.T) {
	t.Parallel()
	for _, category := range []string{"startup", "failed proof", "zero reads", "undecoded", "stopped", "written gap"} {
		t.Run(category, func(t *testing.T) {
			t.Parallel()
			d, peer, log := fenceDriven(t)
			spare := d.current
			target, _, gate, pub := realCloseLinks(t, d)
			if category == "startup" {
				d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
				d.current = nil
			}
			if category == "failed proof" || category == "stopped" || category == "written gap" {
				d.current = target
			}
			if category == "failed proof" || category == "written gap" {
				clock := "57s"
				if category == "written gap" {
					clock = "20s"
				}
				publishAudit(t, pub, "BEFORE", at(clock))
				d.at = at(clock)
				d.read(target, testwait.Receive(t, "the last readable event before close", target.events))
				require.NoError(t, target.flush())
			}
			gate.hold("EXCLUDED")
			publishAudit(t, pub, "EXCLUDED", at("58s"))
			discarded := testwait.Receive(t, "the actual event excluded by close", gate.held)
			require.Contains(t, string(discarded), `"id":"EXCLUDED"`)
			d.at = at("59s")
			if category == "failed proof" || category == "stopped" {
				d.next = spare
				gate.mu.Lock()
				gate.holdWrites = true
				received := target.conn.Stats().InMsgs + 1
				gate.afterClose = func() { gate.parsed(t, target.conn, received) }
				gate.mu.Unlock()
				if category == "stopped" {
					require.NoError(t, d.stop())
				} else {
					d.handOver()
				}
			} else {
				target.close()
				gate.parsed(t, target.conn, target.conn.Stats().InMsgs+1)
				switch category {
				case "startup":
					d.pending = target
					d.acceptDial(t.Context(), dialled{link: target, err: io.EOF})
				case "zero reads", "undecoded":
					d.next = target
					d.tend(t.Context())
				case "written gap":
					require.True(t, d.loseClosed())
				}
			}
			require.Zero(t, target.dropped)
			var ids []any
			for _, line := range d.out.lines(t, "write") {
				ids = append(ids, line["event_id"])
			}
			if category == "failed proof" || category == "written gap" {
				require.Equal(t, []any{"BEFORE"}, ids)
			} else {
				require.Empty(t, ids)
			}
			if category == "undecoded" {
				peer.sendAnswer("BAD", "{}")
				d.read(d.current, testwait.Receive(t, "the actual undecodable answer", d.current.events))
			}
			d.at = at("60s")
			d.ledger.roll(d.at)
			beats := d.out.lines(t, "heartbeat")
			switch category {
			case "startup":
				require.Empty(t, beats)
				require.True(t, d.ledger.heartbeatFrom.IsZero())
			case "failed proof":
				require.Empty(t, beats)
				requireFenceDiagnostic(t, log, target, []time.Time{at("60s")}, "terminal", "timeout")
			case "zero reads":
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 0 dropped 0"}, d.out.heartbeats(t))
			case "undecoded":
				require.Len(t, beats, 1)
				require.Positive(t, beats[0]["events_dropped"])
				require.Contains(t, d.out.gaps(t), "undecoded 12:00:59 to 12:00:59 dropped 1")
			case "stopped":
				require.Empty(t, beats)
				require.Equal(t, at("59s"), d.ledger.stopAt)
			case "written gap":
				require.Len(t, beats, 1)
				require.Zero(t, beats[0]["events_dropped"])
				require.Contains(t, d.out.gaps(t), "disconnect 12:00:20 to 12:01:00")
			}
			require.NoError(t, d.ledger.err)
		})
	}
}

func retirementReadsDropsAfterItsCleanupClose(t *testing.T) {
	t.Parallel()
	d, _, log := fenceDriven(t)
	target, replacement, gate, pub := realCloseLinks(t, d)
	d.current, d.next = target, replacement
	gate.mu.Lock()
	gate.holdWrites = true
	gate.mu.Unlock()
	gate.overflowBeforeClose(t, target, pub)
	d.at = at("59s")
	d.handOver()
	require.True(t, target.conn.IsClosed())
	require.Equal(t, uint64(2), atomic.LoadUint64(&target.conn.InMsgs))
	require.Equal(t, 1, target.dropped)
	writes := d.out.lines(t, "write")
	require.Len(t, writes, 1)
	require.Equal(t, "LATE_W", writes[0]["event_id"])
	d.ledger.roll(at("60s"))
	require.Equal(t, []string{"12:00:00 to 12:01:00 read 2 dropped 1"}, d.out.heartbeats(t))
	require.Equal(t, []string{"drop 12:00:59 to 12:00:59 dropped 1"}, d.out.gaps(t))
	requireFenceDiagnostic(t, log, target, []time.Time{at("60s")}, "terminal", "timeout")
}

func dropSampleRacingCloseRetainsKnownOverflow(t *testing.T) {
	t.Parallel()
	for _, overflow := range []bool{false, true} {
		t.Run(fmt.Sprint(overflow), func(t *testing.T) {
			t.Parallel()
			d, _, _ := fenceDriven(t)
			target, _, gate, pub := realCloseLinks(t, d)
			d.current = target
			publishAudit(t, pub, "QUEUED", at("57s"))
			if overflow {
				publishAudit(t, pub, "OVERFLOW", at("58s"))
			}
			require.NoError(t, target.flush())
			d.at = at("59s")
			require.NoError(t, gate.Conn.Close())
			testwait.Until(t, "the client to close its subscription while the reader counts", func() (bool, bool) {
				d.countDrops(target)
				closed := target.conn.IsClosed()
				return closed, closed
			})
			require.True(t, d.loseClosed())
			d.countDrops(target)
			d.ledger.roll(at("60s"))
			if overflow {
				require.Equal(t, 1, target.dropped)
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 1"}, d.out.heartbeats(t))
				require.Equal(t, []string{"drop 12:00:00 to 12:00:59 dropped 1", "disconnect 12:00:59 to 12:01:00"}, d.out.gaps(t))
			} else {
				require.Zero(t, target.dropped)
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
				require.Equal(t, []string{"disconnect 12:00:59 to 12:01:00"}, d.out.gaps(t))
			}
		})
	}
}

func discardSamplesBeforeAndAfterClose(t *testing.T) {
	t.Parallel()
	d, _, _ := fenceDriven(t)
	target, _, gate, pub := realCloseLinks(t, d)
	publishAudit(t, pub, "QUEUED", at("57s"))
	publishAudit(t, pub, "OVERFLOW", at("57.5s"))
	require.NoError(t, target.flush())
	d.at = at("58s")
	d.read(target, testwait.Receive(t, "the event before overflow recovery", target.events))
	publishAudit(t, pub, "RECOVERED", at("58s"))
	require.NoError(t, target.flush())
	gate.hold("DETACHED")
	publishAudit(t, pub, "DETACHED", at("58.5s"))
	testwait.Receive(t, "the frame held until local close", gate.held)
	gate.mu.Lock()
	gate.afterClose = func() { gate.parsed(t, target.conn, 4) }
	gate.mu.Unlock()
	d.pending, d.at = target, at("59s")
	d.acceptDial(t.Context(), dialled{link: target, err: io.EOF})
	require.Equal(t, 1, target.dropped, "the pre-close sample proves that the overflow episode ended")
	d.ledger.roll(at("60s"))
	require.Equal(t, []string{"12:00:00 to 12:01:00 read 2 dropped 1"}, d.out.heartbeats(t))
}

func closeBetweenStatusDrainAndCount(t *testing.T) {
	t.Parallel()
	for _, overflow := range []bool{false, true} {
		t.Run(fmt.Sprint(overflow), func(t *testing.T) {
			t.Parallel()
			d, _, _ := fenceDriven(t)
			target, _, _, pub := realCloseLinks(t, d)
			publishAudit(t, pub, "QUEUED", at("57s"))
			require.NoError(t, target.flush())
			d.at = at("59s")
			between := sync.OnceFunc(func() {
				if overflow {
					publishAudit(t, pub, "OVERFLOW", at("58s"))
					require.NoError(t, target.flush())
				}
				target.close()
			})
			d.now = func() time.Time {
				between()
				return d.at
			}
			d.countDrops(target)
			d.now = func() time.Time { return d.at }
			if overflow {
				require.Equal(t, 1, target.dropped, "the failed sample itself accounts the raced overflow")
			} else {
				require.Zero(t, target.dropped)
			}
			d.finish(target)
			d.countDrops(target)
			d.ledger.roll(at("60s"))
			if overflow {
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 1"}, d.out.heartbeats(t))
			} else {
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
			}
		})
	}
}

func discardReadsDropsAfterItsCleanupClose(t *testing.T) {
	t.Parallel()
	d, _, _ := fenceDriven(t)
	target, _, gate, pub := realCloseLinks(t, d)
	gate.overflowBeforeClose(t, target, pub)
	d.pending, d.at = target, at("59s")
	d.acceptDial(t.Context(), dialled{link: target, err: io.EOF})
	require.True(t, target.conn.IsClosed())
	require.Equal(t, 1, target.dropped, "a failed confirmation accounts an overflow between its last live count and its close")
	d.ledger.roll(at("60s"))
	require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 1"}, d.out.heartbeats(t))
}

func closeCountsItsOwnOverflow(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"current", "replacement"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			d, _, _ := fenceDriven(t)
			target, other, _, pub := realCloseLinks(t, d)
			d.current = target
			if path == "replacement" {
				d.current, d.next = other, target
			}
			publishAudit(t, pub, "W", at("58s"))
			publishAudit(t, pub, "OVERFLOW", at("58.5s"))
			require.NoError(t, target.flush())
			target.close()
			d.at = at("59s")
			if path == "replacement" {
				d.loseNext(closure{at: d.at, err: io.EOF})
			} else {
				d.lose(closure{at: d.at, err: io.EOF})
			}
			require.Equal(t, 1, target.dropped, "the reader's own handling of the close counts the overflow")
		})
	}
}

func readersOwnSubscriptionSeesAnEpisodeEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		last string
		want int
	}{
		{"the episode ended before the close", "", 1},
		{"another episode began before the close", "LATE_OVERFLOW", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := fenceDriven(t)
			url, peer := newFencePeer(t)
			peer.block()
			d.config.Servers, d.config.Token, d.buffer = []string{url}, tokenText("synthetic-token"), 1
			d.config.Timing.Ping = time.Hour
			d.at, d.dialNext, d.current.lameDuck = at("55s"), time.Time{}, true
			d.tend(t.Context())
			d.acceptsToken(t)
			d.acceptDial(t.Context(), testwait.Receive(t, "B's CONNECT before SUB", d.dialled))
			l := d.pending
			t.Cleanup(l.close)
			testwait.Receive(t, "B's pending subscription PONG", peer.subscriptionPing)
			peer.send("W", "OVERFLOW")
			peer.barrier(t)
			d.read(l, testwait.Receive(t, "the event that fills the channel", l.events))
			peer.send("RECOVERED")
			peer.barrier(t)
			d.countDrops(l)
			require.Equal(t, 1, l.dropped)
			if row.last != "" {
				peer.send(row.last)
				peer.barrier(t)
			}
			require.NoError(t, l.sub.Unsubscribe())
			if row.last == "" {
				peer.send("DETACHED")
				peer.barrier(t)
			}
			d.countDrops(l)
			require.Equal(t, row.want, l.dropped)
		})
	}
}
