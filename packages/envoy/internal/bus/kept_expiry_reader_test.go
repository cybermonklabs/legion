package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read that has no answer is followed by unansweredReadRest in which each read answers at once that
// there is no connection, also on a new connection that would answer. Then the reader asks again.
func TestAKeptExpiryReaderAsksASilentConnectionOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(bound *clocktest.Fake, proxy *testnats.Proxy)
		want error
	}{
		{"past its deadline", func(bound *clocktest.Fake, _ *testnats.Proxy) { bound.Advance(time.Second) }, context.DeadlineExceeded},
		{"lost with its connection", func(_ *clocktest.Fake, proxy *testnats.Proxy) { proxy.Cut() }, nats.ErrDisconnected},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			_, url := testnats.Start(t)
			js, err := testnats.Connect(t, url).JetStream()
			require.NoError(t, err)
			_, err = js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{KeptExpiredSubjectPrefix + ">"}})
			require.NoError(t, err)
			stored, err := js.Publish(KeptExpiredSubject("silent"), []byte("{}"))
			require.NoError(t, err)
			proxy := testnats.StartProxy(t, url)
			reader, err := ConnectKeptExpiryReader([]string{proxy.URL()})
			require.NoError(t, err)
			t.Cleanup(reader.Close)
			reads := clocktest.New(time.Time{})
			reader.clock = reads
			requireRead := func() {
				t.Helper()
				read, err := reader.Next(ctx, 1)
				require.NoError(t, err)
				require.Equal(t, stored.Sequence, read.Sequence)
			}
			requireRead()

			withheld := proxy.Withhold(storedMessageAPI, "")
			changed := reader.client.ConnectionChanged()
			bound := clocktest.New(time.Time{})
			bounded, cancel := bound.WithTimeout(ctx, time.Second)
			defer cancel()
			unanswered := make(chan error, 1)
			go func() {
				_, err := reader.Next(bounded, 1)
				unanswered <- err
			}()
			testwait.Receive(t, "the read reaching the proxy", withheld.Held())
			row.end(bound, proxy)
			require.ErrorIs(t, testwait.Receive(t, "the unanswered read", unanswered), row.want)

			proxy.Cut()
			testwait.Receive(t, "the loss of the silent connection", changed)
			withheld.Release()
			proxy.Restore()
			testwait.Until(t, "the reader's new connection", func() (string, bool) {
				return "not connected", reader.client.Connected()
			})
			reads.Advance(unansweredReadRest - 1)
			_, err = reader.Next(ctx, 1)
			require.ErrorIs(t, err, nats.ErrDisconnected, "a read on the new connection before the rest is over")
			reads.Advance(1)
			requireRead()
		})
	}
}
