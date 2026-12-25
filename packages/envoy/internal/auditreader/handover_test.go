package auditreader

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheOldConnectionStaysUntilTheNewOneReadsItsEvents(t *testing.T) {
	t.Parallel()
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	r := New(Config{Out: &written{}, Replica: "reader-0", Makers: makers, Timing: Deployed()})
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
	r.next, r.dialNext = after, at("24h")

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
