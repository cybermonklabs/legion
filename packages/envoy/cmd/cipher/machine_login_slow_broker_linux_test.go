// packages/envoy/cmd/cipher/machine_login_slow_broker_linux_test.go
//go:build linux

// `machine login` (cmdMachineLogin, in process) through a real helper whose broker is slow to
// answer the device authorization the helper sends for it. The command waits
// helper.BrokerCallWait (30 s) for the login op, above the helper's own 20 s bound
// (helper.DefaultBrokerCallBound), so the helper's answer reaches it; a command that waits 10 s
// times out before the helper answers.
//
// Linux-only, for the real helper this runs against (internal/cipher/helper is //go:build
// linux). login and login-status are no peer ops, so this needs no SO_PEERPIDFD.
package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestMachineLoginPrintsItsCodeAgainstASlowBroker runs `machine login` in process through a real
// agent-secrets-helper whose broker holds the device authorization until the row opens its gate.
// The command and the helper's op run on one fake clock of the row's own. While the broker holds
// the request, the command has armed its wait for the login op at exactly 30 s and the helper its
// bound at 20 s, its timer at 21 s and its connection's deadline at 25 s; the row moves that clock
// 12 s, past a 10 s client wait, requires that the same four deadlines are still armed (nothing on
// the clock ended in the move) and that the command has not returned and has printed nothing, and
// opens the gate. The command then prints the broker's code, and the row requires that its first
// status read reaches the proxy while the command still runs; the login issues on the helper's
// poll, and the command exits 0.
//
// The named revert: give the login op a 10 s client wait (machine.go) in place of
// helper.BrokerCallWait, and the armed check fails at once, naming start+10s; past that check, the
// move of 12 s would end the command with an i/o timeout before the broker answered, the defect
// this client wait closes.
func TestMachineLoginPrintsItsCodeAgainstASlowBroker(t *testing.T) {
	// Not parallel: t.Setenv of AGENT_SECRETS_HELPER_SOCK and AGENT_SECRETS_APPROVE_URL, which cmdMachineLogin reads from the process.

	// The row's own durations, never read from the code under test: the client's wait for the
	// login op, the helper's bound on one broker-call op, how long after the bound the helper's
	// timer answers, how long after the timer the connection stays open for the answer's write,
	// how long the broker takes to answer, and the device interval it answers.
	const (
		clientWait     = 30 * time.Second
		opBound        = 20 * time.Second
		opSlack        = time.Second
		opSpare        = 4 * time.Second
		brokerDelay    = 12 * time.Second
		deviceInterval = time.Second
		userCode       = "ABCD-EFGH"
	)
	// arrived is set once the broker holds the helper's device authorization; gate lets it answer.
	var arrived atomic.Bool
	gate := make(chan struct{})
	openGate := sync.OnceFunc(func() { close(gate) })
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/device_authorization", func(w http.ResponseWriter, r *http.Request) {
		arrived.Store(true)
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		writeJSON(w, map[string]any{"device_code": "device-1", "user_code": userCode, "verification_uri": "https://s", "expires_in": 900, "interval": int(deviceInterval / time.Second)})
	})
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"access_token": "not-a-secret-access", "token_type": "DPoP", "expires_in": 900, "refresh_token": "not-a-secret-refresh",
			"credential_id": "cred-1", "credential_expires_at": time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)})
	})
	broker := httptest.NewServer(mux)
	t.Cleanup(broker.Close)

	start := time.Now()
	calls := clocktest.New(start)
	h := serveLoginHelper(t, broker.URL, "ada@example.com", deviceInterval, nil, func(srv *helper.Server) { srv.Clock = calls })
	var stdout, stderr cmdtest.LockedBuffer
	var exit int
	// done closes once cmdMachineLogin returns, and stays nil until the command starts. Cleanups
	// run last first, so on a failure before the row lets the login settle, the gate opens, then the
	// proxy's cleanup closes each connection the command holds through it, so its op or its held
	// read ends, then this cleanup joins the command, and only then the helper and the broker close:
	// a gated handler never holds broker.Close, and the row ends with its own message rather than at
	// the test binary's deadline. When this cleanup runs, the gate is open and the proxy's cleanup
	// has ended every call the command holds and closed its listener, so the command returns at
	// once, or after one pollBackoff of at most 10 s.
	var done chan struct{}
	t.Cleanup(func() {
		if done != nil {
			<-done
		}
	})
	hold := holdLoginStatus(t, h.sock)
	t.Cleanup(openGate)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", hold.sock)
	t.Setenv("AGENT_SECRETS_APPROVE_URL", "")
	done = make(chan struct{})
	go func() { defer close(done); exit = cmdMachineLogin(calls, nil, &stdout, &stderr) }()

	// requireRunning fails the row once the command has returned: the broker holds its answer, so
	// no return may come before the row opens the gate.
	requireRunning := func(when string) {
		select {
		case <-done:
			t.Fatalf("machine login returned %s: exit %d, stdout %q, stderr %q", when, exit, stdout.String(), stderr.String())
		default:
		}
	}
	// offsets names each deadline by how far past the row's start it is.
	offsets := func(armed []time.Time) []string {
		named := make([]string, len(armed))
		for i, at := range armed {
			named[i] = fmt.Sprintf("start+%s", at.Sub(start))
		}
		return named
	}
	armed := testwait.Until(t, "the broker to hold the device authorization while the command arms its wait and the helper's op its bound, its timer and its connection's deadline", func() ([]string, bool) {
		requireRunning("while the broker held the device authorization")
		armed := calls.Armed()
		return offsets(armed), arrived.Load() && len(armed) == 4
	})
	want := offsets([]time.Time{start.Add(opBound), start.Add(opBound + opSlack), start.Add(opBound + opSlack + opSpare), start.Add(clientWait)})
	if !slices.Equal(armed, want) {
		t.Fatalf("while the broker holds the device authorization the command and the helper have armed %v on their clock; want only %v: the helper's %s bound, its timer %s after that, the connection's deadline %s after the timer, and the command's %s wait",
			armed, want, opBound, opSlack, opSpare, clientWait)
	}
	calls.Advance(brokerDelay)
	if after := offsets(calls.Armed()); !slices.Equal(after, want) {
		t.Fatalf("%s into the broker's hold the command and the helper have armed %v on their clock; want still %v: nothing on the clock ends before the broker answers",
			brokerDelay, after, want)
	}
	requireRunning(fmt.Sprintf("%s into the broker's hold, before the broker answered", brokerDelay))
	if printed := stdout.String(); printed != "" {
		t.Fatalf("machine login printed %q %s into the broker's hold, before the broker answered", printed, brokerDelay)
	}

	openGate()
	testwait.Until(t, "machine login's first status read to reach the proxy", func() (string, bool) {
		select {
		case <-hold.held:
			return "the proxy holds it", true
		case <-done:
			requireRunning("before its first status read reached the proxy")
		default:
		}
		return "no status read held, the command still running", false
	})
	h.poll(t)
	testwait.Until(t, "the helper to issue machine login "+userCode+" (its login state)", func() (string, bool) {
		ls := h.srv.Broker.LoginStatus()
		return fmt.Sprintf("%+v", ls), ls.Code == userCode && ls.State == "issued"
	})
	hold.release()
	testwait.Receive(t, "machine login to read the issued login and return", done)
	if exit != 0 || !strings.Contains(stdout.String(), "machine login code: "+userCode) {
		t.Fatalf("machine login against a broker answering %s into its wait = %d %q (stderr %q); want exit 0 and the broker's code",
			brokerDelay, exit, stdout.String(), stderr.String())
	}
}
