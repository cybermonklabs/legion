package auditreader

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type driven struct {
	*Reader
	out *written
	url string
	at  time.Time
}

func drive(t *testing.T) *driven {
	t.Helper()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	_, url := testnats.Start(t)
	d := &driven{out: &written{}, url: url, at: noon}
	d.Reader = New(Config{Out: d.out, Replica: "reader-0", Makers: makers, Log: slog.New(slog.DiscardHandler), Timing: Deployed()})
	d.now, d.dialNext = func() time.Time { return d.at }, at("24h")
	return d
}

func (d *driven) link(t *testing.T, confirmed string) *link {
	t.Helper()
	conn := testnats.Connect(t, d.url)
	events := make(chan *nats.Msg, 8)
	sub, err := conn.ChanSubscribe(nats.NewInbox(), events)
	require.NoError(t, err)
	status := sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
	require.NoError(t, conn.FlushTimeout(2*time.Second))
	return &link{
		conn: conn, sub: sub, status: status,
		events: events, closed: make(chan closure, 1), lame: make(chan struct{}, 1),
		started: at(confirmed), connected: at(confirmed), confirmed: at(confirmed), checked: at(confirmed), ids: map[string]struct{}{}, missing: map[string]struct{}{},
	}
}

func audited(id, subject string) *nats.Msg {
	kind := "io.nats.jetstream.api.v1.account_info_response"
	if strings.HasPrefix(subject, "$JS.API.STREAM.") {
		verb, _, _ := strings.Cut(strings.TrimPrefix(subject, "$JS.API.STREAM."), ".")
		kind = "io.nats.jetstream.api.v1.stream_" + strings.ToLower(verb) + "_response"
	}
	return &nats.Msg{Data: fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"subject":%q,"response":%q}`,
		id, subject, fmt.Sprintf(`{"type":%q}`, kind))}
}

func (d *driven) runs(clock string) {
	for end := at(clock); d.at.Before(end); {
		d.at = d.at.Add(min(time.Second, end.Sub(d.at)))
		d.ledger.roll(d.now())
	}
}

func (d *driven) reads(l *link, clock string, ids ...string) {
	d.runs(clock)
	for _, id := range ids {
		d.read(l, audited(id, "$JS.API.INFO"))
		d.resume()
	}
}

func (d *driven) tends(t *testing.T, clock string) {
	t.Helper()
	d.runs(clock)
	d.tend(t.Context())
}

func (d *driven) acceptsToken(t *testing.T) {
	t.Helper()
	d.acceptToken(t.Context(), testwait.Receive(t, "the reader's credential acquisition", d.tokens))
}

func (d *driven) renewsAt(t *testing.T, clock string) bool {
	t.Helper()
	d.at, d.dialNext = at(clock), time.Time{}
	d.tend(t.Context())
	if d.acquiring {
		d.acceptsToken(t)
	}
	return d.dialling
}

func (d *driven) presents(t *testing.T, end string) {
	t.Helper()
	made := testwait.Receive(t, "the renewal's CONNECT", d.dialled)
	require.NoError(t, made.err)
	t.Cleanup(made.link.close)
	require.True(t, at(end).Equal(made.link.tokenExpiry), "CONNECT presents a token that ends at %s", made.link.tokenExpiry)
}

func (d *driven) confirmedDial(t *testing.T) dialled {
	t.Helper()
	made := testwait.Receive(t, "the replacement's admission", d.dialled)
	require.NoError(t, made.err)
	d.acceptDial(t.Context(), made)
	made = testwait.Receive(t, "the replacement's subscription confirmation", d.dialled)
	require.NoError(t, made.err)
	return made
}

func TestTheOldConnectionStaysUntilTheNewOneReadsItsEvents(t *testing.T) {
	t.Parallel()
	d := drive(t)
	before, after := d.link(t, "0s"), d.link(t, "60s")
	d.current = before
	d.reads(before, "10s", "first")
	d.adopt(dialled{link: after})
	require.Same(t, before, d.current, "the reader closed its old connection before the new one read an event")

	stays := func(clock, why string) {
		t.Helper()
		d.tends(t, clock)
		require.Same(t, before, d.current, "%s, the reader closed its old connection: %s", clock, why)
	}
	d.reads(after, "60.1s", "one")
	d.reads(before, "60.1s", "one", "sent before a server knew of the new connection")
	stays("60.2s", "the new one read one event, and no time has passed")
	d.reads(before, "63s", "two", "three")
	d.reads(after, "63s", "two")
	stays("65s", "the new one lacks an event that the old one read")
	d.reads(after, "65.1s", "four")
	stays("65.2s", "the new one read a later event and still lacks one")
	d.reads(after, "65.3s", "three")
	d.tends(t, "65.4s")
	require.Same(t, after, d.current, "the reader keeps its old connection once the new one read each of its events")
	require.Nil(t, d.next)
	require.Empty(t, d.out.gaps(t))
	t.Run("pending adoption preserves the consumption comparison window", func(t *testing.T) {
		for _, oldRead := range []string{"59s", "60.1s"} {
			t.Run(oldRead, func(t *testing.T) {
				t.Parallel()
				d := drive(t)
				d.config.Servers, d.config.Token = []string{d.url}, tokenText("test-token")
				before := d.link(t, "0s")
				d.current = before
				d.reads(before, "3s", "INITIAL")
				d.at, d.dialNext, before.lameDuck = at("57.5s"), time.Time{}, true
				d.tend(t.Context())
				d.acceptsToken(t)
				made := d.confirmedDial(t)
				require.NoError(t, made.err)
				t.Cleanup(made.link.close)
				after := made.link
				after.started, after.checked, made.confirmed = at("57.5s"), at("57.5s"), at("57.5s")
				d.runs(oldRead)
				oldEvent := audited("X", "$JS.API.INFO")
				oldEvent.Data = append([]byte(`{"timestamp":"`+at("1s").Format(time.RFC3339Nano)+`",`), oldEvent.Data[1:]...)
				d.read(before, oldEvent)
				d.resume()
				d.at, d.dialling = at("60.2s"), false
				d.acceptDial(t.Context(), made)
				d.reads(after, "60.5s", "Y")
				d.reads(before, "60.5s", "Y")
				d.tends(t, "62.5s")
				if oldRead == "59s" {
					require.Same(t, after, d.current, "an old delivery before confirmation plus settle is outside the comparison")
					return
				}
				require.Same(t, before, d.current, "sharing Y cannot excuse X consumed before adoption")
				d.reads(after, "62.6s", "X")
				d.tends(t, "62.6s")
				require.Same(t, after, d.current)
				require.Empty(t, d.out.gaps(t))
			})
		}
	})
	t.Run("a closed replacement preserves the healthy current connection", func(t *testing.T) {
		t.Parallel()
		d, peer, log := fenceDriven(t)
		d.receives(t, peer, "3s", "INITIAL")
		before := d.current
		after, nextPeer := newFenceLink(t, 8)
		after.started, after.confirmed = at("20s"), at("20s")
		d.adopt(dialled{link: after})
		d.at = at("28s")
		nextPeer.send("SHARED")
		d.read(after, testwait.Receive(t, "the replacement's comparison event", after.events))
		d.receives(t, peer, "28s", "SHARED")
		nextPeer.send("FINAL")
		require.NoError(t, after.flush())
		nextPeer.mu.Lock()
		err := nextPeer.conn.Close()
		nextPeer.mu.Unlock()
		require.NoError(t, err)
		closed := testwait.Receive(t, "the replacement's independent close", after.closed)
		after.closed <- closed
		d.at = at("31s")
		d.tend(t.Context())
		require.Same(t, before, d.current)
		require.Nil(t, d.next)
		require.False(t, before.conn.IsClosed())
		require.Len(t, d.out.lines(t, "write"), 3, "discarding the replacement keeps its final event")
		d.receives(t, peer, "59s", "STILL_READING")
		d.at = at("60s")
		d.tend(t.Context())
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 4 dropped 0"}, d.out.heartbeats(t))
		require.NoError(t, d.ledger.ready(d.at))
		require.Empty(t, d.out.gaps(t))
		require.NotContains(t, log.String(), `"minute_end"`)
	})
	t.Run("a delayed duplicate survives overlap and catchup", func(t *testing.T) {
		for _, mode := range []string{"unadopted dial", "outstanding replacement", "catchup after handover"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				after, nextPeer := newFenceLink(t, 8)
				after.started, after.confirmed = at("58s"), at("58s")
				d.dialling = mode == "unadopted dial"
				d.dialOverlap = d.dialling
				if d.dialOverlap {
					d.ledger.startOverlap()
				}
				if !d.dialling {
					d.adopt(dialled{link: after})
				}
				nextPeer.send("DUPLICATE")
				require.NoError(t, after.flush())
				d.receives(t, peer, "59s", "DUPLICATE")
				if mode == "catchup after handover" {
					d.handOver()
					d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("130s") }}
					d.at = at("121s")
					d.tend(t.Context())
					d.ledger.out = d.out
				} else {
					d.at = at("60s")
					d.tend(t.Context())
					d.at = at("121s")
					d.tend(t.Context())
				}
				if d.dialling {
					d.dialling = false
					d.adopt(dialled{link: after})
					d.read(after, testwait.Receive(t, "the dialled connection's queued duplicate", after.events))
				}
				nextPeer.send("DUPLICATE")
				require.NoError(t, after.flush())
				d.read(after, testwait.Receive(t, "the replacement's delayed duplicate", after.events))
				require.Len(t, d.out.lines(t, "write"), 1)
				if d.next != nil {
					d.handOver()
				}
				d.receives(t, nextPeer, "130s", "LATER")
				d.at = at("180s")
				d.tend(t.Context())
				require.Equal(t, []string{
					"12:00:00 to 12:01:00 read 1 dropped 0",
					"12:01:00 to 12:02:00 read 0 dropped 0",
					"12:02:00 to 12:03:00 read 1 dropped 0",
				}, d.out.heartbeats(t))
				require.Len(t, d.out.lines(t, "write"), 2)
				require.NoError(t, d.ledger.ready(d.at))
				d.at = at("240s")
				d.tend(t.Context())
				require.False(t, d.ledger.has("DUPLICATE"), "deduplication ends after the overlap's IDs age out")
				require.Empty(t, d.out.gaps(t))
				require.NotContains(t, log.String(), `"minute_end"`)
			})
		}
		for _, release := range []string{"successful prefix", "independent close"} {
			t.Run("failed surviving fences then "+release, func(t *testing.T) {
				t.Parallel()
				d, peer, log := fenceDriven(t)
				after, nextPeer := newFenceLink(t, 8)
				after.started, after.confirmed = at("58s"), at("58s")
				d.adopt(dialled{link: after})
				d.receives(t, peer, "59s", "DELAYED_PREFIX")
				d.handOver()
				require.Same(t, after, d.current)
				nextPeer.block()
				for _, clock := range []string{"60s", "120s"} {
					d.at = at(clock)
					d.ledger.roll(d.at)
					require.Error(t, d.ledger.ready(d.at))
				}
				assert.True(t, d.ledger.has("DELAYED_PREFIX"), "failed fences cannot release the surviving connection's duplicate prefix")
				d.at = at("121s")
				nextPeer.send("DELAYED_PREFIX")
				d.read(after, testwait.Receive(t, "the surviving connection's delayed socket prefix", after.events))
				d.resume()
				assert.Len(t, d.out.lines(t, "write"), 1)
				assert.Zero(t, d.ledger.eventsRead, "the delayed duplicate cannot count in another minute")
				requireFenceDiagnostic(t, log, after, []time.Time{at("60s"), at("120s")}, "minute", "timeout")
				if release == "independent close" {
					nextPeer.mu.Lock()
					err := nextPeer.conn.Close()
					nextPeer.mu.Unlock()
					require.NoError(t, err)
					closed := testwait.Receive(t, "the surviving connection's independent close", after.closed)
					closed.at = at("124s")
					d.at = closed.at
					d.lose(closed)
					assert.False(t, d.ledger.has("DELAYED_PREFIX"))
					d.at = at("180s")
					d.ledger.roll(d.at)
					assert.Equal(t, []string{
						"12:01:00 to 12:02:00 read 0 dropped 0",
						"12:02:00 to 12:03:00 read 0 dropped 0",
					}, d.out.heartbeats(t))
					assert.Equal(t, []string{"disconnect 12:02:04 to 12:03:00"}, d.out.gaps(t))
					return
				}
				nextPeer.unblock()
				d.receives(t, nextPeer, "130s", "LATER_PREFIX")
				d.at = at("180s")
				d.ledger.roll(d.at)
				assert.Equal(t, []string{
					"12:01:00 to 12:02:00 read 0 dropped 0",
					"12:02:00 to 12:03:00 read 1 dropped 0",
				}, d.out.heartbeats(t))
				assert.NoError(t, d.ledger.ready(d.at))
				assert.Len(t, d.out.lines(t, "write"), 2)
				for _, clock := range []string{"240s", "300s"} {
					d.at = at(clock)
					d.ledger.roll(d.at)
				}
				assert.False(t, d.ledger.has("DELAYED_PREFIX"), "the successful finite prefix releases completed overlap IDs")
				assert.Empty(t, d.out.gaps(t))
			})
		}
		t.Run("later overlap cannot release or extend an unresolved prefix", func(t *testing.T) {
			t.Parallel()
			d, peer, log := fenceDriven(t)
			survivor, survivingPeer := newFenceLink(t, 8)
			survivor.started, survivor.confirmed = at("58s"), at("58s")
			d.adopt(dialled{link: survivor})
			d.receives(t, peer, "59s", "FROZEN_PREFIX")
			d.handOver()
			survivingPeer.block()
			for _, clock := range []string{"60s", "120s"} {
				d.at = at(clock)
				d.ledger.roll(d.at)
			}
			rejected, rejectedPeer := newFenceLink(t, 8)
			rejected.started, rejected.confirmed = at("121s"), at("121s")
			d.at = at("122s")
			d.adopt(dialled{link: rejected})
			rejectedPeer.send("LATER_OVERLAP")
			d.read(rejected, testwait.Receive(t, "the later replacement's unique event", rejected.events))
			rejected.missing["NEVER_SHARED"] = struct{}{}
			rejected.comparing = at("116s")
			d.at = at("123s")
			d.tend(t.Context())
			require.Nil(t, d.next)
			require.Same(t, survivor, d.current)
			require.True(t, rejected.conn.IsClosed())
			d.receives(t, survivingPeer, "131s", "FUTURE_UNIQUE")
			for _, clock := range []string{"180s", "240s"} {
				d.at = at(clock)
				d.ledger.roll(d.at)
			}
			assert.True(t, d.ledger.has("FROZEN_PREFIX"), "the rejected generation's successful terminal prefix cannot certify the survivor")
			assert.False(t, d.ledger.has("FUTURE_UNIQUE"), "frozen history cannot collect later nonoverlap IDs")
			d.receives(t, survivingPeer, "241s", "FROZEN_PREFIX")
			assert.Len(t, d.out.lines(t, "write"), 3)
			assert.Zero(t, d.ledger.eventsRead)
			survivingPeer.unblock()
			d.receives(t, survivingPeer, "250s", "RECOVERY")
			d.at = at("300s")
			d.ledger.roll(d.at)
			assert.Equal(t, []string{
				"12:01:00 to 12:02:00 read 0 dropped 0",
				"12:03:00 to 12:04:00 read 0 dropped 0",
				"12:04:00 to 12:05:00 read 1 dropped 0",
			}, d.out.heartbeats(t))
			assert.NoError(t, d.ledger.ready(d.at))
			assert.Empty(t, d.out.gaps(t))
			requireFenceDiagnostic(t, log, survivor, []time.Time{at("60s"), at("120s"), at("180s"), at("240s")}, "minute", "timeout")
		})
	})
	t.Run("nonoverlapping reconnects cross every minute end without keeping old IDs", func(t *testing.T) {
		t.Parallel()
		d := drive(t)
		d.config.Servers, d.config.Token = []string{d.url}, tokenText("test-token")
		d.current = d.link(t, "0s")
		d.reads(d.current, "3s", "FIRST_GENERATION")
		for generation := 1; generation <= 6; generation++ {
			boundary := time.Duration(generation) * time.Minute
			d.at = noon.Add(boundary - 2*time.Second)
			old := d.current
			d.lose(closure{at: d.at, err: io.EOF})
			old.close()
			d.tend(t.Context())
			d.acceptsToken(t)
			made := d.confirmedDial(t)
			require.NoError(t, made.err)
			t.Cleanup(made.link.close)
			made.link.started, made.link.checked, made.confirmed = noon.Add(boundary+time.Second), noon.Add(boundary+time.Second), noon.Add(boundary+time.Second)
			d.at = noon.Add(boundary)
			d.tend(t.Context())
			d.at = noon.Add(boundary + time.Second)
			d.dialling = false
			d.acceptDial(t.Context(), made)
			d.at = noon.Add(boundary + 4*time.Second)
			d.read(d.current, audited(fmt.Sprintf("GENERATION_%d", generation), "$JS.API.STREAM.DELETE.RECONNECTED"))
			d.resume()
			if generation >= 2 {
				assert.False(t, d.ledger.has("FIRST_GENERATION"), "completed generations must age without an overlap-free minute boundary")
			}
		}
		require.Len(t, d.out.lines(t, "write"), 6)
		require.NoError(t, d.ledger.err)
	})
	t.Run("a renewal dial keeps its duplicate prefix after the current connection closes", func(t *testing.T) {
		t.Parallel()
		d := drive(t)
		d.config.Servers, d.config.Token = []string{d.url}, tokenText("test-token")
		d.current = d.link(t, "0s")
		d.reads(d.current, "3s", "EARLY")
		d.at = at("58s")
		d.dialNext = time.Time{}
		d.current.lameDuck = true
		d.tend(t.Context())
		d.acceptsToken(t)
		made := d.confirmedDial(t)
		require.NoError(t, made.err)
		t.Cleanup(made.link.close)
		made.link.started, made.link.checked, made.confirmed = at("58s"), at("58s"), at("58s")
		d.at = at("59s")
		d.read(d.current, audited("DELAYED_RENEWAL", "$JS.API.STREAM.DELETE.SHARED"))
		old := d.current
		d.lose(closure{at: at("59s"), err: io.EOF})
		old.close()
		for _, clock := range []string{"60s", "120s"} {
			d.at = at(clock)
			d.tend(t.Context())
		}
		require.True(t, d.dialling, "the real subscribed renewal is still awaiting adoption")
		require.True(t, d.dialOverlap)
		require.False(t, d.ledger.has("EARLY"), "IDs from before the renewal prefix age during the pending dial")
		require.True(t, d.ledger.has("DELAYED_RENEWAL"), "the subscribed dial can still deliver this duplicate")
		d.at = at("121s")
		made.link.events <- audited("DELAYED_RENEWAL", "$JS.API.STREAM.DELETE.SHARED")
		d.dialling = false
		d.acceptDial(t.Context(), made)
		d.read(d.current, <-d.current.messages())
		d.resume()
		require.Len(t, d.out.lines(t, "write"), 1)
		d.at = at("130s")
		d.read(d.current, audited("AFTER_PROMOTION", "$JS.API.STREAM.DELETE.LATER"))
		d.at = at("180s")
		d.tend(t.Context())
		require.Equal(t, []string{
			"12:01:00 to 12:02:00 read 0 dropped 0",
			"12:02:00 to 12:03:00 read 1 dropped 0",
		}, d.out.heartbeats(t))
		require.Len(t, d.out.lines(t, "write"), 2)
		d.at = at("240s")
		d.tend(t.Context())
		require.False(t, d.ledger.has("DELAYED_RENEWAL"))
	})
}

func TestAConnectionThatWentSilentBeforeTheNewOneWasConfirmedLeavesAGap(t *testing.T) {
	t.Parallel()
	d := drive(t)
	before, after := d.link(t, "0s"), d.link(t, "60s")
	d.current = before
	d.reads(before, "10s", "first")
	d.reads(before, "59s", "the last before the silence")
	d.adopt(dialled{link: after})
	d.reads(after, "61s", "one")
	d.reads(after, "63s", "two")
	d.reads(after, "64.5s", "three")
	d.tends(t, "64.6s")
	require.Same(t, before, d.current, "the reader closed its old connection, which read nothing since the new one, with no gap")

	d.at = at("65s")
	d.lose(closure{at: at("65s"), err: nats.ErrStaleConnection})
	require.Same(t, after, d.current)
	d.reads(after, "65.1s", "four")
	d.tends(t, "120s")
	require.Equal(t, []string{"disconnect 12:00:59 to 12:01:00", "disconnect 12:01:00 to 12:01:05"}, d.out.gaps(t))
}

func TestAMinuteClosesOnceTheEventsThatWaitedAtItsEndAreRead(t *testing.T) {
	t.Parallel()
	d := drive(t)
	current, next := d.link(t, "0s"), d.link(t, "119s")
	d.current = current
	d.reads(current, "10s", "first")
	d.tends(t, "60s")
	require.Empty(t, d.out.heartbeats(t), "the reader started in this minute")
	d.tends(t, "119s")
	d.adopt(dialled{link: next})

	current.events <- audited("waits on the old connection", "$JS.API.STREAM.DELETE.OLD")
	current.events <- audited("waits on both", "$JS.API.STREAM.DELETE.BOTH")
	next.events <- audited("waits on both", "$JS.API.STREAM.DELETE.BOTH")
	next.events <- audited("waits on the new connection", "$JS.API.STREAM.DELETE.NEW")
	d.tends(t, "120s")
	require.Equal(t, []string{"12:01:00 to 12:02:00 read 3 dropped 0"}, d.out.heartbeats(t))
	var kinds []any
	for line := range strings.Lines(d.out.String()) {
		var read map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &read))
		kinds = append(kinds, read["kind"])
	}
	require.Equal(t, []any{"write", "write", "write", "heartbeat"}, kinds, "a reader killed at its heartbeat has written the line of each event that waited")
}

func TestAGapStartsAtTheLastEventOnceItIsFiveSecondsOldOrTheConnectionWasSilent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		sent, read string
		err        error
		want       string
	}{
		{"an ordinary close", "57s", "57s", io.EOF, "60s"},
		{"a close of a reader the hub found slow", "53s", "53s", io.EOF, "53s"},
		{"a slow reader that read its last event just before the close", "53s", "59s", io.EOF, "53s"},
		{"a silent connection", "57s", "57s", nats.ErrStaleConnection, "57s"},
	} {
		l := &link{confirmed: at("0s")}
		l.read(at(row.read), at(row.sent))
		require.Equal(t, at(row.want), l.lostFrom(closure{at: at("60s"), err: row.err}), row.name)
	}
}

func TestASubscriptionIsConfirmedWhenTheHubAnswersIt(t *testing.T) {
	t.Parallel()
	url, peer := newFencePeer(t)
	peer.block()
	r := New(Config{Servers: []string{url}, Timing: Timing{Ping: time.Hour}})
	l, err := r.dial(fenceCredential)
	require.NoError(t, err)
	t.Cleanup(l.close)
	r.acceptDial(t.Context(), dialled{link: l})
	testwait.Receive(t, "the PING that follows the subscription", peer.subscriptionPing)
	answered := time.Now()
	peer.unblock()
	made := testwait.Receive(t, "the confirmation", r.dialled)
	require.NoError(t, made.err)
	require.False(t, made.confirmed.Before(answered), "confirmed at %s, and the hub answered no earlier than %s", made.confirmed, answered)
}

func TestAServerThatNeverAnswersAConnectEndsTheAttempt(t *testing.T) {
	t.Parallel()
	url, peer := newFencePeer(t)
	peer.mu.Lock()
	peer.blockConnect = true
	peer.mu.Unlock()
	r := New(Config{Servers: []string{url}, Timing: Deployed()})
	ended := make(chan error, 1)
	go func() {
		_, err := r.dial(fenceCredential)
		ended <- err
	}()
	require.Error(t, testwait.Receive(t, "the end of the attempt", ended))
}

type unanswered struct {
	net.Conn
	began time.Time
}

type muteOnce struct {
	net.Listener
	nth   int64
	taken atomic.Int64
	mute  chan unanswered
}

func (l *muteOnce) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil || l.taken.Add(1) != l.nth {
			return conn, err
		}
		l.mute <- unanswered{conn, time.Now()}
	}
}

func startMuteOnce(t *testing.T, hub *natsserver.Server, nth int64) (url string, listener *muteOnce) {
	t.Helper()
	target, err := neturl.Parse(strings.Replace(hub.WebsocketURL(), "ws://", "http://", 1))
	require.NoError(t, err)
	front := httptest.NewUnstartedServer(httputil.NewSingleHostReverseProxy(target))
	listener = &muteOnce{Listener: front.Listener, nth: nth, mute: make(chan unanswered, 1)}
	front.Listener = listener
	front.StartTLS()
	t.Cleanup(front.Close)
	return strings.Replace(front.URL, "https://", "wss://", 1), listener
}

func TestAReaderGoesOnFromAServerThatNeverAnswersItsTLSHandshake(t *testing.T) {
	const child = "AUDIT_READER_TRUSTS_THE_TEST_SERVER"
	if os.Getenv(child) != "1" {
		t.Parallel()
		trusted := httptest.NewTLSServer(nil)
		defer trusted.Close()
		roots := filepath.Join(t.TempDir(), "roots.pem")
		require.NoError(t, os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: trusted.Certificate().Raw}), 0o600))
		binary, err := os.Executable()
		require.NoError(t, err)
		const casesAtOnce = "GOMAXPROCS=3"
		stdout, stderr, err := testwait.RunChild(t, binary, 40*time.Second,
			"^TestAReaderGoesOnFromAServerThatNeverAnswersItsTLSHandshake$", child+"=1", "SSL_CERT_FILE="+roots, casesAtOnce)
		require.NoError(t, err, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
		return
	}
	for _, row := range []struct {
		name           string
		mute           int64
		second, renews bool
		first, others  int64
	}{
		{"alone, the reader's next attempt reaches it", 1, false, false, 2, 0},
		{"before a second server, the same attempt reaches that one", 1, true, false, 1, 1},
		{"at a renewal, the reader reads on and takes the second server", 2, true, true, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub, err := natsserver.NewServer(&natsserver.Options{
				Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
				Websocket: natsserver.WebsocketOpts{Host: "127.0.0.1", Port: -1, NoTLS: true},
			})
			require.NoError(t, err)
			hub.Start()
			t.Cleanup(hub.Shutdown)
			require.True(t, hub.ReadyForConnections(testwait.UntilGiveUp(t)))
			url, first := startMuteOnce(t, hub, row.mute)
			servers, others := []string{url}, &muteOnce{}
			if row.second {
				url, others = startMuteOnce(t, hub, 0)
				servers = append(servers, url)
			}

			publisher, err := nats.Connect(hub.ClientURL(), nats.NoReconnect())
			require.NoError(t, err)
			t.Cleanup(publisher.Close)
			var sent atomic.Int64
			flowing, flowed := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(flowed)
				ticker := time.NewTicker(50 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-flowing:
						return
					case <-ticker.C:
						event := audited(fmt.Sprintf("e-%d", sent.Load()), "$JS.API.STREAM.DELETE.ONE")
						event.Subject = natsgrant.AuditSubject
						if publisher.PublishMsg(event) == nil {
							sent.Add(1)
						}
					}
				}
			}()
			stop := sync.OnceFunc(func() {
				close(flowing)
				<-flowed
			})
			t.Cleanup(stop)

			makers, err := NewMakers([]string{"dispatch/example"})
			require.NoError(t, err)
			out, log := &output{}, &output{}
			timing, token, connected := quick, natscred.TokenReader(tokenText(fenceCredential)), 1
			if row.renews {
				timing.RenewBefore, connected = 2*connectTimeout, 2
				soon, later := string(expiringToken(time.Now().Add(timing.RenewBefore+4*time.Second))), string(expiringToken(time.Now().Add(time.Hour)))
				token = &sequenceToken{values: []string{soon, later, later, later}}
			}
			r := New(Config{
				Servers: servers, Token: token, Replica: "reader-0", Makers: makers,
				Out: out, Log: slog.New(slog.NewJSONHandler(log, nil)), Timing: timing,
			})
			connections := func() (ids []uint64) {
				connz, err := hub.Connz(nil)
				require.NoError(t, err)
				for _, connection := range connz.Conns {
					if connection.Name == "envoy-audit-reader reader-0" {
						ids = append(ids, connection.Cid)
					}
				}
				return ids
			}
			ctx, cancel := context.WithCancel(t.Context())
			ended := make(chan error, 1)
			go func() { ended <- r.Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the reader to stop", ended)
			})

			silent := testwait.Receive(t, "the attempt that the server never answers", first.mute)
			t.Cleanup(func() { _ = silent.Close() })
			before := connections()
			testwait.WithinPolling(t, 2*connectTimeout, 10*time.Millisecond, "the reader to go on from the silent server", func() bool {
				return strings.Count(log.String(), "connected to the hub") == connected
			})
			require.Equal(t, []int64{row.first, row.others}, []int64{first.taken.Load(), others.taken.Load()}, "the connections that each server took")
			if row.renews {
				require.Len(t, before, 1)
				testwait.Until(t, "the reader to read on the replacement alone", func() ([]uint64, bool) {
					now := connections()
					return now, len(now) == 1 && now[0] != before[0]
				})
			}
			took := time.Now()

			testwait.Until(t, "two heartbeats that count after that", func() (string, bool) {
				counting := 0
				for _, beat := range out.lines(t, "heartbeat") {
					if beat.Start.After(took) && beat.EventsRead > 0 && beat.EventsDropped == 0 {
						counting++
					}
				}
				return out.String() + log.String(), counting >= 2
			})
			stop()
			require.NoError(t, publisher.Flush())
			last := fmt.Sprintf("e-%d", sent.Load()-1)
			testwait.Until(t, "the line of the last event", func() (string, bool) {
				return out.String() + log.String(), strings.Contains(out.String(), `"event_id":"`+last+`"`)
			})
			require.Empty(t, out.lines(t, "gap"), "%s", log)
			writes := out.lines(t, "write")
			for i, write := range writes {
				require.Equal(t, fmt.Sprintf("e-%d", sent.Load()-int64(len(writes)-i)), write.EventID, "the reader missed an event or wrote one twice")
			}
			if !row.renews {
				return
			}
			meanwhile, beats := 0, out.lines(t, "heartbeat")
			for i, beat := range beats {
				if i > 0 {
					require.Equal(t, beats[i-1].End, beat.Start, "a minute without a heartbeat")
				}
				if beat.End.After(silent.began) && beat.Start.Before(took) {
					meanwhile++
					require.True(t, beat.EventsRead > 0 && beat.EventsDropped == 0, "the minute from %s does not count while the renewal waits", beat.Start)
				}
			}
			require.GreaterOrEqual(t, meanwhile, int(connectTimeout/timing.Minute))
		})
	}
}

type closedOutput struct{}

func (closedOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestALineThatCannotBeWrittenEndsTheReader(t *testing.T) {
	t.Parallel()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	r := New(Config{Out: closedOutput{}, Replica: "reader-0", Makers: makers, Log: slog.New(slog.DiscardHandler), Timing: Deployed()})
	_, url := testnats.Start(t)
	r.current = &link{conn: testnats.Connect(t, url), events: make(chan *nats.Msg, 1), started: time.Now(), confirmed: time.Now()}
	r.current.events <- audited("e-1", "$JS.API.STREAM.DELETE.ONE")
	ctx := testwait.Context(t)
	require.ErrorIs(t, r.Run(ctx), io.ErrClosedPipe)
	require.NoError(t, ctx.Err(), "the reader read on after a line that it could not write")
}

type tokenText string

func (text tokenText) Read() (string, error) { return string(text), nil }

func TestATokenThatEndsFirstIsReplacedByALaterOneAlone(t *testing.T) {
	t.Parallel()
	token := func(end string) tokenText { return expiringToken(at(end)) }
	renewing := func(t *testing.T, started, connected, end string, held tokenText) *driven {
		t.Helper()
		d, _, _ := fenceDriven(t)
		url, _ := newFencePeer(t)
		d.config.Servers, d.config.Token = []string{url}, held
		d.current.started, d.current.connected, d.current.tokenExpiry = at(started), at(connected), at(end)
		return d
	}
	for _, row := range []struct {
		name, current, before, due string
		held                       map[string]bool
	}{
		{"early limiting token", "600s", "118.9s", "119s", map[string]bool{"600s": false, "580s": false, "601s": true}},
		{"token renewal boundary", "840s", "286.9s", "287s", map[string]bool{"840s": false, "620s": false, "841s": true}},
		{"nominal renewal boundary", "840s", "286.9s", "330s", map[string]bool{"840s": false, "620s": false, "841s": true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for held, want := range row.held {
				d := renewing(t, "0s", "0s", row.current, token(held))
				require.False(t, d.renewsAt(t, row.before))
				require.Equal(t, want, d.renewsAt(t, row.due), "the file holds a token that ends at %s", held)
				if want {
					d.presents(t, held)
				}
			}
		})
	}
	t.Run("user life does not require a later token", func(t *testing.T) {
		d := renewing(t, "0s", "0s", "960s", token("960s"))
		require.False(t, d.renewsAt(t, "329s"))
		require.True(t, d.renewsAt(t, "330s"), "the shortest draw ends at 630s, leaving the whole 300s handover margin")
		d.presents(t, "960s")
	})
	t.Run("lame duck does not require a later token", func(t *testing.T) {
		d := renewing(t, "0s", "0s", "840s", token("840s"))
		require.False(t, d.renewsAt(t, "100s"))
		d.current.lameDuck = true
		require.True(t, d.renewsAt(t, "100s"))
		d.presents(t, "840s")
	})
	t.Run("admission interval keeps an ambiguous token limiting", func(t *testing.T) {
		d := renewing(t, "0s", "4s", "902s", token("902s"))
		require.False(t, d.renewsAt(t, "328s"))
		require.False(t, d.renewsAt(t, "330s"), "902 can limit a user admitted within 0..4")
		d.config.Token = token("903s")
		require.True(t, d.renewsAt(t, "330s"))
		d.presents(t, "903s")
	})
	t.Run("whole-second expiry schedules no later than the earliest feasible end", func(t *testing.T) {
		d := renewing(t, "0.9s", "4s", "960s", token("960s"))
		require.False(t, d.renewsAt(t, "329.9s"))
		require.True(t, d.renewsAt(t, "330s"))
		d.presents(t, "960s")
	})
	t.Run("a request received within a second of the dial leaves the whole margin", func(t *testing.T) {
		d := renewing(t, "0.9s", "4s", "840.5s", token("841s"))
		drawn := natscred.ShortestCalloutLife(840500*time.Millisecond - 1900*time.Millisecond)
		end := at("0s").Add((drawn + time.Second - 1).Truncate(time.Second))
		require.Equal(t, at("588s"), end, "the hub asks at 0.9s and the auth service receives that at 1.9s")
		require.True(t, d.renewsAt(t, "287.1s"))
		require.GreaterOrEqual(t, end.Sub(at("287.1s")), d.config.Timing.RenewBefore)
		d.presents(t, "841s")
	})
	t.Run("the presented credential satisfies the limiting-token condition", func(t *testing.T) {
		d := drive(t)
		d.config.Servers = []string{d.url}
		d.current = d.link(t, "0s")
		d.current.tokenExpiry = at("840s")
		d.config.Token = &sequenceToken{values: []string{string(token("841s")), string(token("800s"))}}
		d.at, d.dialNext = at("540s"), time.Time{}
		d.tend(t.Context())
		d.acceptsToken(t)
		made := testwait.Receive(t, "the conditional rollback dial", d.dialled)
		require.NoError(t, made.err)
		t.Cleanup(made.link.close)
		require.True(t, at("841s").Equal(made.link.tokenExpiry), "CONNECT must use the credential the gate selected")
		require.Len(t, d.config.Token.(*sequenceToken).values, 1, "the independent rollback read must remain unused")
	})
	t.Run("a failed token read holds only token-limited renewal", func(t *testing.T) {
		d := renewing(t, "0s", "4s", "840s", "")
		failed := &sequenceToken{err: io.ErrUnexpectedEOF}
		log := &written{}
		d.config.Log = slog.New(slog.NewJSONHandler(log, nil))
		tends := func(clock string, held natscred.TokenReader) bool {
			d.at, d.config.Token = at(clock), held
			d.tend(t.Context())
			if d.acquiring {
				d.acceptsToken(t)
			}
			return d.dialling
		}
		d.dialNext = time.Time{}
		require.False(t, tends("540s", failed))
		require.Contains(t, log.String(), "the audit reader keeps its connection")
		require.False(t, tends("544.9s", token("841s")), "the retry waits its 5 seconds")
		require.False(t, tends("545s", token("840s")), "an unchanged token renews nothing")
		d.current.lameDuck = true
		require.False(t, tends("550s", failed))
		require.False(t, tends("554.9s", token("840s")), "a lame duck keeps the same retry")
		require.True(t, tends("555s", token("840s")), "a lame duck takes the same token once it can be read")
		d.presents(t, "840s")
	})
	t.Run("a failed token read backs off a reconnect", func(t *testing.T) {
		d := renewing(t, "0s", "0s", "840s", "")
		d.current, d.config.Token = nil, &sequenceToken{err: io.ErrUnexpectedEOF}
		require.False(t, d.renewsAt(t, "540s"))
		require.Equal(t, at("540.1s"), d.dialNext)
		require.False(t, d.renewsAt(t, "540.1s"))
		require.Equal(t, at("540.3s"), d.dialNext, "a second failure doubles the wait")
		d.config.Token = token("800s")
		require.True(t, d.renewsAt(t, "540.3s"))
		d.presents(t, "800s")
	})
}

type sequenceToken struct {
	values []string
	err    error
}

func (s *sequenceToken) Read() (string, error) {
	if s.err != nil {
		return "", s.err
	}
	value := s.values[0]
	s.values = s.values[1:]
	return value, nil
}

type advancingOutput struct {
	*written
	before func()
}

func (out advancingOutput) Write(line []byte) (int, error) {
	out.before()
	return out.written.Write(line)
}

func TestAQuietHandoverWaitsForAnEventSharedByBothConnections(t *testing.T) {
	t.Parallel()
	d := drive(t)
	before, after := d.link(t, "0s"), d.link(t, "60s")
	d.current = before
	d.reads(before, "10s", "first")
	d.adopt(dialled{link: after})
	d.reads(after, "63s", "only on the new connection")
	d.tends(t, "80s")
	require.Same(t, before, d.current)
	require.Same(t, after, d.next, "a quiet hub need not replace a connection that lacks no event")
	d.reads(before, "81s", "a shared event")
	d.tends(t, "81.1s")
	require.Same(t, before, d.current, "the new connection has not read the old one's event")
	d.reads(after, "81.2s", "a shared event")
	d.tends(t, "83.3s")
	require.Same(t, after, d.current)
	require.Nil(t, d.next)
	require.Empty(t, d.out.gaps(t))
}

func TestANewConnectionThatLacksAnEventIsReplacedAfterItsWait(t *testing.T) {
	t.Parallel()
	d := drive(t)
	before, after := d.link(t, "0s"), d.link(t, "60s")
	d.current = before
	d.reads(before, "10s", "first")
	d.adopt(dialled{link: after})
	d.reads(before, "63s", "never on the new connection")
	d.tends(t, "69.9s")
	require.Same(t, after, d.next, "the wait of 5 seconds after the comparison has not ended")
	d.tends(t, "70s")
	require.Nil(t, d.next, "the new connection still lacks an event that the old one read")
	require.Same(t, before, d.current)
	require.Empty(t, d.out.gaps(t))
}
