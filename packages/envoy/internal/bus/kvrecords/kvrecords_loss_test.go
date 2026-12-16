package kvrecords_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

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
// the server's replies, so its answer is withheld, and the proxy then cuts the connection. The copy
// answers bus.ErrRequestLostWithConnection within a second of nats.go's report of the drop, read
// from a status listener registered before the cut, while the connection is still down, and
// writes nothing. The time from the cut is logged for diagnosis alone.
//
// At the base, request's nats.go request (RequestWithContext) waits through the drop, since
// nats.go fails no request that waits for its reply when its connection drops, and the copy waits
// out its own bound, requestTimeout, and fails at the loss's assertion.
func TestARecordsCopyWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	adminSeed, adminKey := testnats.User(t)
	operatorSeed, operatorKey := testnats.User(t)
	config := "jetstream {}\nauthorization {\n  users = [\n    " +
		userEntry(adminKey, natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}) + "\n    " +
		userEntry(operatorKey, natsgrant.Operator(natsgrant.OperatorPhaseReleased)) + "\n  ]\n}\n"
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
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
	operator, err := testnats.ConnectSeed(t, proxy.URL(), operatorSeed, nats.CustomInboxPrefix(natsgrant.OperatorInbox), reconnects)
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
	require.NoError(t, admin.Flush())
	dropped := make(chan time.Time, 1)
	reports := operator.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	t.Cleanup(func() { operator.RemoveStatusListener(reports) })
	go func() {
		if _, open := <-reports; open {
			dropped <- time.Now()
		}
	}()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "copy")
	proxy.FreezeServerReplies()
	type answer struct {
		err error
		at  time.Time
	}
	answered := make(chan answer, 1)
	go func() {
		_, err := kvrecords.Write(t.Context(), operator, bucket, dir, key)
		answered <- answer{err, time.Now()}
	}()
	select {
	case <-arrived:
	case got := <-answered:
		t.Fatalf("the copy answered %v before its info request reached the server", got.err)
	case <-testwait.Context(t).Done():
		t.Fatal("gave up waiting for the copy's info request to reach the server while its reply is frozen")
	}
	cut := time.Now()
	proxy.Cut()
	got := testwait.Receive(t, "the copy's answer after the cut", answered)
	afterReport := got.at.Sub(testwait.Receive(t, "nats.go's report of the operator connection's drop", dropped))
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the copy answered %v, want bus.ErrRequestLostWithConnection", got.err)
	}
	// The bound tells an answer at the drop from one at the copy's own bound, requestTimeout (10 s),
	// which a request the drop did not end waits out. It is a second because the answer at the drop
	// is late on a loaded machine: on one at a load average near 800, one answer of 2,600 came
	// 162.6 ms after nats.go's report, and every other within 16 ms.
	if afterReport > time.Second {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 1 s", afterReport)
	}
	if operator.IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
	_, statErr := os.Stat(dir)
	require.ErrorIs(t, statErr, fs.ErrNotExist, "the copy the loss ended left a directory")
}
