package kvrecords_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The operator's records copy, on the operator's connection
// behind a proxy, holding exactly Operator(OperatorPhaseReleased) and reconnecting as a client
// does after a drop, sends its first request, the stream's STREAM.INFO, while the proxy freezes
// the server's replies, so its answer is withheld, and the proxy then cuts the connection and
// refuses every reconnect until the copy has answered. The copy answers
// bus.ErrRequestLostWithConnection while the connection is still down, read on the copy's own
// goroutine as it returns (testnats.AnswerOn), and writes nothing. Its own bound is the test's
// give-up, so only the loss of its connection can answer it before then.
func TestARecordsCopyWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	adminSeed, adminKey := testnats.User(t)
	operatorSeed, operatorKey := testnats.User(t)
	// The operator connects through the proxy, which can be kept from answering its handshake:
	// nats-server closes a connection that must authenticate when its CONNECT has not come within the
	// auth timeout, 2 s by default (AUTH_TIMEOUT, server/const.go:122 in v2.15.4), armed once it has
	// sent the connection its INFO (server.go:4384-4386), and that one expiry ends a connect that
	// makes one pass (testnats.ConnectSeed), whatever the client's own timeout. So the auth timeout,
	// as the operator's connect timeout, is what is left until the give-up.
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  timeout: %q\n  users = [\n    ", testwait.UntilGiveUp(t).String()) +
		userEntry(adminKey, natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}) + "\n    " +
		userEntry(operatorKey, natsgrant.Operator(natsgrant.OperatorPhaseReleased)) + "\n  ]\n}\n"
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
	require.NoError(t, err)
	_, err = kv.Put("s-ses_a", []byte(`{"name":"consumer-a"}`))
	require.NoError(t, err)

	proxy := testnats.StartProxy(t, url)
	t.Cleanup(proxy.Restore)
	reconnects := func(options *nats.Options) error {
		options.AllowReconnect, options.MaxReconnect = true, -1
		return nil
	}
	operator, err := testnats.ConnectSeed(t, proxy.URL(), operatorSeed, nats.CustomInboxPrefix(natsgrant.OperatorInbox), reconnects, nats.Timeout(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	t.Cleanup(operator.Close)

	// The admin, straight on the server, sees the info request arrive.
	arrived := make(chan struct{}, 1)
	_, err = admin.Subscribe("$JS.API.STREAM.INFO.KV_"+bucket, func(*nats.Msg) {
		select {
		case arrived <- struct{}{}:
		default:
		}
	})
	require.NoError(t, err)
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))

	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "copy")
	proxy.FreezeServerReplies()
	answers := testnats.AnswerOn(t, operator, func(ctx context.Context) error {
		_, err := kvrecords.Write(ctx, operator, bucket, dir, key)
		return err
	}, nil)
	testwait.UntilBeforeAnswer(t, "the copy's info request to reach the server while its reply is frozen", "the copy", answers, func() (struct{}, bool) {
		select {
		case <-arrived:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	proxy.Cut()
	got := testwait.Receive(t, "the copy whose reply the drop lost to answer while the proxy refuses every reconnect", answers)
	testnats.RequireLostAnswer(t, "the copy whose reply the drop lost", got, bus.ErrRequestLostWithConnection)
	_, statErr := os.Stat(dir)
	require.ErrorIs(t, statErr, fs.ErrNotExist, "the copy the loss ended left a directory")
}
