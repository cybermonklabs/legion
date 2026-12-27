package auditreader

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func expiringToken(end time.Time) tokenText {
	return tokenText("e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, end.Unix())) + ".c2ln")
}

type heldToken struct {
	asked, release chan struct{}
	once           sync.Once
	calls, active  atomic.Int64
	concurrent     atomic.Bool
	value          string
	err            error
}

func newHeldToken(end time.Time) *heldToken {
	return &heldToken{asked: make(chan struct{}), release: make(chan struct{}), value: string(expiringToken(end))}
}

func (h *heldToken) Read() (string, error) {
	h.calls.Add(1)
	if h.active.Add(1) != 1 {
		h.concurrent.Store(true)
	}
	defer h.active.Add(-1)
	h.once.Do(func() { close(h.asked) })
	<-h.release
	return h.value, h.err
}

type heldRenewal struct {
	*driven
	before            *link
	peer, replacement *fencePeer
	token             *heldToken
	out, log          *output
	base, end         time.Time
	clock             atomic.Int64
	answer, stop      func()
	server            *httptest.Server
}

func runWithHeldToken(t *testing.T, end time.Duration) *heldRenewal {
	t.Helper()
	d, peer, _ := fenceDriven(t)
	url, replacement := newFencePeer(t)
	base := time.Now().UTC().Truncate(time.Minute)
	h := &heldRenewal{
		driven: d, before: d.current, peer: peer, replacement: replacement, token: newHeldToken(base.Add(end)),
		out: &output{}, log: &output{}, base: base, end: base.Add(end),
	}
	h.answer = sync.OnceFunc(func() { close(h.token.release) })
	d.config.Servers, d.config.Token = []string{url}, h.token
	d.config.Timing.Ping = time.Hour
	d.config.Log = slog.New(slog.NewJSONHandler(h.log, nil))
	d.config.Out, d.ledger.out = h.out, h.out
	h.turns("55s")
	d.now = func() time.Time { return time.Unix(0, h.clock.Load()).UTC() }
	d.ledger.counting, d.ledger.heartbeatFrom, d.ledger.readingSince = base, base, base
	d.ledger.eventsRead, d.ledger.lastRead, d.ledger.counted = 1, h.after("55s"), true
	d.current.started, d.current.connected, d.current.confirmed, d.current.checked = base, base, base, base
	d.current.earned, d.current.currentSince, d.current.lastEvent = base, base, h.after("55s")
	d.current.tokenExpiry, d.dialNext = h.after("300s"), time.Time{}
	d.current.lame = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var ended error
	go func() {
		defer close(done)
		ended = d.Run(ctx)
	}()
	h.stop = func() {
		cancel()
		testwait.Receive(t, "the reader to stop", done)
		require.NoError(t, ended)
	}
	t.Cleanup(func() {
		defer h.answer()
		cancel()
		testwait.ReceiveInCleanup(t, "the reader to stop", done)
	})
	h.server = httptest.NewServer(readyz(d.Reader))
	t.Cleanup(h.server.Close)
	testwait.Receive(t, "the read of the token for a renewal", h.token.asked)
	return h
}

func (h *heldRenewal) after(clock string) time.Time { return h.base.Add(at(clock).Sub(noon)) }

func (h *heldRenewal) turns(clock string) { h.clock.Store(h.after(clock).UnixNano()) }

func (h *heldRenewal) readyz(t *testing.T) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, h.server.URL+"/readyz", nil)
	require.NoError(t, err)
	response, err := h.server.Client().Do(request)
	require.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	return response.StatusCode, string(body)
}

func (h *heldRenewal) isReady(t *testing.T, why string) {
	t.Helper()
	status, body := h.readyz(t)
	require.Equal(t, http.StatusOK, status, "%s: %s", why, body)
}

func (h *heldRenewal) writes(t *testing.T, peer *fencePeer, id string) {
	t.Helper()
	peer.send(id)
	testwait.Until(t, "the line of "+id, func() (string, bool) {
		text := h.out.String()
		return text, strings.Contains(text, `"event_id":"`+id+`"`)
	})
}

func (h *heldRenewal) minute(t *testing.T) line {
	t.Helper()
	beats := testwait.Until(t, "the heartbeat of the first minute", func() ([]line, bool) {
		beats := h.out.lines(t, "heartbeat")
		return beats, len(beats) == 1
	})
	require.Equal(t, h.base, beats[0].Start)
	return beats[0]
}

func (h *heldRenewal) stillHeld(t *testing.T) {
	t.Helper()
	require.EqualValues(t, 1, h.token.calls.Load(), "a held read starts no other")
	require.EqualValues(t, 1, h.token.active.Load())
	h.replacement.mu.Lock()
	defer h.replacement.mu.Unlock()
	require.Nil(t, h.replacement.conn, "no credential has been accepted for a CONNECT")
}

