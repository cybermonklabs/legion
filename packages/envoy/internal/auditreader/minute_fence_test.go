package auditreader

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	fenceCredential = "fence-credential-sentinel"
	fenceRequest    = "fence-request-sentinel"
	fenceResponse   = "fence-response-sentinel"
)

type fencePeer struct {
	mu               sync.Mutex
	conn             net.Conn
	sid              string
	blocked          bool
	waiting          int
	replies          [][]string
	terminal         []string
	ended            chan struct{}
	closeOnUnsub     bool
	closeOnPing      bool
	closeAt          time.Time
	subscriptionPing chan struct{}
	connectPing      chan struct{}
	blockConnect     bool
	silentAfterDial  bool
	ponged           chan struct{}
}

func newFencePeer(t testing.TB) (string, *fencePeer) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return "nats://" + listener.Addr().String(), serveFencePeer(t, listener.Accept, listener.Close)
}

func serveFencePeer(t testing.TB, accept func() (net.Conn, error), stop func() error) *fencePeer {
	t.Helper()
	peer := &fencePeer{ended: make(chan struct{}), connectPing: make(chan struct{}, 8), subscriptionPing: make(chan struct{}, 8), ponged: make(chan struct{}, 8)}
	t.Cleanup(func() {
		_ = stop()
		peer.mu.Lock()
		if peer.conn != nil {
			_ = peer.conn.Close()
		}
		peer.mu.Unlock()
		testwait.Receive(t, "the fence peer to stop", peer.ended)
	})
	go func() {
		defer close(peer.ended)
		conn, err := accept()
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
				if peer.sid != "" {
					select {
					case peer.subscriptionPing <- struct{}{}:
					default:
					}
				} else {
					select {
					case peer.connectPing <- struct{}{}:
					default:
					}
				}
				if peer.closeOnPing {
					_ = conn.Close()
				}
				if len(peer.replies) != 0 {
					reply := peer.replies[0]
					peer.replies = peer.replies[1:]
					for _, id := range reply {
						peer.message(id)
					}
				}
				if peer.blocked && peer.sid != "" || peer.blockConnect && peer.sid == "" {
					peer.waiting++
				} else {
					_, _ = io.WriteString(conn, "PONG\r\n")
					peer.blockConnect = peer.blockConnect || peer.silentAfterDial
				}
			case "PONG":
				select {
				case peer.ponged <- struct{}{}:
				default:
				}
			}
			peer.mu.Unlock()
		}
	}()
	return peer
}

func newFenceLink(t testing.TB, capacity int) (*link, *fencePeer) {
	t.Helper()
	url, peer := newFencePeer(t)
	return connectFenceLink(t, capacity, url, peer)
}

type fencePipeDialer struct{ conn net.Conn }

func (d fencePipeDialer) Dial(_, _ string) (net.Conn, error) { return d.conn, nil }

func newClockFenceLink(t testing.TB, capacity int) (*link, *fencePeer) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	peer := serveFencePeer(t, func() (net.Conn, error) { return server, nil }, server.Close)
	return connectFenceLink(t, capacity, "nats://127.0.0.1:4222", peer, nats.SetCustomDialer(fencePipeDialer{client}))
}

func runFenceClockInOwnProcess(t *testing.T, exercise func(testing.TB)) {
	t.Helper()
	const childCase = "AUDITREADER_FENCE_CLOCK_CASE"
	if os.Getenv(childCase) == t.Name() {
		testwait.Bubble(t, exercise)
		return
	}

	binary, err := os.Executable()
	require.NoError(t, err)
	parts := strings.Split(t.Name(), "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	args := []string{
		"-test.run=" + strings.Join(parts, "/"),
		"-test.v",
		"-test.timeout=" + flag.Lookup("test.timeout").Value.String(),
		fmt.Sprintf("-test.cpu=%d", runtime.GOMAXPROCS(0)),
	}
	if coverDir := flag.Lookup("test.gocoverdir"); coverDir != nil && coverDir.Value.String() != "" {
		args = append(args, "-test.gocoverdir="+coverDir.Value.String())
	}
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env = append(os.Environ(), "TEST_TOTAL_SHARDS=", childCase+"="+t.Name())
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	require.Contains(t, string(output), "--- PASS: "+t.Name()+" (")
}

func connectFenceLink(t testing.TB, capacity int, url string, peer *fencePeer, options ...nats.Option) (*link, *fencePeer) {
	t.Helper()
	closed := make(chan closure, 1)
	conn, err := nats.Connect(url, append(options,
		nats.UserInfo(natscred.ServiceUser, fenceCredential),
		nats.NoReconnect(), nats.PingInterval(time.Hour), nats.Timeout(2*time.Second), nats.FlusherTimeout(2*time.Second),
		nats.NoCallbacksAfterClientClose(), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}),
		nats.ClosedHandler(func(conn *nats.Conn) {
			peer.mu.Lock()
			closedAt := peer.closeAt
			peer.mu.Unlock()
			if closedAt.IsZero() {
				closedAt = at("55s")
			}
			closed <- closure{at: closedAt, err: conn.LastError()}
		}))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	events := make(chan *nats.Msg, capacity)
	sub, err := conn.ChanSubscribe("audit", events)
	require.NoError(t, err)
	status := sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
	require.NoError(t, conn.FlushTimeout(2*time.Second))
	return &link{
		conn: conn, sub: sub, status: status,
		server: conn.ConnectedServerName(), events: events, closed: closed, lame: make(chan struct{}, 1),
		started: noon, confirmed: noon, checked: noon, ids: map[string]struct{}{}, missing: map[string]struct{}{},
	}, peer
}

func (p *fencePeer) informs(t *testing.T, field string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := fmt.Fprintf(p.conn, "INFO {\"server_id\":\"fence-server\",\"max_payload\":1048576,%s}\r\n", field)
	require.NoError(t, err)
}

func (p *fencePeer) message(id string) {
	body := fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"subject":%q,"request":%q,"response":%q}`,
		id, "$JS.API.STREAM.DELETE."+id, fenceRequest, `{"type":"io.nats.jetstream.api.v1.stream_delete_response","success":true,"body":"`+fenceResponse+`"}`)
	_, _ = fmt.Fprintf(p.conn, "MSG audit %s %d\r\n%s\r\n", p.sid, len(body), body)
}

func (p *fencePeer) send(ids ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		p.message(id)
	}
}

func (p *fencePeer) sendAnswer(id, response string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	body := fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"subject":%q,"response":%q}`,
		id, "$JS.API.STREAM.DELETE."+id, response)
	_, _ = fmt.Fprintf(p.conn, "MSG audit %s %d\r\n%s\r\n", p.sid, len(body), body)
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

func (p *fencePeer) barrier(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	_, err := io.WriteString(p.conn, "PING\r\n")
	p.mu.Unlock()
	require.NoError(t, err)
	testwait.Receive(t, "the peer's preceding message prefix", p.ponged)
}

func fenceDriven(t *testing.T) (*driven, *fencePeer, *bytes.Buffer) {
	t.Helper()
	return driveFences(t, newFenceLink)
}

func driveFences(t testing.TB, open func(testing.TB, int) (*link, *fencePeer)) (*driven, *fencePeer, *bytes.Buffer) {
	t.Helper()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	log := &bytes.Buffer{}
	d := &driven{out: &written{}, at: noon}
	d.Reader = New(Config{Out: d.out, Replica: "reader-0", Makers: makers, Log: slog.New(slog.NewJSONHandler(log, nil)), Timing: Deployed()})
	d.now, d.dialNext = func() time.Time { return d.at }, at("24h")
	var peer *fencePeer
	d.current, peer = open(t, 8)
	d.ledger.reading(noon)
	return d, peer, log
}

func (d *driven) receives(t testing.TB, peer *fencePeer, clock, id string) {
	t.Helper()
	d.at = at(clock)
	peer.send(id)
	d.read(d.current, testwait.Receive(t, "the actual subscription event "+id, d.current.events))
}

func requireFenceDiagnostic(t testing.TB, log *bytes.Buffer, connection *link, ends []time.Time, phase, outcome string) {
	t.Helper()
	for _, sensitive := range []string{fenceCredential, fenceRequest, fenceResponse} {
		require.NotContains(t, log.String(), sensitive)
	}
	decoder := json.NewDecoder(bytes.NewReader(log.Bytes()))
	var got []time.Time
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
		got = append(got, diagnostic.MinuteEnd)
		require.Equal(t, connection.server, diagnostic.Server)
		require.Equal(t, connection.started, diagnostic.ConnectionStarted)
		require.Equal(t, phase, diagnostic.Phase)
		require.Equal(t, outcome, diagnostic.Outcome)
	}
	require.Equal(t, ends, got)
}

