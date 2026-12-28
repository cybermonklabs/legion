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

// A connection that leaves one read unanswered is asked nothing more: each read after it answers at
// once that there is none, until the connection has changed or unansweredReadRest has passed.
func TestAKeptExpiryReaderAsksASilentConnectionOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again func(proxy *testnats.Proxy, reads *clocktest.Fake)
	}{
		{"until it changes", func(proxy *testnats.Proxy, _ *clocktest.Fake) { proxy.Cut(); proxy.Restore() }},
		{"until its rest is over", func(_ *testnats.Proxy, reads *clocktest.Fake) { reads.Advance(unansweredReadRest) }},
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
			answered := func() {
				t.Helper()
				testwait.Until(t, "the reader to hand the notice over", func() (error, bool) {
					read, err := reader.Next(ctx, 1)
					return err, err == nil && read.Sequence == stored.Sequence
				})
			}
			answered()

			withheld := proxy.Withhold(storedMessageAPI, "")
			bounds := clocktest.New(time.Time{})
			bounded, cancel := bounds.WithTimeout(ctx, time.Second)
			defer cancel()
			silent := make(chan error, 1)
			go func() {
				_, err := reader.Next(bounded, 1)
				silent <- err
			}()
			testwait.Receive(t, "the read reaching the proxy", withheld.Held())
			bounds.Advance(time.Second)
			require.ErrorIs(t, testwait.Receive(t, "the read past its bound", silent), context.DeadlineExceeded)
			reads.Advance(unansweredReadRest - 1)
			_, err = reader.Next(ctx, 1)
			require.ErrorIs(t, err, nats.ErrDisconnected, "the read after the unanswered one")

			withheld.Release()
			row.again(proxy, reads)
			answered()
		})
	}
}