func (h *heldRenewal) connects(t *testing.T) {
	t.Helper()
	h.answer()
	testwait.Receive(t, "the subscription of the connection the token admits", h.replacement.subscriptionPing)
	require.EqualValues(t, 1, h.token.calls.Load(), "CONNECT takes the credential already read")
	testwait.Until(t, "the reader to adopt the connection", func() (string, bool) {
		log := h.log.String()
		return log, strings.Contains(log, "the audit reader connected to the hub")
	})
}

func (h *heldRenewal) ends(t *testing.T) {
	t.Helper()
	h.stop()
	require.NotNil(t, h.current)
	require.NotSame(t, h.before, h.current)
	require.True(t, h.end.Equal(h.current.tokenExpiry), "the reader ends on the connection of the token it read")
	require.Nil(t, h.next)
	require.Nil(t, h.pending)
	require.False(t, h.dialling, "one renewal is enough")
	require.False(t, h.token.concurrent.Load())
	require.NotContains(t, h.out.String()+h.log.String(), h.token.value)
}

func (h *heldRenewal) handsOver(t *testing.T) {
	t.Helper()
	h.turns("181s")
	h.writes(t, h.replacement, "SHARED")
	h.peer.send("SHARED")
	h.writes(t, h.peer, "LAST_ON_THE_OLD")
	h.replacement.send("LAST_ON_THE_OLD")
	h.writes(t, h.replacement, "READ_ON_BOTH")
	h.turns("185s")
	testwait.Receive(t, "the old connection to end after the comparison", h.peer.ended)
	h.writes(t, h.replacement, "AFTER_THE_HANDOVER")
	h.ends(t)
	require.Empty(t, h.out.lines(t, "gap"))
}

func TestATokenFileThatDoesNotAnswerStopsNoReading(t *testing.T) {
	t.Parallel()
	h := runWithHeldToken(t, 900*time.Second)
	h.isReady(t, "while the token file does not answer")
	h.writes(t, h.peer, "WHILE_THE_FILE_WAITS")
	h.turns("61s")
	beat := h.minute(t)
	require.Equal(t, []int{2, 0}, []int{beat.EventsRead, beat.EventsDropped})
	h.isReady(t, "after a whole minute without an answer from the token file")
	h.stillHeld(t)
	h.connects(t)
	h.handsOver(t)
	require.EqualValues(t, 1, h.token.calls.Load())
}

func TestAReaderStopsWhileItsTokenFileDoesNotAnswer(t *testing.T) {
	t.Parallel()
	h := runWithHeldToken(t, 900*time.Second)
	h.writes(t, h.peer, "BEFORE_THE_STOP")
	h.stop()
	h.stillHeld(t)
	written := h.out.String()
	h.answer()
	testwait.Until(t, "the token read to finish its buffered handoff after stop", func() (int, bool) {
		queued := len(h.tokens)
		return queued, queued == 1
	})
	require.Equal(t, written, h.out.String())
	require.Same(t, h.before, h.current)
	require.True(t, h.current.conn.IsClosed())
	require.Nil(t, h.next)
	require.Nil(t, h.pending)
	require.EqualValues(t, 1, h.token.calls.Load())
	h.replacement.mu.Lock()
	defer h.replacement.mu.Unlock()
	require.Nil(t, h.replacement.conn, "a late token opens no connection")
}

func TestAReconnectTakesTheTokenAlreadyBeingRead(t *testing.T) {
	t.Parallel()
	h := runWithHeldToken(t, 300*time.Second)
	h.turns("56s")
	h.peer.mu.Lock()
	h.peer.closeAt = h.after("56s")
	err := h.peer.conn.Close()
	h.peer.mu.Unlock()
	require.NoError(t, err)
	unready := func(when string) {
		t.Helper()
		testwait.Until(t, "the reader to be unready "+when, func() (string, bool) {
			status, body := h.readyz(t)
			return body, status == http.StatusServiceUnavailable && strings.Contains(body, "not reading")
		})
	}
	unready("once its connection closed")
	h.turns("61s")
	h.minute(t)
	unready("through the minute's end")
	h.stillHeld(t)
	h.connects(t)
	h.turns("181s")
	h.writes(t, h.replacement, "RECONNECTED")
	h.ends(t)
	gaps := h.out.gaps(t)
	require.Len(t, gaps, 1)
	require.Equal(t, causeDisconnect, gaps[0].Cause)
	require.Equal(t, []time.Time{h.after("56s"), h.after("181s")}, []time.Time{gaps[0].Start, gaps[0].End})
}

func TestALameDuckTakesTheTokenAlreadyBeingRead(t *testing.T) {
	t.Parallel()
	h := runWithHeldToken(t, 300*time.Second)
	select {
	case h.before.lame <- struct{}{}:
	case <-testwait.Context(t).Done():
		t.Fatal("the reader takes no lame-duck notice while the token file does not answer")
	}
	h.isReady(t, "on a connection whose server is a lame duck")
	h.writes(t, h.peer, "ON_THE_LAME_DUCK")
	h.stillHeld(t)
	h.connects(t)
	h.handsOver(t)
}

