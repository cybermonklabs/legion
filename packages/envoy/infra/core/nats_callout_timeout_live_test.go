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

// TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient guards the rendered authorization
// timeout and the auth service's stated answer budget with a real nats.go client on the hub image.
// The block leaves the server's default 2 s timeout in place. The handshake of nats.go v1.56.0 and
// earlier also rejects the server's first PING, which can arrive from 2 s even while CONNECT waits
// for the callout; the nats.go this module pins answers it (nats-io/nats.go#2301), and the budget
// is kept for clients built on an earlier one.
//
// The rig includes response preparation in each row's callback-to-publish target: 0.5 s before
// the rendered timeout, and at the stated 1.5 s budget. A rendered timeout of 3 s or more moves the
// first row's target to 2.5 s or later, beyond the first-PING boundary. The rig logs its local
// phases; only the successful client connection establishes that the server admitted the client.
//
//nolint:paralleltest // the 1.5 s answer must arrive inside nats-server's 2 s auth timeout on a one-CPU container.
func TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient(t *testing.T) {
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
			uri := rig.startOn(t, text, row.delay)
			before := rig.requests.Load()
			start := time.Now()
			// ConnectSeed's own connect timeout, which the test's deadline sets: the server's verdict,
			// its admission or its refusal at the rendered timeout, decides the row, not the client
			// giving up first.
			conn, err := testnats.ConnectSeed(t, uri, "", natsgo.Token(sessionToken))
			require.NoError(t, err, "the auth service's configured callback-to-publish target was %s against the rendered timeout of %d s, and the client was refused after %s",
				row.delay, timeout, time.Since(start).Round(100*time.Millisecond))
			conn.Close()
			rig.requireRequests(t, before+1, "the client was sent to the callout")
		})
	}
}
