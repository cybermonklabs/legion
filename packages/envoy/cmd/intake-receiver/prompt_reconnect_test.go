package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestTheReceiverIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.StartEndingLogins(t, "intake-receiver/-/*")
	conn, err := bus.Dial(name, []string{hub.URL()}, hub.Environment, append(dialOptions(), bus.WithReconnectWait(time.Hour))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	hub.RequireBackAfterTwoCuts(t, name, conn.IsConnected)
}
