//go:build natslive

package core_test

import (
	"regexp"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

// serverDefaultAuthTimeout is nats-server's authorization timeout, in seconds, when the
// configuration sets none (v2.15.1 server/const.go AUTH_TIMEOUT).
const serverDefaultAuthTimeout = 2

// calloutAnswerBudget is how soon the auth service must answer: the budget core/nats_callout.go and
// the README state, half a second inside the client's first PING.
const calloutAnswerBudget = 1500 * time.Millisecond

// renderedTimeout is the authorization timeout, in seconds, that text sets, or nats-server's
// default when it sets none, as the callout block does.
func renderedTimeout(t *testing.T, text string) int {
	t.Helper()
	match := regexp.MustCompile(`(?m)^  timeout: (\d+)$`).FindStringSubmatch(text)
	if match == nil {
		return serverDefaultAuthTimeout
	}
	seconds, err := strconv.Atoi(match[1])
	require.NoError(t, err)
	return seconds
}

// TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient: a nats.go client is the client every
// Go service of this repository connects with, and it is admitted only if the auth service's
// answer reaches it inside the time the block lets the service take. The server sends a client its
// first PING after firstClientPingInterval (2 s, plus up to 20%: server/client.go
// setFirstPingTimer), also while the client's CONNECT still waits for the callout, and nats.go's
// handshake reads anything but PONG as an error ("nats: expected 'PONG', got 'PING'"). nats-server
// 2.15.1 reads no configuration key that lengthens that first ping (DisableShortFirstPing is
// `json:"-"` in server/opts.go), and nats.go v1.55.0 keeps the unexpected-protocol refusal in
// connection initialization (`nats.go:2942-3306`). So the block renders no timeout, the server's
// default of 2 s stands, and the service's budget is 1.5 s.
//
// The rig includes response preparation in each row's callback-to-publish target: 0.5 s before
// the rendered timeout, and at the stated 1.5 s budget. A rendered timeout of 3 s or more moves the
// first row's target to 2.5 s or later, beyond the first-PING boundary. The rig logs its local
// phases; only the successful client connection establishes that the server admitted the client.
// The in-process rig turns the short first PING off on a server with a callout, so this test keeps
// it on (testnats.KeepShortFirstPing) to preserve the race it checks.
func TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient(t *testing.T) {
	// Not parallel: the 1.5 s answer must arrive inside nats-server's 2 s auth timeout under CPU load.
	rig := newCalloutRig(t, false)
	text := rig.render(t, true)
	timeout := renderedTimeout(t, text)
	for _, row := range []struct {
		name  string
		delay time.Duration
	}{
		{"0.5 s before the rendered timeout", time.Duration(timeout)*time.Second - 500*time.Millisecond},
		{"at the stated budget", calloutAnswerBudget},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := rig.startOn(t, text, row.delay, testnats.KeepShortFirstPing())
			before := rig.requests.Load()
			start := time.Now()
			conn, err := testnats.ConnectSeed(t, uri, "", natsgo.Token(sessionToken), natsgo.Timeout(time.Duration(timeout+5)*time.Second))
			require.NoError(t, err, "the auth service's configured callback-to-publish target was %s against the rendered timeout of %d s, and the client was refused after %s",
				row.delay, timeout, time.Since(start).Round(100*time.Millisecond))
			conn.Close()
			rig.requireRequests(t, before+1, "the client was sent to the callout")
		})
	}
}
