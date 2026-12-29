package natsauth_test

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
)

func TestAHubThatStopsAnsweringIsNoticedWithinSeconds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		connect func(t *testing.T, url string, options ...nats.Option) (*nats.Conn, error)
	}{
		{"no credential, through Connect", func(t *testing.T, url string, options ...nats.Option) (*nats.Conn, error) {
			return natsauth.Connect([]string{url}, "", t.Name(), options...)
		}},
		{"the service token, through ConnectService", func(t *testing.T, url string, options ...nats.Option) (*nats.Conn, error) {
			file := tokenFile(t, testnkeys.ServiceToken(daemonAccount, time.Now().Add(time.Hour)))
			return natsauth.ConnectService([]string{url}, file, natsauth.ServiceTokenFileKey, t.Name(), options...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out lockedBuffer
			conn, err := tc.connect(t, fakeServer(t, ""),
				natsauth.LogEvents(slog.New(slog.NewTextHandler(&out, nil))), natsauth.ReconnectForever())
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)

			quiet := time.Now()
			const within = 5 * time.Second
			for {
				connected, logged := conn.IsConnected(), strings.Contains(out.String(), "NATS connection lost")
				if !connected && logged {
					break
				}
				if waited := time.Since(quiet); waited > within {
					t.Fatalf("the connection was not reported lost within %s of the server going quiet: IsConnected = %t, the warning logged = %t; log: %s",
						waited, connected, logged, out.String())
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Logf("the cut was noticed %s after the server went quiet", time.Since(quiet))
		})
	}
}
