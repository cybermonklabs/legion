package auditreader

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	require.NoError(t, conn.FlushTimeout(2*time.Second))
	return &link{
		conn: conn, sub: sub, events: events, closed: make(chan closure, 1), lame: make(chan struct{}, 1),
		started: at(confirmed), confirmed: at(confirmed), checked: at(confirmed), ids: map[string]struct{}{}, missing: map[string]struct{}{},
	}
}

func audited(id, subject string) *nats.Msg {
	return &nats.Msg{Data: fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"subject":%q,"response":"{}"}`, id, subject)}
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

type closedOutput struct{}

func (closedOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestALineThatCannotBeWrittenEndsTheReader(t *testing.T) {
	t.Parallel()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	r := New(Config{Out: closedOutput{}, Replica: "reader-0", Makers: makers, Log: slog.New(slog.DiscardHandler), Timing: Deployed()})
	_, url := testnats.Start(t)
	r.current = &link{conn: testnats.Connect(t, url), events: make(chan *nats.Msg, 1), started: time.Now(), confirmed: time.Now()}
	r.current.events <- &nats.Msg{Data: []byte(`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"e-1","subject":"$JS.API.STREAM.DELETE.ONE","response":"{}"}`)}
	ctx := testwait.Context(t)
	require.ErrorIs(t, r.Run(ctx), io.ErrClosedPipe)
	require.NoError(t, ctx.Err(), "the reader read on after a line that it could not write")
}

type tokenText string

func (text tokenText) Read() (string, error) { return string(text), nil }

func TestATokenThatEndsFirstIsReplacedByALaterOneAlone(t *testing.T) {
	t.Parallel()
	token := func(end string) tokenText {
		return tokenText("e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, at(end).Unix())) + ".c2ln")
	}
	for held, want := range map[string]bool{"420s": false, "400s": false, "421s": true} {
		r := New(Config{Out: &written{}, Token: token(held), Log: slog.New(slog.DiscardHandler), Timing: Deployed()})
		r.current = &link{started: at("0s"), confirmed: at("0s"), tokenExpiry: at("420s")}
		require.False(t, r.wantsConnection(at("119s")), "more than the margin before the token's end")
		require.Equal(t, want, r.wantsConnection(at("121s")), "the file holds a token that ends at %s", held)
	}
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