func TestEachMinuteNeedsItsOwnConnectionFence(t *testing.T) {
	t.Parallel()
	t.Run("a late count marks each undecided minute", dropHistoryMarksEachUndecidedMinuteOfALateRise)
	t.Run("failed counts preserve the attribution floor", dropHistoryKeepsTheStartOfItsIntervalAcrossAFailedCount)
	t.Run("a count includes time elapsed since the caller sample", dropSampleIncludesTimeElapsedBeforeItsCountRead)
	t.Run("a saved sample time is no later than its count", dropSampleSavesATimeNoLaterThanItsRead)
	t.Run("a clean count after a minute's end leaves the undecided minute its later drops", dropSampleAfterAMinutesEndLeavesTheMinuteItsLaterDrops)
	t.Run("successful confirmation preserves the first unsampled drop interval", func(t *testing.T) {
		for _, drop := range []bool{false, true} {
			t.Run(fmt.Sprint(drop), func(t *testing.T) {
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
				t.Cleanup(d.pending.close)
				testwait.Receive(t, "B's pending subscription PONG", peer.subscriptionPing)
				peer.send("W")
				if drop {
					peer.send("V")
				}
				peer.barrier(t)
				peer.unblock()
				made := testwait.Receive(t, "B's successful confirmation before any drop sample", d.dialled)
				require.NoError(t, made.err)
				made.confirmed = at("60.1s")
				d.at = at("60.3s")
				d.acceptDial(t.Context(), made)
				d.ledger.heartbeatFrom = noon
				d.ledger.roll(d.at)
				beats := d.out.lines(t, "heartbeat")
				require.Len(t, beats, 1)
				if drop {
					require.Positive(t, beats[0]["events_dropped"], "successful confirmation must not reset the pre-SUB lower bound")
					require.Equal(t, at("55s").Format(time.RFC3339Nano), d.out.lines(t, "gap")[0]["start"])
				} else {
					require.Zero(t, beats[0]["events_dropped"])
					require.Empty(t, d.out.gaps(t))
				}
			})
		}
	})
	t.Run("pending output reconciles the current close before its heartbeat", func(t *testing.T) {
		for _, lastRead := range []string{"50s", "59s"} {
			t.Run(lastRead, func(t *testing.T) {
				t.Parallel()
				d, currentPeer, _ := fenceDriven(t)
				d.receives(t, currentPeer, lastRead, "A_LAST")
				testwait.Receive(t, "A's setup subscription confirmation", currentPeer.subscriptionPing)
				url, pendingPeer := newFencePeer(t)
				pendingPeer.block()
				d.config.Servers, d.config.Token = []string{url}, tokenText("synthetic-token")
				d.config.Timing.Ping = time.Hour
				d.at, d.dialNext, d.current.lameDuck = at(lastRead), time.Time{}, true
				d.tend(t.Context())
				d.acceptsToken(t)
				d.acceptDial(t.Context(), testwait.Receive(t, "B's CONNECT", d.dialled))
				t.Cleanup(d.pending.close)
				testwait.Receive(t, "B's pending confirmation", pendingPeer.subscriptionPing)
				var clock atomic.Int64
				clock.Store(at("60s").UnixNano())
				d.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
				currentPeer.block()
				d.ledger.out = advancingOutput{written: d.out, before: func() {
					clock.Store(at("61s").UnixNano())
					currentPeer.mu.Lock()
					currentPeer.closeAt = at("61s")
					err := currentPeer.conn.Close()
					currentPeer.mu.Unlock()
					require.NoError(t, err)
					closed := testwait.Receive(t, "A's close queued during pending output", d.current.closed)
					d.current.closed <- closed
					d.ledger.out = d.out
				}}
				rolled := make(chan struct{})
				go func() {
					d.ledger.roll(at("60.3s"))
					close(rolled)
				}()
				testwait.Receive(t, "A's post-end PING with its PONG held in transit", currentPeer.subscriptionPing)
				clock.Store(at("60.2s").UnixNano())
				pendingPeer.send("B_UNIQUE")
				pendingPeer.barrier(t)
				clock.Store(at("60.3s").UnixNano())
				currentPeer.unblock()
				testwait.Receive(t, "the minute decision after pending output", rolled)
				var order []string
				for text := range strings.Lines(d.out.String()) {
					var line struct {
						Kind       string
						Start, End time.Time
					}
					require.NoError(t, json.Unmarshal([]byte(text), &line))
					if line.Kind == kindGap || line.Kind == kindHeartbeat {
						order = append(order, line.Kind+" "+line.Start.Format("15:04:05")+" to "+line.End.Format("15:04:05"))
					}
				}
				if lastRead == "50s" {
					require.Equal(t, []string{"gap 12:00:50 to 12:01:00", "heartbeat 12:00:00 to 12:01:00"}, order)
				} else {
					require.Equal(t, []string{"heartbeat 12:00:00 to 12:01:00"}, order, "a future-only gap does not hold the earlier heartbeat")
				}
				require.NoError(t, d.ledger.err)
			})
		}
	})
	t.Run("pending qualification survives deferred successful confirmation", func(t *testing.T) {
		for _, mode := range []string{"settled readable", "unsettled", "unreadable", "failed confirmation", "closed consumption"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				d, currentPeer, log := fenceDriven(t)
				url, pendingPeer := newFencePeer(t)
				pendingPeer.block()
				d.config.Servers, d.config.Token = []string{url}, tokenText("synthetic-token")
				d.config.Timing.Ping = time.Hour
				d.at, d.dialNext, d.current.lameDuck = at("55s"), time.Time{}, true
				d.tend(t.Context())
				d.acceptsToken(t)
				d.acceptDial(t.Context(), testwait.Receive(t, "B's CONNECT result", d.dialled))
				pending := d.pending
				t.Cleanup(pending.close)
				testwait.Receive(t, "B's subscription before confirmation", pendingPeer.subscriptionPing)
				var made dialled
				currentPeer.send("W")
				msg := testwait.Receive(t, "A's write that blocks output", d.current.events)
				d.ledger.out = advancingOutput{written: d.out, before: func() {
					if mode != "failed confirmation" {
						pendingPeer.unblock()
						made = testwait.Receive(t, "B's completed confirmation while output waits", d.dialled)
						require.NoError(t, made.err)
						made.confirmed = at("57.2s")
						if mode == "unsettled" {
							made.confirmed = at("59.2s")
						}
					}
					currentPeer.send("X")
					require.NoError(t, d.current.flush())
					if mode == "unreadable" {
						pendingPeer.sendAnswer("X", `{}`)
					} else {
						pendingPeer.send("X")
					}
					pendingPeer.barrier(t)
					if mode == "closed consumption" {
						pending.close()
					}
					d.at = at("60.2s")
				}}
				d.at = at("57s")
				d.read(d.current, msg)
				d.ledger.out = d.out
				d.resume()
				require.Equal(t, 1, pending.taken, "consume X while confirmation has not been applied")
				if mode == "failed confirmation" {
					pendingPeer.mu.Lock()
					err := pendingPeer.conn.Close()
					pendingPeer.mu.Unlock()
					require.NoError(t, err)
					made = testwait.Receive(t, "B's failed confirmation after live consumption", d.dialled)
					require.Error(t, made.err)
				}
				d.at = at("60.3s")
				d.acceptDial(t.Context(), made)
				require.NotContains(t, log.String(), `"minute_end"`, "a connection that is not current owes no proof")
				currentPeer.mu.Lock()
				currentPeer.closeAt = at("61s")
				err := currentPeer.conn.Close()
				currentPeer.mu.Unlock()
				require.NoError(t, err)
				closed := testwait.Receive(t, "A's independent close before comparison completes", d.current.closed)
				d.at = at("61s")
				d.lose(closed)
				d.resume()
				if mode == "settled readable" {
					require.Same(t, pending, d.current)
					require.Equal(t, at("60.2s"), pending.qualified)
					require.Equal(t, at("61s"), pending.earned, "qualification does not backdate promotion")
					require.True(t, d.ledger.isReading(), "quiet B needs no later event to retain its consumed qualification")
				} else {
					require.True(t, pending.qualified.IsZero())
					require.False(t, d.ledger.isReading())
				}
				require.NoError(t, d.ledger.err)
			})
		}
	})
	t.Run("subscription delivery is accounted before confirmation", func(t *testing.T) {
		for _, outcome := range []string{"success drop", "success no drop", "failure drop", "stop pending"} {
			t.Run(outcome, func(t *testing.T) {
				t.Parallel()
				d, _, _ := fenceDriven(t)
				url, pendingPeer := newFencePeer(t)
				pendingPeer.block()
				d.config.Servers, d.config.Token, d.buffer = []string{url}, tokenText("synthetic-token"), 1
				var clock atomic.Int64
				clock.Store(at("55s").UnixNano())
				d.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
				d.ledger.counting, d.ledger.heartbeatFrom = noon, noon
				d.ledger.readingSince, d.current.earned, d.current.currentSince = noon, noon, noon
				d.ledger.eventsRead, d.ledger.lastRead = 1, at("55s")
				d.dialNext, d.current.lameDuck = time.Time{}, true
				d.config.Timing.Ping = time.Hour
				out := &output{}
				d.config.Out, d.ledger.out = out, out
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- d.Run(ctx) }()
				t.Cleanup(cancel)
				testwait.Receive(t, "B's held subscription confirmation", pendingPeer.subscriptionPing)
				pendingPeer.send("W")
				if outcome != "success no drop" {
					pendingPeer.send("V")
				}
				pendingPeer.barrier(t)
				if outcome == "stop pending" {
					clock.Store(at("59s").UnixNano())
					cancel()
				} else {
					clock.Store(at("61s").UnixNano())
					if outcome == "failure drop" {
						pendingPeer.mu.Lock()
						err := pendingPeer.conn.Close()
						pendingPeer.mu.Unlock()
						require.NoError(t, err)
					}
					testwait.Until(t, "the affected minute's heartbeat", func() ([]line, bool) {
						beats := out.lines(t, "heartbeat")
						return beats, len(beats) != 0
					})
					beats := out.lines(t, "heartbeat")
					if outcome == "success no drop" {
						require.Zero(t, beats[0].EventsDropped)
					} else {
						require.Positive(t, beats[0].EventsDropped, "account B's preconfirmation drop before deciding its minute")
					}
					if outcome != "failure drop" {
						pendingPeer.unblock()
						pendingPeer.send("AFTER_CONFIRM")
						testwait.Until(t, "B to read after successful confirmation", func() ([]line, bool) {
							writes := out.lines(t, "write")
							return writes, len(writes) == 2
						})
					}
					cancel()
				}
				require.NoError(t, testwait.Receive(t, "stop with B's confirmation outcome", done))
				require.Nil(t, d.pending)
				if outcome == "failure drop" || outcome == "stop pending" {
					require.Nil(t, d.next, "a subscription without confirmation is not adopted")
					testwait.Receive(t, "B's connection to close", pendingPeer.ended)
				}
				writes := out.lines(t, "write")
				wantWrites := 2
				if outcome == "failure drop" || outcome == "stop pending" {
					wantWrites = 1
				}
				require.Len(t, writes, wantWrites, "B's available W must survive confirmation success, failure and pending stop")
				require.Equal(t, "W", writes[0].EventID)
				beats := out.lines(t, "heartbeat")
				if outcome == "stop pending" {
					require.Empty(t, beats, "stop cannot advance its cutoff")
				} else {
					require.Len(t, beats, 1)
					require.Equal(t, noon, beats[0].Start)
					if outcome == "success no drop" {
						require.Zero(t, beats[0].EventsDropped)
					} else {
						require.Positive(t, beats[0].EventsDropped)
					}
				}
				gaps := out.lines(t, "gap")
				for _, gap := range gaps {
					require.Equal(t, causeDrop, gap.Cause, "an incomplete replacement invents no disconnect")
				}
				if outcome == "success no drop" {
					require.Empty(t, gaps)
				} else {
					require.NotEmpty(t, gaps)
					require.Equal(t, at("55s"), gaps[0].Start, "keep the lower bound from before SUB, not confirmation")
				}
			})
		}
	})
	t.Run("pending subscriptions account losses before adoption", func(t *testing.T) {
		for _, mode := range []string{"drop", "no drop", "cancel pending"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				d := drive(t)
				d.config.Servers, d.config.Token, d.buffer = []string{d.url}, tokenText("test-token"), 1
				before := d.link(t, "0s")
				require.NoError(t, before.sub.Unsubscribe())
				before.events = make(chan *nats.Msg, 1)
				var err error
				before.sub, err = before.conn.ChanSubscribe("$JS.EVENT.ADVISORY.API", before.events)
				require.NoError(t, err)
				before.status = before.sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
				require.NoError(t, before.flush())
				d.current = before
				d.reads(before, "3s", "INITIAL")
				d.ledger.heartbeatFrom = noon
				d.at, d.dialNext, before.lameDuck = at("55s"), time.Time{}, true
				d.tend(t.Context())
				d.acceptsToken(t)
				made := d.confirmedDial(t)
				after := made.link
				t.Cleanup(after.close)
				after.started, after.checked, made.confirmed = at("55s"), at("55s"), at("55s")
				require.NoError(t, before.conn.Publish("$JS.EVENT.ADVISORY.API", audited("W", "$JS.API.STREAM.DELETE.W").Data))
				require.NoError(t, after.flush())
				first := testwait.Receive(t, "W on the current subscription", before.events)
				d.ledger.out = advancingOutput{written: d.out, before: func() {
					d.at = at("59s")
					if mode != "no drop" {
						require.NoError(t, before.conn.Publish("$JS.EVENT.ADVISORY.API", audited("V", "$JS.API.STREAM.DELETE.V").Data))
						require.NoError(t, before.flush())
						require.NoError(t, after.flush())
						dropped, err := after.sub.Dropped()
						require.NoError(t, err)
						require.Equal(t, 1, dropped)
						require.Len(t, before.events, 1)
					}
					d.at = at("61s")
				}}
				d.at = at("56s")
				d.read(before, first)
				d.ledger.out = d.out
				if mode == "cancel pending" {
					require.NoError(t, d.stop())
					require.True(t, after.conn.IsClosed())
					require.True(t, after.qualified.IsZero(), "disposal cannot qualify a pending link")
				} else {
					d.resume()
				}
				beats := d.out.lines(t, "heartbeat")
				require.Len(t, beats, 1)
				if mode == "no drop" {
					require.Equal(t, float64(0), beats[0]["events_dropped"])
					require.Empty(t, d.out.gaps(t))
				} else {
					require.Positive(t, beats[0]["events_dropped"])
					gaps := d.out.lines(t, "gap")
					require.NotEmpty(t, gaps)
					require.Equal(t, at("55s").Format(time.RFC3339Nano), gaps[0]["start"])
					require.Equal(t, at("60s").Format(time.RFC3339Nano), gaps[0]["end"])
					for _, gap := range gaps {
						require.Equal(t, causeDrop, gap["cause"])
					}
					require.Error(t, d.ledger.ready(d.at))
				}
				if mode != "no drop" {
					require.Equal(t, 1, after.taken, "account W from the confirmed pending subscription")
				}
			})
		}
	})
	t.Run("an unreadable answer cannot qualify before a readable successor", func(t *testing.T) {
		for _, start := range []string{"startup", "reconnect"} {
			t.Run(start, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				if start == "startup" {
					d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
				} else {
					d.receives(t, peer, "10s", "BEFORE_GAP")
					old := d.current
					d.at = at("20s")
					d.lose(closure{at: d.at, err: io.EOF})
					old.close()
					d.current, peer = newFenceLink(t, 8)
					d.current.started, d.current.confirmed, d.current.checked, d.current.currentSince = at("25s"), at("25s"), at("25s"), at("25s")
				}
				replacement, nextPeer := newFenceLink(t, 8)
				replacement.started, replacement.confirmed, replacement.checked = at("25s"), at("25s"), at("25s")
				d.at = at("25s")
				d.adopt(dialled{link: replacement})
				d.at = at("30s")
				peer.sendAnswer("SHARED_UNREADABLE", `{}`)
				d.read(d.current, testwait.Receive(t, "the current connection's unreadable answer", d.current.events))
				d.resume()
				nextPeer.sendAnswer("SHARED_UNREADABLE", `{}`)
				d.read(replacement, testwait.Receive(t, "the replacement's same unreadable answer", replacement.events))
				assert.Equal(t, 1, d.current.taken)
				assert.Equal(t, 1, replacement.taken)
				assert.Equal(t, at("30s"), d.current.lastEvent)
				assert.Equal(t, at("30s"), replacement.lastEvent)
				assert.True(t, replacement.shared)
				assert.Empty(t, replacement.missing)
				assert.Contains(t, replacement.ids, "SHARED_UNREADABLE")
				assert.True(t, d.current.qualified.IsZero())
				assert.True(t, d.current.earned.IsZero())
				assert.True(t, replacement.qualified.IsZero())
				assert.False(t, d.ledger.isReading())
				if start == "startup" {
					assert.True(t, d.ledger.heartbeatFrom.IsZero())
				} else {
					assert.Equal(t, at("10s"), d.ledger.lostSince)
				}
				d.at = at("60s")
				d.ledger.roll(d.at)
				if start == "startup" {
					assert.Empty(t, d.out.heartbeats(t))
				} else {
					assert.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 1"}, d.out.heartbeats(t))
				}
				d.receives(t, peer, "70s", "READABLE_SUCCESSOR")
				d.resume()
				assert.Equal(t, at("70s"), d.current.qualified)
				assert.Equal(t, at("70s"), d.current.earned)
				assert.Equal(t, at("70s"), d.ledger.readingSince)
				if start == "startup" {
					assert.Equal(t, at("120s"), d.ledger.heartbeatFrom)
				}
				d.at = at("120s")
				d.ledger.roll(d.at)
				assert.Error(t, d.ledger.ready(d.at))
				d.receives(t, peer, "130s", "WHOLE_READABLE_MINUTE")
				d.at = at("180s")
				d.ledger.roll(d.at)
				wantHeartbeats := []string{"12:02:00 to 12:03:00 read 1 dropped 0"}
				wantGaps := []string{"undecoded 12:00:30 to 12:00:30 dropped 1"}
				wantWrites := 2
				if start == "reconnect" {
					wantHeartbeats = append([]string{
						"12:00:00 to 12:01:00 read 1 dropped 1",
						"12:01:00 to 12:02:00 read 1 dropped 0",
					}, wantHeartbeats...)
					wantGaps = []string{
						"disconnect 12:00:10 to 12:01:00",
						"undecoded 12:00:10 to 12:00:30 dropped 1",
						"disconnect 12:01:00 to 12:01:10",
					}
					wantWrites = 3
				}
				assert.Equal(t, wantHeartbeats, d.out.heartbeats(t))
				assert.Equal(t, wantGaps, d.out.gaps(t))
				assert.Len(t, d.out.lines(t, "write"), wantWrites)
				assert.NoError(t, d.ledger.ready(d.at))
				assert.NotContains(t, log.String(), `"minute_end"`)
			})
		}
	})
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
	t.Run("events taken only by fences start whole minute coverage", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
		for _, row := range []struct {
			clock string
			id    string
		}{
			{"60.1s", "FIRST_FENCE"},
			{"120.1s", "NEXT_FENCE"},
			{"180.1s", "WHOLE_MINUTE"},
		} {
			peer.mu.Lock()
			peer.replies = [][]string{{row.id}}
			peer.mu.Unlock()
			d.at = at(row.clock)
			d.tend(t.Context())
			require.False(t, d.current.qualified.IsZero())
			require.True(t, d.ledger.isReading())
			if row.clock != "180.1s" {
				require.Error(t, d.ledger.ready(d.at))
			}
		}
		require.Equal(t, []string{"12:02:00 to 12:03:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.Len(t, d.out.lines(t, "write"), 3)
		require.NoError(t, d.ledger.ready(d.at))
		require.Empty(t, d.out.gaps(t))
		require.Empty(t, log.String())
	})
	t.Run("blocked first qualifying consumption keeps its original epoch", func(t *testing.T) {
		for _, mode := range []string{"ordinary write", "fence INFO before write"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
				qualified, heartbeatFrom := at("59s"), at("60s")
				if mode == "fence INFO before write" {
					qualified, heartbeatFrom = at("60.1s"), at("120s")
					d.current.events <- audited("FIRST_INFO", "$JS.API.INFO")
				}
				peer.send("FIRST_WRITE")
				require.NoError(t, d.current.flush())
				d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("121s") }}
				d.at = qualified
				if mode == "ordinary write" {
					d.read(d.current, testwait.Receive(t, "the first qualifying write", d.current.events))
					d.resume()
				} else {
					d.tend(t.Context())
				}
				d.ledger.out = d.out
				assert.Equal(t, qualified, d.ledger.readingSince)
				assert.Equal(t, heartbeatFrom, d.ledger.heartbeatFrom)
				assert.Error(t, d.ledger.ready(d.at))
				d.receives(t, peer, "130s", "LATER_POSITIVE_MINUTE")
				d.at = at("180s")
				d.tend(t.Context())
				want := []string{"12:02:00 to 12:03:00 read 1 dropped 0"}
				if mode == "ordinary write" {
					want = append([]string{"12:01:00 to 12:02:00 read 0 dropped 0"}, want...)
				}
				assert.Equal(t, want, d.out.heartbeats(t))
				assert.NoError(t, d.ledger.ready(d.at))
				assert.Len(t, d.out.lines(t, "write"), 2)
				assert.Empty(t, d.out.gaps(t))
				assert.Empty(t, log.String())
			})
		}
	})
	t.Run("earned live qualification survives close during blocked output", func(t *testing.T) {
		for _, start := range []string{"startup", "reconnect"} {
			for _, path := range []string{"select", "fence"} {
				t.Run(start+"/"+path, func(t *testing.T) {
					t.Parallel()
					d, peer, log := fenceDriven(t)
					if path == "fence" {
						d.ledger.minute = 30 * time.Second
					}
					if start == "startup" {
						d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
					} else {
						d.receives(t, peer, "10s", "BEFORE_GAP")
						old := d.current
						d.at = at("20s")
						d.lose(closure{at: d.at, err: io.EOF})
						old.close()
						d.current, peer = newFenceLink(t, 8)
						d.current.started, d.current.confirmed, d.current.checked, d.current.currentSince = at("25s"), at("25s"), at("25s"), at("25s")
					}
					current := d.current
					peer.send("QUALIFIED_WHILE_LIVE")
					require.NoError(t, current.flush())
					closedDuringOutput := false
					d.ledger.out = advancingOutput{written: d.out, before: func() {
						if closedDuringOutput {
							return
						}
						closedDuringOutput = true
						require.Equal(t, at("30s"), current.qualified)
						require.False(t, current.conn.IsClosed())
						peer.mu.Lock()
						err := peer.conn.Close()
						peer.mu.Unlock()
						require.NoError(t, err)
						closed := testwait.Receive(t, "the qualified current connection's close during output", current.closed)
						closed.at = at("33s")
						current.closed <- closed
						d.at = at("40s")
					}}
					d.at = at("30s")
					if path == "select" {
						d.read(current, testwait.Receive(t, "the live current connection's qualifying event", current.events))
						d.resume()
					} else {
						d.ledger.roll(d.at)
					}
					d.ledger.out = d.out
					assert.True(t, closedDuringOutput)
					assert.Nil(t, d.current)
					assert.Equal(t, at("30s"), d.ledger.readingSince)
					assert.Equal(t, at("33s"), d.ledger.lostSince)
					assert.Error(t, d.ledger.ready(d.at))
					wantHeartbeatFrom := noon
					if start == "startup" {
						wantHeartbeatFrom = at("60s")
						if path == "fence" {
							wantHeartbeatFrom = at("30s")
						}
					}
					assert.Equal(t, wantHeartbeatFrom, d.ledger.heartbeatFrom)
					d.at = at("120s")
					d.ledger.roll(d.at)
					var gaps, heartbeats []string
					if start == "reconnect" {
						gaps = append(gaps, "disconnect 12:00:10 to 12:00:30")
					}
					if path == "fence" {
						gaps = append(gaps,
							"disconnect 12:00:33 to 12:01:00",
							"disconnect 12:01:00 to 12:01:30",
							"disconnect 12:01:30 to 12:02:00")
						if start == "reconnect" {
							heartbeats = append(heartbeats, "12:00:00 to 12:00:30 read 2 dropped 0")
						}
						heartbeats = append(heartbeats,
							"12:00:30 to 12:01:00 read 0 dropped 0",
							"12:01:00 to 12:01:30 read 0 dropped 0",
							"12:01:30 to 12:02:00 read 0 dropped 0")
					} else {
						gaps = append(gaps,
							"disconnect 12:00:33 to 12:01:00",
							"disconnect 12:01:00 to 12:02:00")
						if start == "reconnect" {
							heartbeats = append(heartbeats, "12:00:00 to 12:01:00 read 2 dropped 0")
						}
						heartbeats = append(heartbeats, "12:01:00 to 12:02:00 read 0 dropped 0")
					}
					assert.Equal(t, gaps, d.out.gaps(t))
					assert.Equal(t, heartbeats, d.out.heartbeats(t))
					assert.Less(t, strings.Index(d.out.String(), `"event_id":"QUALIFIED_WHILE_LIVE"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
					assert.NotContains(t, log.String(), `"minute_end"`)
				})
			}
		}
	})
	t.Run("a queued event consumed after independent close cannot qualify", func(t *testing.T) {
		for _, start := range []string{"startup", "reconnect"} {
			for _, path := range []string{"select", "fence"} {
				t.Run(start+"/"+path, func(t *testing.T) {
					t.Parallel()
					d, peer, log := fenceDriven(t)
					if start == "startup" {
						d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
					} else {
						d.receives(t, peer, "10s", "BEFORE_GAP")
						old := d.current
						d.at = at("20s")
						d.lose(closure{at: d.at, err: io.EOF})
						old.close()
						d.current, peer = newFenceLink(t, 8)
						d.current.started, d.current.confirmed, d.current.checked, d.current.currentSince = at("25s"), at("25s"), at("25s"), at("25s")
					}
					current := d.current
					peer.send("QUEUED_BEFORE_CLOSE")
					require.NoError(t, current.flush())
					peer.mu.Lock()
					err := peer.conn.Close()
					peer.mu.Unlock()
					require.NoError(t, err)
					closed := testwait.Receive(t, "the independent close before qualifying consumption", current.closed)
					closed.at = at("29s")
					current.closed <- closed
					d.at = at("30s")
					if path == "select" {
						d.read(current, testwait.Receive(t, "the event first consumed after close", current.events))
						d.resume()
					} else {
						d.at = at("60s")
						d.ledger.roll(d.at)
					}
					d.at = at("120s")
					d.ledger.roll(d.at)
					assert.Nil(t, d.current)
					assert.False(t, d.ledger.isReading())
					assert.Error(t, d.ledger.ready(d.at))
					if start == "startup" {
						assert.True(t, d.ledger.heartbeatFrom.IsZero())
						assert.Empty(t, d.out.heartbeats(t))
						assert.Empty(t, d.out.gaps(t))
					} else {
						assert.Equal(t, []string{
							"disconnect 12:00:10 to 12:01:00",
							"disconnect 12:01:00 to 12:02:00",
						}, d.out.gaps(t))
						assert.Equal(t, []string{
							"12:00:00 to 12:01:00 read 2 dropped 0",
							"12:01:00 to 12:02:00 read 0 dropped 0",
						}, d.out.heartbeats(t))
					}
					assert.NotContains(t, log.String(), `"minute_end"`)
				})
			}
		}
	})
	t.Run("qualifying consumption keeps its entry liveness through decode", func(t *testing.T) {
		for _, start := range []string{"startup", "reconnect"} {
			for _, state := range []string{"live at entry", "closed before entry"} {
				t.Run(start+"/"+state, func(t *testing.T) {
					t.Parallel()
					d, peer, log := fenceDriven(t)
					if start == "startup" {
						d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
					} else {
						d.receives(t, peer, "10s", "BEFORE_GAP")
						old := d.current
						d.at = at("20s")
						d.lose(closure{at: d.at, err: io.EOF})
						old.close()
						d.current, peer = newFenceLink(t, 8)
						d.current.started, d.current.confirmed, d.current.checked, d.current.currentSince = at("25s"), at("25s"), at("25s"), at("25s")
					}
					current := d.current
					peer.send("CONSUMED_VALID_EVENT")
					require.NoError(t, current.flush())
					msg := testwait.Receive(t, "the valid settled event at the consumption boundary", current.events)
					closeCurrent := func() {
						peer.mu.Lock()
						peer.closeAt = at("31s")
						err := peer.conn.Close()
						peer.mu.Unlock()
						require.NoError(t, err)
						closed := testwait.Receive(t, "the independent close at the decode boundary", current.closed)
						current.closed <- closed
					}
					closedAtClock := false
					d.at = at("30s")
					if state == "closed before entry" {
						closeCurrent()
					}
					d.now = func() time.Time {
						if state == "live at entry" && !closedAtClock {
							require.False(t, current.conn.IsClosed())
							require.Empty(t, current.closed)
							closedAtClock = true
							closeCurrent()
						}
						return d.at
					}
					d.read(current, msg)
					d.now = func() time.Time { return d.at }
					d.resume()
					assert.Equal(t, state == "live at entry", closedAtClock)
					assert.Nil(t, d.current)
					assert.Equal(t, 1, current.taken)
					if state == "live at entry" {
						assert.Equal(t, at("30s"), current.earned)
					} else {
						assert.True(t, current.earned.IsZero())
					}
					d.at = at("120s")
					d.ledger.roll(d.at)
					var gaps, heartbeats []string
					if state == "live at entry" {
						if start == "startup" {
							assert.Equal(t, at("60s"), d.ledger.heartbeatFrom)
						} else {
							gaps = append(gaps, "disconnect 12:00:10 to 12:00:30")
							heartbeats = append(heartbeats, "12:00:00 to 12:01:00 read 2 dropped 0")
						}
						gaps = append(gaps,
							"disconnect 12:00:31 to 12:01:00",
							"disconnect 12:01:00 to 12:02:00")
						heartbeats = append(heartbeats, "12:01:00 to 12:02:00 read 0 dropped 0")
					} else if start == "startup" {
						assert.True(t, d.ledger.heartbeatFrom.IsZero())
					} else {
						gaps = []string{
							"disconnect 12:00:10 to 12:01:00",
							"disconnect 12:01:00 to 12:02:00",
						}
						heartbeats = []string{
							"12:00:00 to 12:01:00 read 2 dropped 0",
							"12:01:00 to 12:02:00 read 0 dropped 0",
						}
					}
					assert.Equal(t, gaps, d.out.gaps(t))
					assert.Equal(t, heartbeats, d.out.heartbeats(t))
					assert.Len(t, d.out.lines(t, "write"), 1+map[string]int{"startup": 0, "reconnect": 1}[start])
					assert.Error(t, d.ledger.ready(d.at))
					assert.NotContains(t, log.String(), `"minute_end"`)
				})
			}
		}
	})
	t.Run("catchup preserves two disposed generations earned intervals", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "10s", "BEFORE_GAP")
		old := d.current
		d.at = at("20s")
		d.lose(closure{at: d.at, err: io.EOF})
		old.close()
		first, firstPeer := newFenceLink(t, 8)
		first.started, first.confirmed, first.checked = at("25s"), at("25s"), at("25s")
		d.at = at("25s")
		d.adopt(dialled{link: first})
		second, secondPeer := newFenceLink(t, 8)
		second.started, second.confirmed, second.checked = at("26s"), at("26s"), at("26s")
		d.at = at("26s")
		d.adopt(dialled{link: second})
		d.at = at("70s")
		firstPeer.send("FIRST_EARNED")
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			d.at = at("130s")
			firstPeer.mu.Lock()
			err := firstPeer.conn.Close()
			firstPeer.mu.Unlock()
			require.NoError(t, err)
			closed := testwait.Receive(t, "the first generation's close during blocked output", first.closed)
			closed.at = at("73s")
			first.closed <- closed
		}}
		d.read(first, testwait.Receive(t, "the first current generation's qualifying event", first.events))
		d.ledger.out = d.out
		d.lose(testwait.Receive(t, "the first pending generation's close", first.closed))
		require.Same(t, second, d.current)
		d.at = at("131s")
		secondPeer.send("SECOND_EARNED")
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			secondPeer.mu.Lock()
			err := secondPeer.conn.Close()
			secondPeer.mu.Unlock()
			require.NoError(t, err)
			closed := testwait.Receive(t, "the second generation's close during blocked output", second.closed)
			closed.at = at("134s")
			second.closed <- closed
			d.at = at("140s")
		}}
		d.read(second, testwait.Receive(t, "the second current generation's qualifying event", second.events))
		d.ledger.out = d.out
		d.lose(testwait.Receive(t, "the second pending generation's close", second.closed))
		d.at = at("180s")
		d.ledger.roll(d.at)
		assert.Nil(t, d.current)
		assert.Equal(t, at("131s"), d.ledger.readingSince)
		assert.Equal(t, []string{
			"disconnect 12:00:10 to 12:01:00",
			"disconnect 12:01:00 to 12:01:10",
			"disconnect 12:01:13 to 12:02:00",
			"disconnect 12:02:00 to 12:02:11",
			"disconnect 12:02:14 to 12:03:00",
		}, d.out.gaps(t))
		assert.Equal(t, []string{
			"12:00:00 to 12:01:00 read 3 dropped 0",
			"12:01:00 to 12:02:00 read 0 dropped 0",
			"12:02:00 to 12:03:00 read 0 dropped 0",
		}, d.out.heartbeats(t))
		assert.Error(t, d.ledger.ready(d.at))
		assert.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("promotion cannot backdate a blocked replacement epoch or its gap end", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "3s", "OLD")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.started, replacement.confirmed, replacement.checked = at("50s"), at("50s"), at("50s")
		d.adopt(dialled{link: replacement})
		d.at = at("53s")
		nextPeer.send("QUALIFYING_REPLACEMENT")
		d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("121s") }}
		d.read(replacement, testwait.Receive(t, "the replacement's blocked qualifying write", replacement.events))
		d.ledger.out = d.out
		d.current.closed <- closure{at: at("55s"), err: io.EOF}
		d.tend(t.Context())
		assert.Same(t, replacement, d.current)
		assert.Equal(t, at("121s"), d.ledger.readingSince)
		assert.Equal(t, []string{
			"disconnect 12:00:03 to 12:01:00",
			"disconnect 12:01:00 to 12:02:00",
			"disconnect 12:02:00 to 12:02:01",
		}, d.out.gaps(t))
		assert.Error(t, d.ledger.ready(d.at))
		d.receives(t, nextPeer, "130s", "PARTIAL_MINUTE")
		d.at = at("180s")
		d.tend(t.Context())
		assert.Error(t, d.ledger.ready(d.at))
		d.receives(t, nextPeer, "190s", "WHOLE_MINUTE")
		d.at = at("240s")
		d.tend(t.Context())
		assert.NoError(t, d.ledger.ready(d.at))
		assert.Equal(t, []string{
			"12:00:00 to 12:01:00 read 2 dropped 0",
			"12:01:00 to 12:02:00 read 0 dropped 0",
			"12:02:00 to 12:03:00 read 1 dropped 0",
			"12:03:00 to 12:04:00 read 1 dropped 0",
		}, d.out.heartbeats(t))
		assert.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("a reconnect qualifies before a write blocked within its minute", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "10s", "BEFORE_GAP")
		d.at = at("20s")
		d.lose(closure{at: d.at, err: io.EOF})
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.started, replacement.confirmed, replacement.checked = at("25s"), at("25s"), at("25s")
		d.adopt(dialled{link: replacement})
		d.at = at("30s")
		nextPeer.send("FIRST_RECONNECTED_WRITE")
		d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("40s") }}
		d.read(d.current, testwait.Receive(t, "the reconnect's first qualifying write", d.current.events))
		d.resume()
		d.ledger.out = d.out
		assert.Equal(t, at("30s"), d.ledger.readingSince)
		assert.Equal(t, []string{"disconnect 12:00:10 to 12:00:30"}, d.out.gaps(t))
		assert.Error(t, d.ledger.ready(d.at))
		d.at = at("60s")
		d.tend(t.Context())
		d.receives(t, nextPeer, "70s", "LATER_WHOLE_MINUTE")
		d.at = at("120s")
		d.tend(t.Context())
		assert.Equal(t, []string{
			"12:00:00 to 12:01:00 read 2 dropped 0",
			"12:01:00 to 12:02:00 read 1 dropped 0",
		}, d.out.heartbeats(t))
		assert.NoError(t, d.ledger.ready(d.at))
		assert.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("a promoted reading replacement ends the gap before its next event", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "3s", "OLD")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.started, replacement.confirmed = at("50s"), at("50s")
		d.adopt(dialled{link: replacement})
		d.at = at("53s")
		nextPeer.send("ALREADY_READING")
		d.read(replacement, testwait.Receive(t, "the replacement's qualifying event", replacement.events))
		peer.mu.Lock()
		err := peer.conn.Close()
		peer.mu.Unlock()
		require.NoError(t, err)
		closed := testwait.Receive(t, "the old connection's independent close", d.current.closed)
		d.at = at("55s")
		closed.at = d.at
		d.lose(closed)
		d.tend(t.Context())
		require.Same(t, replacement, d.current)
		require.Equal(t, []string{"disconnect 12:00:03 to 12:00:55"}, d.out.gaps(t))
		require.Error(t, d.ledger.ready(d.at))
		d.at = at("60s")
		d.tend(t.Context())
		d.receives(t, nextPeer, "61s", "LATER_MINUTE")
		d.at = at("120s")
		d.tend(t.Context())
		require.Equal(t, []string{
			"12:00:00 to 12:01:00 read 2 dropped 0",
			"12:01:00 to 12:02:00 read 1 dropped 0",
		}, d.out.heartbeats(t))
		require.NoError(t, d.ledger.ready(d.at))
		require.NotContains(t, log.String(), `"minute_end"`)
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
				requireFenceDiagnostic(t, log, d.current, []time.Time{at("60s")}, "minute", "timeout")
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
		requireFenceDiagnostic(t, log, d.current, []time.Time{at("60s")}, "minute", "timeout")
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
		requireFenceDiagnostic(t, log, d.current, []time.Time{at("120s")}, "minute", "timeout")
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
	t.Run("timestamped catchup belongs to the oldest undecided minute", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "EARLY")
		for _, row := range []struct {
			id    string
			stamp time.Time
		}{
			{"OLD_TIMESTAMP", at("-60s")},
			{"ENDED_TIMESTAMP", at("90s")},
			{"FUTURE_TIMESTAMP", at("300s")},
		} {
			body := fmt.Sprintf(`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"timestamp":%q,"subject":%q,"response":%q}`,
				row.id, row.stamp.Format(time.RFC3339Nano), "$JS.API.STREAM.DELETE."+row.id,
				`{"type":"io.nats.jetstream.api.v1.stream_delete_response","success":true}`)
			peer.mu.Lock()
			_, err := fmt.Fprintf(peer.conn, "MSG audit %s %d\r\n%s\r\n", peer.sid, len(body), body)
			peer.mu.Unlock()
			require.NoError(t, err)
		}
		require.NoError(t, d.current.conn.FlushTimeout(2*time.Second))
		require.Len(t, d.current.events, 3)
		require.Equal(t, 1, d.current.taken)
		d.at = at("190s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{
			"12:00:00 to 12:01:00 read 4 dropped 0",
			"12:01:00 to 12:02:00 read 0 dropped 0",
			"12:02:00 to 12:03:00 read 0 dropped 0",
		}, d.out.heartbeats(t))
		writes := d.out.lines(t, "write")
		require.Len(t, writes, 4)
		require.Equal(t, []any{"EARLY", "OLD_TIMESTAMP", "ENDED_TIMESTAMP", "FUTURE_TIMESTAMP"},
			[]any{writes[0]["event_id"], writes[1]["event_id"], writes[2]["event_id"], writes[3]["event_id"]})
		require.Equal(t, at("-60s").Format(time.RFC3339Nano), writes[1]["event_time"])
		require.Equal(t, at("90s").Format(time.RFC3339Nano), writes[2]["event_time"])
		require.Equal(t, at("300s").Format(time.RFC3339Nano), writes[3]["event_time"])
		require.Less(t, strings.Index(d.out.String(), `"event_id":"FUTURE_TIMESTAMP"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
		require.Empty(t, d.out.gaps(t))
		require.Empty(t, log.String())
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
				requireFenceDiagnostic(t, log, d.current, []time.Time{at("60s")}, "minute", "timeout")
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
	t.Run("a live flush discovers an independent close without a failed proof", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "READ")
		peer.block()
		d.at = at("60s")
		finished := make(chan struct{})
		go func() {
			d.ledger.roll(d.at)
			close(finished)
		}()
		testwait.Until(t, "the live minute flush's PING", func() (int, bool) {
			peer.mu.Lock()
			defer peer.mu.Unlock()
			return peer.waiting, peer.waiting > 0
		})
		peer.mu.Lock()
		err := peer.conn.Close()
		peer.mu.Unlock()
		require.NoError(t, err)
		testwait.Receive(t, "the live minute flush after the hub closed", finished)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.Equal(t, []string{"disconnect 12:00:01 to 12:01:00"}, d.out.gaps(t))
		require.Less(t, strings.Index(d.out.String(), `"kind":"gap"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
		require.Error(t, d.ledger.ready(d.at))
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
	t.Run("promotion scopes a missing PONG to the replacement current interval", func(t *testing.T) {
		for _, closeAt := range []string{"58s", "61s"} {
			t.Run(closeAt, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				readAt := "57s"
				if closeAt == "61s" {
					readAt = "59s"
				}
				d.receives(t, peer, readAt, "OLD")
				before := d.current
				after, nextPeer := newFenceLink(t, 8)
				after.started, after.confirmed, after.qualified = at("50s"), at("50s"), at("53s")
				d.next = after
				d.at = at(closeAt).Add(time.Second)
				before.closed <- closure{at: at(closeAt), err: io.EOF}
				if closeAt == "58s" {
					d.loseClosed()
				}
				nextPeer.block()
				d.at = at("62s")
				d.ledger.roll(d.at)
				if closeAt == "58s" {
					require.Empty(t, d.out.heartbeats(t), "B was current in the earlier minute and needs its own proof")
					requireFenceDiagnostic(t, log, after, []time.Time{at("60s")}, "minute", "timeout")
				} else {
					require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
					require.NotContains(t, log.String(), `"minute_end"`)
				}
				d.receives(t, nextPeer, "70s", "NEW")
				d.at = at("120s")
				d.ledger.roll(d.at)
				if closeAt == "61s" {
					require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
				} else {
					require.Empty(t, d.out.heartbeats(t))
				}
				require.Error(t, d.ledger.ready(d.at))
			})
		}
	})
	t.Run("natural close during handover keeps replacement current and writes real gap", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "OLD")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.qualified = at("53s")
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
		require.Less(t, strings.Index(d.out.String(), `"kind":"gap"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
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
		requireFenceDiagnostic(t, log, d.current, []time.Time{at("60s")}, "minute", "timeout")
	})
	t.Run("a connection that closes as it starts to read leaves the gap open", func(t *testing.T) {
		t.Parallel()
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "10s", "BEFORE_GAP")
		d.lose(closure{at: at("20s"), err: nats.ErrStaleConnection})
		var second *fencePeer
		d.current, second = newFenceLink(t, 8)
		d.current.qualified = at("30s")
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
		requireFenceDiagnostic(t, log, d.current, []time.Time{at("60s")}, "minute", "timeout")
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
	t.Run("cleanup Close has its own final drop read", retirementReadsDropsAfterItsCleanupClose)
	t.Run("terminal diagnostics start within the promoted current interval", func(t *testing.T) {
		for _, promoted := range []string{"58s", "61s"} {
			t.Run(promoted, func(t *testing.T) {
				t.Parallel()
				runFenceClockInOwnProcess(t, func(t testing.TB) {
					d, peer, log := driveFences(t, newClockFenceLink)
					d.receives(t, peer, "10s", "INITIAL")
					replacement, nextPeer := newClockFenceLink(t, 8)
					d.adopt(dialled{link: replacement})
					old := d.current
					peer.send("QUEUED")
					require.NoError(t, old.flush())
					peer.mu.Lock()
					peer.closeAt = at("56s")
					err := peer.conn.Close()
					peer.mu.Unlock()
					require.NoError(t, err)
					closed := testwait.Receive(t, "A's independent close", old.closed)
					old.closed <- closed
					nextPeer.block()
					d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at(promoted) }}
					d.now = func() time.Time {
						if replacement.conn.IsClosed() {
							return at("63s")
						}
						return d.at
					}
					d.at = at("59s")
					if promoted == "58s" {
						d.at = at("57s")
					}
					require.NoError(t, d.stop())
					require.Equal(t, at(promoted), replacement.currentSince)
					ends := []time.Time{at("120s")}
					if promoted == "58s" {
						ends = append([]time.Time{at("60s")}, ends...)
					}
					requireFenceDiagnostic(t, log, replacement, ends, "terminal", "timeout")
					require.Empty(t, d.out.heartbeats(t))
					require.Error(t, d.ledger.ready(d.now()))
				})
			})
		}
	})
	t.Run("an unreadable comparison keeps delivery progress separate from qualification", func(t *testing.T) {
		for _, mode := range []string{"only unreadable answers", "old first readable answer is terminal"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.ledger.heartbeatFrom, d.ledger.readingSince = time.Time{}, time.Time{}
				replacement, nextPeer := newFenceLink(t, 8)
				replacement.started, replacement.confirmed, replacement.checked = at("25s"), at("25s"), at("25s")
				d.at = at("25s")
				d.adopt(dialled{link: replacement})
				old := d.current
				d.at = at("30s")
				peer.sendAnswer("ONLY_UNREADABLE", `{}`)
				d.read(old, testwait.Receive(t, "the old connection's unreadable comparison", old.events))
				d.resume()
				nextPeer.sendAnswer("ONLY_UNREADABLE", `{}`)
				d.read(replacement, testwait.Receive(t, "the new connection's unreadable comparison", replacement.events))
				assert.Equal(t, 1, old.taken)
				assert.Equal(t, 1, replacement.taken)
				assert.True(t, replacement.shared)
				assert.Empty(t, replacement.missing)
				assert.Equal(t, at("30s"), replacement.comparing)
				assert.True(t, old.earned.IsZero())
				assert.True(t, replacement.qualified.IsZero())
				d.at = at("32s")
				d.tend(t.Context())
				require.Same(t, old, d.current, "an unreadable comparison cannot retire the old connection")
				require.Same(t, replacement, d.next)
				require.False(t, old.conn.IsClosed())
				require.False(t, replacement.conn.IsClosed())
				assert.True(t, d.ledger.heartbeatFrom.IsZero())
				wantHeartbeats, wantWrites := []string{"12:02:00 to 12:03:00 read 1 dropped 0"}, 2
				if mode == "only unreadable answers" {
					d.at = at("60s")
					d.tend(t.Context())
					require.Same(t, old, d.current)
					require.Same(t, replacement, d.next)
					assert.False(t, d.ledger.isReading())
					assert.Empty(t, d.out.heartbeats(t))
					d.at = at("70s")
					nextPeer.send("NEXT_READABLE")
					d.read(replacement, testwait.Receive(t, "the replacement's first readable answer", replacement.events))
					d.tend(t.Context())
					assert.True(t, old.earned.IsZero())
					assert.Equal(t, at("70s"), replacement.earned)
					assert.Equal(t, at("70s"), d.ledger.readingSince)
					assert.Equal(t, at("120s"), d.ledger.heartbeatFrom)
				} else {
					d.at = at("57s")
					nextPeer.send("NEXT_READABLE")
					d.read(replacement, testwait.Receive(t, "the replacement's first readable answer", replacement.events))
					assert.Equal(t, at("57s"), replacement.qualified)
					assert.True(t, replacement.earned.IsZero())
					peer.mu.Lock()
					peer.terminal = []string{"NEXT_READABLE", "FIRST_READABLE_TERMINAL"}
					peer.mu.Unlock()
					terminalWriteBeforeClose := false
					d.ledger.out = advancingOutput{written: d.out, before: func() {
						if !old.conn.IsClosed() {
							terminalWriteBeforeClose = true
							require.Same(t, old, d.current)
							require.Equal(t, 3, old.taken)
							require.Len(t, d.out.lines(t, "write"), 1)
						}
						d.at = at("61s")
					}}
					d.at = at("59s")
					d.tend(t.Context())
					d.ledger.out = d.out
					assert.True(t, terminalWriteBeforeClose)
					assert.Equal(t, at("59s"), old.qualified)
					assert.Equal(t, 3, old.taken)
					assert.Equal(t, at("59s"), old.earned)
					assert.Equal(t, at("61s"), replacement.earned)
					assert.Equal(t, at("59s"), d.ledger.readingSince)
					assert.Equal(t, at("60s"), d.ledger.heartbeatFrom)
					d.receives(t, nextPeer, "70s", "AFTER_HANDOVER")
					wantHeartbeats, wantWrites = append([]string{"12:01:00 to 12:02:00 read 1 dropped 0"}, wantHeartbeats...), 4
				}
				assert.Same(t, replacement, d.current)
				assert.Nil(t, d.next)
				assert.True(t, old.conn.IsClosed())
				d.at = at("120s")
				d.ledger.roll(d.at)
				if mode == "only unreadable answers" {
					assert.Error(t, d.ledger.ready(d.at))
				} else {
					assert.NoError(t, d.ledger.ready(d.at))
				}
				d.receives(t, nextPeer, "130s", "WHOLE_READABLE_MINUTE")
				d.at = at("180s")
				d.ledger.roll(d.at)
				assert.NoError(t, d.ledger.ready(d.at))
				assert.Equal(t, wantHeartbeats, d.out.heartbeats(t))
				assert.Equal(t, []string{"undecoded 12:00:30 to 12:00:30 dropped 1"}, d.out.gaps(t))
				assert.Len(t, d.out.lines(t, "write"), wantWrites)
				assert.NotContains(t, log.String(), `"minute_end"`)
			})
		}
	})
	t.Run("a successful old terminal prefix is written before close", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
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
		require.Empty(t, log.String())
	})
	t.Run("a successful retirement writes a backdated promoted close before its heartbeat", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "INITIAL")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.started, replacement.confirmed, replacement.checked = at("50s"), at("50s"), at("50s")
		d.at = at("50s")
		d.adopt(dialled{link: replacement})
		d.at = at("57s")
		nextPeer.send("SHARED")
		d.read(replacement, testwait.Receive(t, "the replacement's last event before promotion", replacement.events))
		d.receives(t, peer, "57s", "SHARED")
		old := d.current
		peer.mu.Lock()
		peer.terminal = []string{"OLD_FINAL"}
		peer.mu.Unlock()
		nextPeer.mu.Lock()
		nextPeer.closeOnPing, nextPeer.closeAt = true, at("62.25s")
		nextPeer.mu.Unlock()
		d.now = func() time.Time {
			if replacement.conn.IsClosed() {
				return at("62.25s")
			}
			return d.at
		}
		advanced := false
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			if !advanced {
				advanced = true
				require.Same(t, old, d.current)
				require.False(t, old.conn.IsClosed())
				d.at = at("60.5s")
			}
		}}
		d.at = at("59s")
		d.handOver()
		d.ledger.out = d.out
		assert.True(t, advanced)
		assert.True(t, old.conn.IsClosed())
		assert.True(t, replacement.conn.IsClosed())
		assert.Nil(t, d.current)
		assert.Equal(t, at("60.5s"), replacement.currentSince)
		assert.Equal(t, 3, old.taken)
		assert.Equal(t, 1, replacement.taken)
		assert.Equal(t, []string{"12:00:00 to 12:01:00 read 3 dropped 0"}, d.out.heartbeats(t))
		assert.Equal(t, []string{"disconnect 12:00:57 to 12:01:00"}, d.out.gaps(t))
		assert.Less(t, strings.Index(d.out.String(), `"kind":"gap"`), strings.Index(d.out.String(), `"kind":"heartbeat"`))
		assert.False(t, d.ledger.isReading(), "the queued promotion cannot erase its earlier loss")
		d.at = at("120s")
		d.now = func() time.Time { return d.at }
		d.ledger.roll(d.at)
		assert.Equal(t, []string{
			"disconnect 12:00:57 to 12:01:00",
			"disconnect 12:01:00 to 12:02:00",
		}, d.out.gaps(t))
		assert.Equal(t, []string{
			"12:00:00 to 12:01:00 read 3 dropped 0",
			"12:01:00 to 12:02:00 read 0 dropped 0",
		}, d.out.heartbeats(t))
		assert.Len(t, d.out.lines(t, "write"), 3)
		assert.Error(t, d.ledger.ready(d.at))
		assert.False(t, d.ledger.isReading())
		assert.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("a promoted connection owes its proof from the retired one's last coverage", func(t *testing.T) {
		for _, row := range []struct {
			name, promoted string
			answers, stops bool
		}{
			{"promoted before the minute ends and proves nothing", "59s", false, false},
			{"promoted after a held write and proves nothing", "61s", false, false},
			{"promoted after a held write, proves nothing and is stopped", "61s", false, true},
			{"promoted after a held write and answers", "61s", true, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				runFenceClockInOwnProcess(t, func(t testing.TB) {
					d, peer, log := driveFences(t, newClockFenceLink)
					d.receives(t, peer, "1s", "INITIAL")
					replacement, nextPeer := newClockFenceLink(t, 8)
					replacement.started, replacement.confirmed, replacement.checked = at("53s"), at("53s"), at("53s")
					d.adopt(dialled{link: replacement})
					d.at = at("56.9s")
					nextPeer.send("SHARED")
					d.read(replacement, testwait.Receive(t, "the replacement's comparison event", replacement.events))
					d.receives(t, peer, "56.9s", "SHARED")
					old := d.current
					peer.mu.Lock()
					peer.terminal = []string{"OLD_FINAL"}
					peer.mu.Unlock()
					if !row.answers {
						nextPeer.block()
					}
					d.ledger.out = advancingOutput{written: d.out, before: func() {
						if d.current == old {
							d.at = at(row.promoted)
						}
					}}
					d.at = at("58.9s")
					d.tend(t.Context())
					d.ledger.out = d.out
					require.Same(t, replacement, d.current)
					require.Equal(t, at(row.promoted), replacement.currentSince)
					require.Len(t, d.out.lines(t, "write"), 3)
					d.at = at("61s")
					d.ledger.roll(d.at)
					var counted []string
					if row.answers {
						counted = []string{"12:00:00 to 12:01:00 read 3 dropped 0"}
						require.NoError(t, d.ledger.ready(d.at))
						requireFenceDiagnostic(t, log, replacement, nil, "minute", "timeout")
					} else {
						require.Error(t, d.ledger.ready(d.at))
						requireFenceDiagnostic(t, log, replacement, []time.Time{at("60s")}, "minute", "timeout")
					}
					require.Equal(t, counted, d.out.heartbeats(t))
					if row.stops {
						d.at = at("65s")
						require.NoError(t, d.stop())
						require.Empty(t, d.out.heartbeats(t))
						return
					}
					nextPeer.unblock()
					d.receives(t, nextPeer, "70s", "NEW")
					d.at = at("120s")
					d.ledger.roll(d.at)
					require.Equal(t, append(counted, "12:01:00 to 12:02:00 read 1 dropped 0"), d.out.heartbeats(t))
					require.NoError(t, d.ledger.ready(d.at))
					require.Empty(t, d.out.gaps(t))
				})
			})
		}
	})
	t.Run("a retired connection proves nothing by a PONG later than the bound from before its drain", func(t *testing.T) {
		for _, row := range []struct {
			stall   time.Duration
			counted []string
			ends    []time.Time
		}{
			{fenceTimeout, []string{"12:00:00 to 12:01:00 read 2 dropped 0"}, nil},
			{fenceTimeout + time.Millisecond, nil, []time.Time{at("60s"), at("120s")}},
		} {
			t.Run(row.stall.String(), func(t *testing.T) {
				t.Parallel()
				runFenceClockInOwnProcess(t, func(t testing.TB) {
					d, peer, log := driveFences(t, newClockFenceLink)
					d.receives(t, peer, "1s", "INITIAL")
					replacement, nextPeer := newClockFenceLink(t, 8)
					replacement.started, replacement.confirmed, replacement.checked = at("53s"), at("53s"), at("53s")
					d.adopt(dialled{link: replacement})
					d.at = at("57s")
					nextPeer.send("SHARED")
					d.read(replacement, testwait.Receive(t, "the replacement's comparison event", replacement.events))
					d.receives(t, peer, "57s", "SHARED")
					nextPeer.block()
					old := d.current
					d.at = at("60.1s")
					d.now = func() time.Time {
						if old.sub.IsDraining() || !old.sub.IsValid() {
							return d.at.Add(row.stall)
						}
						return d.at
					}
					d.handOver()
					require.Same(t, replacement, d.current)
					require.Equal(t, at("60.1s"), replacement.owesFrom)
					require.Equal(t, row.counted, d.out.heartbeats(t))
					require.Equal(t, row.counted == nil, d.ledger.ready(d.now()) != nil)
					requireFenceDiagnostic(t, log, old, row.ends, "terminal", "timeout")
					require.Empty(t, d.out.gaps(t))
				})
			})
		}
	})
	t.Run("a close just before a handover starts is no part of the handover", func(t *testing.T) {
		for _, row := range []struct {
			closes string
			gaps   []string
		}{
			{"the current connection", []string{"disconnect 12:00:50 to 12:00:59"}},
			{"the replacement", nil},
		} {
			t.Run(row.closes, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.receives(t, peer, "10s", "INITIAL")
				replacement, nextPeer := newFenceLink(t, 8)
				replacement.started, replacement.confirmed, replacement.checked = at("40s"), at("40s"), at("40s")
				d.adopt(dialled{link: replacement})
				d.at = at("50s")
				nextPeer.send("SHARED")
				d.read(replacement, testwait.Receive(t, "the replacement's comparison event", replacement.events))
				d.receives(t, peer, "50s", "SHARED")
				ends, endsPeer, stays := d.current, peer, replacement
				if row.closes == "the replacement" {
					ends, endsPeer, stays = replacement, nextPeer, d.current
				}
				closed := false
				d.at = at("59.1s")
				d.now = func() time.Time {
					if !closed {
						closed = true
						endsPeer.mu.Lock()
						endsPeer.closeAt = at("59.099s")
						err := endsPeer.conn.Close()
						endsPeer.mu.Unlock()
						require.NoError(t, err)
						testwait.Until(t, "the close", func() (int, bool) { return len(ends.closed), len(ends.closed) == 1 })
					}
					return d.at
				}
				d.handOver()
				require.Same(t, stays, d.current)
				require.False(t, stays.conn.IsClosed())
				d.at = at("60.1s")
				d.ledger.roll(d.at)
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 2 dropped 0"}, d.out.heartbeats(t))
				require.Equal(t, row.gaps, d.out.gaps(t))
				require.NotContains(t, log.String(), `"minute_end"`)
			})
		}
	})
	t.Run("a failed retirement leaves the minute that starts at its end to the new connection", func(t *testing.T) {
		for _, row := range []struct{ ended, until string }{{"59.999s", "60s"}, {"60s", "60s"}, {"60.001s", "120s"}} {
			t.Run(row.ended, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.receives(t, peer, "1s", "INITIAL")
				replacement, nextPeer := newFenceLink(t, 8)
				replacement.started, replacement.confirmed, replacement.checked = at("53s"), at("53s"), at("53s")
				d.adopt(dialled{link: replacement})
				d.at = at("57s")
				nextPeer.send("SHARED")
				d.read(replacement, testwait.Receive(t, "the replacement's comparison event", replacement.events))
				d.receives(t, peer, "57s", "SHARED")
				old := d.current
				peer.mu.Lock()
				peer.closeOnUnsub, peer.closeAt = true, at("59s")
				peer.mu.Unlock()
				d.now = func() time.Time {
					if old.conn.IsClosed() {
						return at(row.ended)
					}
					return at("59s")
				}
				d.tend(t.Context())
				require.Same(t, replacement, d.current)
				require.Equal(t, at(row.until), d.ledger.unfencedUntil)
				d.now = func() time.Time { return d.at }
				d.at = at("61s")
				d.ledger.roll(d.at)
				require.Empty(t, d.out.heartbeats(t))
				d.receives(t, nextPeer, "70s", "NEW")
				d.at = at("120s")
				d.ledger.roll(d.at)
				ends, want := 1, []string{"12:01:00 to 12:02:00 read 1 dropped 0"}
				if row.until == "120s" {
					ends, want = 2, nil
				}
				require.Equal(t, want, d.out.heartbeats(t))
				require.Equal(t, want == nil, d.ledger.ready(d.at) != nil)
				require.Empty(t, d.out.gaps(t))
				require.Equal(t, ends, strings.Count(log.String(), `"minute_end"`))
			})
		}
	})
	t.Run("a reconnect after the minute ended owes no proof for it", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "10s", "EARLY")
		peer.mu.Lock()
		err := peer.conn.Close()
		peer.mu.Unlock()
		require.NoError(t, err)
		d.at = at("55s")
		d.lose(testwait.Receive(t, "the current connection's close", d.current.closed))
		require.Nil(t, d.current)
		reconnected, reconnectedPeer := newFenceLink(t, 8)
		reconnected.started, reconnected.confirmed, reconnected.checked = at("56s"), at("56s"), at("56s")
		reconnectedPeer.block()
		d.at = at("61s")
		d.adopt(dialled{link: reconnected})
		d.ledger.roll(d.at)
		require.Same(t, reconnected, d.current)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.Equal(t, []string{"disconnect 12:00:10 to 12:01:00"}, d.out.gaps(t))
		require.NotContains(t, log.String(), `"minute_end"`)
		require.Error(t, d.ledger.ready(d.at))
	})
	t.Run("stop accounts the tail delivered while failed terminal output blocks", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "3s", "INITIAL")
		old := d.current
		peer.mu.Lock()
		peer.terminal, peer.blocked = []string{"W1"}, true
		peer.mu.Unlock()
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			if len(d.out.lines(t, "write")) != 1 {
				return
			}
			require.False(t, old.conn.IsClosed())
			peer.send("W2")
			testwait.Until(t, "the post-snapshot local tail", func() (int, bool) {
				return len(old.events), len(old.events) == 1
			})
			d.at = at("121s")
		}}
		d.at = at("59s")
		require.NoError(t, d.stop())
		d.ledger.out = d.out
		require.True(t, old.conn.IsClosed())
		require.Equal(t, 3, old.taken, "the closed connection's delivered tail must be consumed")
		writes := d.out.lines(t, "write")
		require.Len(t, writes, 3)
		for i, id := range []string{"INITIAL", "W1", "W2"} {
			require.Equal(t, id, writes[i]["event_id"])
		}
		require.Zero(t, old.dropped)
		require.Empty(t, d.out.gaps(t))
		require.Empty(t, d.out.heartbeats(t), "terminal output cannot advance the fixed stop horizon")
		require.Error(t, d.ledger.ready(d.at))
		requireFenceDiagnostic(t, log, old, []time.Time{at("60s"), at("120s"), at("180s")}, "terminal", "timeout")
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
		requireFenceDiagnostic(t, log, old, []time.Time{at("60s")}, "terminal", "timeout")
	})
	t.Run("failed retirement covers every minute the old connection remained current", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			start string
			ends  []time.Time
			want  []string
		}{
			{
				"timeout inside the minute", "50s", []time.Time{at("60s")},
				[]string{"12:01:00 to 12:02:00 read 1 dropped 0"},
			},
			{
				"timeout across the minute end", "59s", []time.Time{at("60s"), at("120s")}, nil,
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.receives(t, peer, "1s", "INITIAL")
				replacement, nextPeer := newFenceLink(t, 8)
				start := at(row.start)
				replacement.started, replacement.confirmed = start.Add(-6*time.Second), start.Add(-6*time.Second)
				d.adopt(dialled{link: replacement})
				d.at = start.Add(-2 * time.Second)
				nextPeer.send("SHARED")
				d.read(replacement, testwait.Receive(t, "the replacement's comparison event", replacement.events))
				peer.send("SHARED")
				d.read(d.current, testwait.Receive(t, "the current connection's comparison event", d.current.events))
				require.Equal(t, start.Add(-2*time.Second), d.next.comparing)
				old := d.current
				d.at = start.Add(-time.Nanosecond)
				d.tend(t.Context())
				require.Same(t, old, d.current)
				d.ledger.counted = true
				require.NoError(t, d.ledger.ready(d.at))
				peer.mu.Lock()
				peer.terminal, peer.blocked = []string{"OLD_FINAL"}, true
				peer.mu.Unlock()
				began := time.Now()
				d.now = func() time.Time { return start.Add(time.Since(began)) }
				d.tend(t.Context())
				ended := d.now()
				require.Less(t, time.Since(began), 4*time.Second)
				require.Equal(t, row.start == "59s", ended.After(at("60s")))
				require.True(t, old.conn.IsClosed())
				require.Same(t, replacement, d.current)
				require.ErrorContains(t, d.ledger.ready(ended), "count a whole minute", "a failed proof ends readiness before the minute does")
				require.Nil(t, d.next)
				require.Equal(t, 3, old.taken)
				require.Len(t, d.out.lines(t, "write"), 3)
				require.NoError(t, replacement.flush())
				d.now = func() time.Time { return d.at }
				d.at = at("62s")
				d.ledger.roll(d.at)
				require.Empty(t, d.out.heartbeats(t))
				require.Error(t, d.ledger.ready(d.at))
				d.receives(t, nextPeer, "70s", "NEW")
				d.at = at("120s")
				d.ledger.roll(d.at)
				require.Equal(t, row.want, d.out.heartbeats(t))
				if row.want == nil {
					require.Error(t, d.ledger.ready(d.at))
				} else {
					require.NoError(t, d.ledger.ready(d.at))
				}
				d.receives(t, nextPeer, "130s", "WHOLE_RECOVERY")
				d.at = at("180s")
				d.ledger.roll(d.at)
				require.NoError(t, d.ledger.ready(d.at))
				d.receives(t, nextPeer, "181s", "STILL_HEALTHY")
				d.at = at("240s")
				d.ledger.roll(d.at)
				want := append(append([]string(nil), row.want...),
					"12:02:00 to 12:03:00 read 1 dropped 0", "12:03:00 to 12:04:00 read 1 dropped 0")
				require.Equal(t, want, d.out.heartbeats(t))
				require.NoError(t, d.ledger.ready(d.at))
				require.Empty(t, d.out.gaps(t))
				requireFenceDiagnostic(t, log, old, row.ends, "terminal", "timeout")
			})
		}
	})
	t.Run("failed terminal accounting remains current through delayed output", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "1s", "INITIAL")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.started, replacement.confirmed = at("53s"), at("53s")
		d.adopt(dialled{link: replacement})
		d.at = at("57s")
		nextPeer.send("SHARED")
		d.read(replacement, testwait.Receive(t, "the replacement's comparison event", replacement.events))
		d.receives(t, peer, "57s", "SHARED")
		old := d.current
		d.at = at("59s").Add(-time.Nanosecond)
		d.tend(t.Context())
		require.Same(t, old, d.current)
		peer.mu.Lock()
		peer.terminal, peer.blocked = []string{"OLD_QUEUED"}, true
		peer.mu.Unlock()
		writes := 0
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			require.Same(t, old, d.current)
			require.False(t, old.conn.IsClosed())
			require.Equal(t, at("59s"), d.at)
			peer.mu.Lock()
			waiting := peer.waiting
			peer.mu.Unlock()
			require.Positive(t, waiting)
			writes++
			d.at = at("61s")
		}}
		d.at = at("59s")
		d.tend(t.Context())
		d.ledger.out = d.out
		require.Equal(t, 1, writes)
		require.Equal(t, at("61s"), d.at)
		require.True(t, old.conn.IsClosed())
		require.Same(t, replacement, d.current)
		require.Nil(t, d.next)
		require.Len(t, d.out.lines(t, "write"), 3)
		require.NoError(t, replacement.flush())
		d.at = at("62s")
		d.ledger.roll(d.at)
		require.Empty(t, d.out.heartbeats(t))
		d.receives(t, nextPeer, "70s", "NEW")
		d.at = at("120s")
		d.ledger.roll(d.at)
		require.Empty(t, d.out.heartbeats(t))
		require.Error(t, d.ledger.ready(d.at))
		d.receives(t, nextPeer, "130s", "WHOLE_RECOVERY")
		d.at = at("180s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:02:00 to 12:03:00 read 1 dropped 0"}, d.out.heartbeats(t))
		require.NoError(t, d.ledger.ready(d.at))
		require.Empty(t, d.out.gaps(t))
		requireFenceDiagnostic(t, log, old, []time.Time{at("60s"), at("120s")}, "terminal", "timeout")
	})
	t.Run("an unread current connection retains its terminal prefix", func(t *testing.T) {
		for _, row := range []struct {
			name    string
			blocked bool
			drops   int
		}{
			{"success", false, 0},
			{"timeout", true, 0},
			{"timeout with drops", true, 3},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.receives(t, peer, "10s", "BEFORE")
				d.at = at("60s")
				d.ledger.roll(d.at)
				require.NoError(t, d.ledger.ready(d.at))
				unread, terminalPeer := newFenceLink(t, 2)
				unread.started, unread.confirmed = at("61s"), at("61s")
				d.adopt(dialled{link: unread})
				peer.mu.Lock()
				err := peer.conn.Close()
				peer.mu.Unlock()
				require.NoError(t, err)
				closed := testwait.Receive(t, "the original current connection's close", d.current.closed)
				d.at = at("65s")
				closed.at = d.at
				d.lose(closed)
				require.Same(t, unread, d.current)
				require.Zero(t, unread.taken)
				require.True(t, unread.qualified.IsZero())
				require.False(t, d.ledger.isReading())
				require.Error(t, d.ledger.ready(d.at))
				d.readDrops()
				replacement, nextPeer := newFenceLink(t, 8)
				replacement.started, replacement.confirmed = at("66s"), at("66s")
				d.adopt(dialled{link: replacement})
				d.at = at("69s")
				nextPeer.send("NEXT")
				d.read(replacement, testwait.Receive(t, "the reading replacement's event", replacement.events))
				require.False(t, replacement.qualified.IsZero())
				require.NoError(t, replacement.flush())
				terminalPeer.mu.Lock()
				terminalPeer.terminal = []string{"UNREAD_ONE", "UNREAD_TWO"}
				for i := range row.drops {
					terminalPeer.terminal = append(terminalPeer.terminal, fmt.Sprintf("DROP_%d", i))
				}
				terminalPeer.blocked = row.blocked
				terminalPeer.mu.Unlock()
				prefixBeforeClose := 0
				d.ledger.out = advancingOutput{written: d.out, before: func() {
					if !unread.conn.IsClosed() {
						require.Same(t, unread, d.current)
						prefixBeforeClose++
					}
				}}
				require.Zero(t, unread.taken)
				d.at = at("70s")
				require.NoError(t, d.stop())
				d.ledger.out = d.out
				require.Equal(t, 2, prefixBeforeClose)
				require.True(t, unread.conn.IsClosed())
				require.True(t, replacement.conn.IsClosed())
				require.Equal(t, 2, unread.taken)
				require.Equal(t, row.drops, unread.dropped)
				require.Equal(t, 3, d.ledger.eventsRead)
				writes := d.out.lines(t, "write")
				require.Len(t, writes, 4)
				require.Equal(t, []any{"BEFORE", "NEXT", "UNREAD_ONE", "UNREAD_TWO"},
					[]any{writes[0]["event_id"], writes[1]["event_id"], writes[2]["event_id"], writes[3]["event_id"]})
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
				gaps := []string{"disconnect 12:00:10 to 12:01:00", "disconnect 12:01:00 to 12:01:10"}
				if row.drops != 0 {
					gaps = append(gaps, "drop 12:01:05 to 12:01:10 dropped 3")
				}
				require.Equal(t, gaps, d.out.gaps(t))
				require.Error(t, d.ledger.ready(d.at))
				if row.blocked {
					require.Equal(t, at("120s"), d.ledger.unfencedUntil)
					requireFenceDiagnostic(t, log, unread, []time.Time{at("120s")}, "terminal", "timeout")
				} else {
					require.True(t, d.ledger.unfencedUntil.IsZero())
					require.NotContains(t, log.String(), `"minute_end"`)
				}
			})
		}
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
		requireFenceDiagnostic(t, log, d.current, []time.Time{at("60s")}, "minute", "timeout")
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
		requireFenceDiagnostic(t, log, old, []time.Time{at("60s")}, "terminal", nats.ErrConnectionClosed.Error())
	})
	t.Run("an independent close during stop output keeps its genuine gap", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			read  string
			close string
			gaps  []string
		}{
			{"close before the cutoff", "50s", "55s", []string{"disconnect 12:00:55 to 12:01:00", "disconnect 12:01:00 to 12:01:01"}},
			{"close at the cutoff", "59s", "61s", nil},
			{"recent close after the cutoff", "59s", "62s", nil},
			{"silent close after the cutoff", "50s", "62s", []string{"disconnect 12:00:50 to 12:01:00", "disconnect 12:01:00 to 12:01:01"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				d.receives(t, peer, row.read, "READ")
				current := d.current
				closedDuringOutput := false
				d.ledger.out = advancingOutput{written: d.out, before: func() {
					d.at = at("121s")
					if closedDuringOutput {
						return
					}
					closedDuringOutput = true
					peer.mu.Lock()
					err := peer.conn.Close()
					peer.mu.Unlock()
					require.NoError(t, err)
					closed := testwait.Receive(t, "the connection close during stop's heartbeat", current.closed)
					closed.at = at(row.close)
					current.closed <- closed
				}}
				d.at = at("61s")
				require.NoError(t, d.stop())
				d.ledger.out = d.out
				assert.True(t, closedDuringOutput)
				assert.Nil(t, d.current)
				assert.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
				assert.Equal(t, row.gaps, d.out.gaps(t))
				assert.NotContains(t, log.String(), `"minute_end"`)
			})
		}
	})
	t.Run("stop cannot end a gap at a replacement promoted after its cutoff", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "18s", "BEFORE_CLOSE")
		replacement, nextPeer := newFenceLink(t, 8)
		replacement.started, replacement.confirmed, replacement.checked = at("15s"), at("15s"), at("15s")
		d.at = at("18s")
		d.adopt(dialled{link: replacement})
		d.at = at("19s")
		nextPeer.send("QUALIFIED_NEXT")
		d.read(replacement, testwait.Receive(t, "the replacement qualified before the stop", replacement.events))
		old := d.current
		peer.send("QUEUED_BEFORE_CLOSE")
		require.NoError(t, old.flush())
		peer.mu.Lock()
		peer.closeAt = at("20s")
		err := peer.conn.Close()
		peer.mu.Unlock()
		require.NoError(t, err)
		closed := testwait.Receive(t, "the current connection's independent close before the stop", old.closed)
		old.closed <- closed
		advanced := false
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			if !advanced {
				advanced = true
				require.Same(t, old, d.current)
				require.Same(t, replacement, d.next)
				d.at = at("25s")
			}
		}}
		d.at = at("21s")
		require.NoError(t, d.stop())
		d.ledger.out = d.out
		assert.True(t, advanced)
		assert.Equal(t, at("25s"), replacement.currentSince)
		assert.True(t, old.conn.IsClosed())
		assert.True(t, replacement.conn.IsClosed())
		assert.Equal(t, 2, old.taken)
		assert.Equal(t, 1, replacement.taken)
		assert.Len(t, d.out.lines(t, "write"), 3)
		assert.Equal(t, 3, d.ledger.eventsRead)
		assert.Equal(t, []string{"disconnect 12:00:20 to 12:00:21"}, d.out.gaps(t))
		assert.Empty(t, d.out.heartbeats(t))
		assert.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("stop rejects a direct later reading interval without losing a due loss", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "18s", "BEFORE_STOP")
		d.at = at("21s")
		require.NoError(t, d.stop())
		d.ledger.rememberReading(time.Time{}, at("20s"))
		d.ledger.rememberReading(at("25s"), time.Time{})
		assert.False(t, d.ledger.isReading())
		assert.Equal(t, at("20s"), d.ledger.lostSince)
		d.ledger.stopped(at("21s"))
		assert.Equal(t, []string{"disconnect 12:00:20 to 12:00:21"}, d.out.gaps(t))
		assert.Empty(t, d.out.heartbeats(t))
		assert.Len(t, d.out.lines(t, "write"), 1)
		assert.NotContains(t, log.String(), `"minute_end"`)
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
		d.current.status = d.current.sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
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
