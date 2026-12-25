package auditreader

import (
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOldConnectionStaysUntilTheNewOneReadsItsEvents(t *testing.T) {
	t.Parallel()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	r := New(Config{Out: &written{}, Replica: "reader-0", Makers: makers, Log: slog.New(slog.DiscardHandler), Timing: Deployed()})
	_, url := testnats.Start(t)
	made := func(at time.Time) *link {
		return &link{
			conn: testnats.Connect(t, url), events: make(chan *nats.Msg), closed: make(chan closure), lame: make(chan struct{}),
			started: at, confirmed: at, checked: at, ids: map[string]struct{}{}, missing: map[string]struct{}{},
		}
	}
	event := func(id string) *nats.Msg {
		return &nats.Msg{Data: fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"subject":"$JS.API.INFO"}`, id)}
	}
	reads := func(l *link, clock string, ids ...string) {
		for _, id := range ids {
			r.take(l, event(id), at(clock))
		}
	}
	before, after := made(at("0s")), made(at("60s"))
	r.current = before
	reads(before, "10s", "first")
	r.dialNext = at("24h")
	r.adopt(dialled{link: after})
	require.Same(t, before, r.current, "the reader closed its old connection before the new one read an event")

	stays := func(clock, why string) {
		t.Helper()
		r.tend(t.Context(), at(clock))
		require.Same(t, before, r.current, "%s, the reader closed its old connection: %s", clock, why)
	}
	reads(after, "60.1s", "one")
	reads(before, "60.1s", "one", "sent before a server knew of the new connection")
	stays("60.2s", "the new one read one event, and no time has passed")
	reads(before, "63s", "two", "three")
	reads(after, "63s", "two")
	stays("65s", "the new one lacks an event that the old one read")
	reads(after, "65.1s", "four")
	stays("65.2s", "the new one read a later event and still lacks one")
	reads(after, "65.3s", "three")
	r.tend(t.Context(), at("65.4s"))
	require.Same(t, after, r.current, "the reader keeps its old connection once the new one read each of its events")
	require.Nil(t, r.next)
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
