package fanoutcmd

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

// The server hangs up after a minute, so a connect that has no limit fails the test and does not
// hang it.
func TestMarksCommandsGiveUpAtTheirConnectTimeoutOnAServerThatNeverAnswersTheTLSHandshake(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	seedFile, tokenFile := filepath.Join(t.TempDir(), "seed"), filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(seedFile, seed, 0o600))
	require.NoError(t, os.WriteFile(tokenFile, []byte("a-token"), 0o600))
	silent := natsconn.DialFunc(func(context.Context, string, string) (net.Conn, error) {
		conn, server := net.Pipe()
		time.AfterFunc(time.Minute, func() { _ = server.Close() })
		go func() { _, _ = io.Copy(io.Discard, server) }()
		return conn, nil
	})
	for _, row := range []struct{ name, tokenFile, seedFile string }{
		{name: "with an operator's token", tokenFile: tokenFile},
		{name: "with a static user's seed", seedFile: seedFile},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				_, err := connectMarks("wss://nats.example.test", row.tokenFile, row.seedFile, "", nats.SetCustomDialer(silent), nats.SkipHostLookup())
				require.Equal(t, 10*time.Second, time.Since(began), "the time the connect took, which ended with %v", err)
				require.ErrorIs(t, err, os.ErrDeadlineExceeded)
			})
		})
	}
}