func TestAHeldTokenReadIsNoOverlap(t *testing.T) {
	t.Parallel()
	d, peer, _ := fenceDriven(t)
	token := newHeldToken(at("900s"))
	defer close(token.release)
	d.config.Token = token
	d.current.connected, d.current.tokenExpiry = noon, at("300s")
	d.at, d.dialNext = at("55s"), time.Time{}
	d.tend(t.Context())
	testwait.Receive(t, "the read of the token for a renewal", token.asked)
	for _, row := range []struct{ read, end, id string }{{"59s", "60s", "FIRST"}, {"119s", "120s", "SECOND"}, {"179s", "180s", "THIRD"}} {
		d.receives(t, peer, row.read, row.id)
		d.at = at(row.end)
		d.tend(t.Context())
	}
	require.EqualValues(t, 1, token.calls.Load())
	require.False(t, d.ledger.has("FIRST"), "an event ages as it does without a renewal")
	require.True(t, d.ledger.has("THIRD"))
	require.Empty(t, d.dialReads)
	require.Empty(t, d.ledger.overlapIDs)
	require.Empty(t, d.ledger.prefixes)
	require.NoError(t, d.stop())
}

func TestATokenReadForOneConnectionReplacesNoOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{{"a later token", nil}, {"a failed read", io.ErrUnexpectedEOF}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, peer, _ := fenceDriven(t)
			token := newHeldToken(at("901s"))
			token.err = row.err
			answer := sync.OnceFunc(func() { close(token.release) })
			t.Cleanup(answer)
			d.config.Token = token
			before := d.current
			before.connected, before.tokenExpiry = noon, at("300s")
			d.at, d.dialNext = at("55s"), time.Time{}
			d.tend(t.Context())
			testwait.Receive(t, "the read of the token for the old connection", token.asked)
			after, _ := newFenceLink(t, 8)
			after.started, after.connected, after.confirmed, after.tokenExpiry = at("55s"), at("55s"), at("55s"), at("300s")
			d.adopt(dialled{link: after})
			closes(t, d, peer, "56s")
			answer()
			d.acceptToken(t.Context(), testwait.Receive(t, "the token read for the old connection", d.tokens))
			require.Same(t, after, d.current, "the close comes before the token")
			require.Nil(t, d.next)
			require.False(t, d.dialling)
			require.Equal(t, at("1s"), d.dialNext, "the close alone sets when the reader connects again")
		})
	}
}

func TestATokenReadKeepsTheReconnectTimeOfAClose(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{{"a failed read", io.ErrUnexpectedEOF}, {"a good token", nil}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, peer, _ := fenceDriven(t)
			token := newHeldToken(at("900s"))
			token.err = row.err
			answer := sync.OnceFunc(func() { close(token.release) })
			t.Cleanup(answer)
			d.config.Token = token
			d.current.started, d.current.connected, d.current.tokenExpiry = at("55s"), at("55s"), at("300s")
			d.at, d.dialNext = at("55s"), time.Time{}
			d.tend(t.Context())
			testwait.Receive(t, "the read of the token before the close", token.asked)
			closes(t, d, peer, "55.2s")
			answer()
			d.acceptsToken(t)
			require.Nil(t, d.current)
			require.False(t, d.dialling)
			require.Equal(t, at("56s"), d.dialNext)
			d.at = at("55.9s")
			d.tend(t.Context())
			require.False(t, d.acquiring, "the reader waits a second from its last connection's start")
			if row.err != nil {
				d.at = at("56s")
				d.tend(t.Context())
				require.True(t, d.acquiring)
				d.acceptsToken(t)
				require.EqualValues(t, 2, token.calls.Load())
			}
			require.False(t, token.concurrent.Load())
		})
	}
}

func closes(t *testing.T, d *driven, peer *fencePeer, clock string) {
	t.Helper()
	current := d.current
	peer.mu.Lock()
	peer.closeAt = at(clock)
	err := peer.conn.Close()
	peer.mu.Unlock()
	require.NoError(t, err)
	current.closed <- testwait.Receive(t, "the hub's close of the current connection", current.closed)
	d.at = at(clock)
}

func TestATokenReadCountsTowardsTheRetry(t *testing.T) {
	t.Parallel()
	d, _, _ := fenceDriven(t)
	token := newHeldToken(at("900s"))
	answer := sync.OnceFunc(func() { close(token.release) })
	t.Cleanup(answer)
	d.config.Servers, d.config.Token = []string{"nats://127.0.0.1:1"}, token
	d.current.connected, d.current.tokenExpiry = noon, at("300s")
	d.at, d.dialNext = at("55s"), time.Time{}
	d.tend(t.Context())
	testwait.Receive(t, "the read of the token for a renewal", token.asked)
	d.at = at("59s")
	answer()
	d.acceptsToken(t)
	require.True(t, d.dialling)
	made := testwait.Receive(t, "the refused CONNECT", d.dialled)
	require.Error(t, made.err)
	d.acceptDial(t.Context(), made)
	require.Equal(t, at("60s"), d.dialNext, "the next try comes 5 seconds after this one began")
}
