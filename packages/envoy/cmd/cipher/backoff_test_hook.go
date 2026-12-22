//go:build cipher_test_backoff

package main

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

// An agent-secrets built with the tag cipher_test_backoff is the tests' hooked build
// (exec_wait_test.go, buildRecordingBackoff; chain_test.go, chainPatientBinary): only tests make
// that build, and no other build has this file. Its init locks the main goroutine to the process's
// main thread (runtime.LockOSThread in an init function runs main on that thread), so the exec
// form's loop, which reads each status answer and sends the release, runs on that one thread,
// whose run delay the tests' fake broker reads. The variables it reads are the tests'
// waitLimitEnv, backoffVirtualEnv, helperPatienceEnv, peerPatienceEnv, backoffLogEnv and
// backoffClockEnv. Where AGENT_SECRETS_TEST_WAIT_LIMIT is set, it sets
// pollWaitLimit to it, or, for a value that is not a whole number of seconds from 1 to
// record.MaxRequestWaitSeconds, names the variable on stderr and exits 2 before the program asks
// anything. It reads AGENT_SECRETS_TEST_BACKOFF_VIRTUAL and AGENT_SECRETS_TEST_HELPER_PATIENCE the
// same way before it looks at AGENT_SECRETS_TEST_BACKOFF_LOG, and sets helperConnectPatience to the
// latter, so a row that records no backoff still takes the patience. Where
// AGENT_SECRETS_TEST_PEER_PATIENCE is set, it raises to at least that duration the budget of each
// wait on a peer a chain test stands in for inside its own process: the helper probe
// (identityDeadline), the metadata server's dial, email and token reads
// (googleidentity.StretchBoundsForTest), each broker call and trade (clientTimeout,
// cipherclient.StretchTimeoutsForTest) and the settings read that names the store
// (sourceSettingsTimeout). So a loaded machine that leaves the test process unscheduled past
// production's 1.5 s, 2 s, 5 s or 30 s does not decide the row. And where
// AGENT_SECRETS_TEST_BACKOFF_LOG is set, it makes pollBackoff record each requested sleep, the exec
// form's and machine login's. A row on a fake clock replaces that sleep with a POST to
// AGENT_SECRETS_TEST_BACKOFF_CLOCK's URL (the virtual-clock row's broker moves its clock there, and
// tracedMachineLogin's server adds the sleep to its trace), and a row that sets
// AGENT_SECRETS_TEST_BACKOFF_VIRTUAL with a move of the build's own clock (pollNow); without either,
// the build sleeps each backoff on the real clock.
func init() {
	runtime.LockOSThread()
	if limit, set := os.LookupEnv("AGENT_SECRETS_TEST_WAIT_LIMIT"); set {
		seconds, err := strconv.Atoi(limit)
		if err != nil || seconds < 1 || seconds > record.MaxRequestWaitSeconds {
			fmt.Fprintf(os.Stderr, "AGENT_SECRETS_TEST_WAIT_LIMIT=%q: want a whole number of seconds from 1 to %d\n", limit, record.MaxRequestWaitSeconds)
			os.Exit(2)
		}
		pollWaitLimit = seconds
	}
	virtual := false
	if value, set := os.LookupEnv("AGENT_SECRETS_TEST_BACKOFF_VIRTUAL"); set {
		if value != "1" {
			fmt.Fprintf(os.Stderr, "AGENT_SECRETS_TEST_BACKOFF_VIRTUAL=%q: want 1\n", value)
			os.Exit(2)
		}
		if os.Getenv("AGENT_SECRETS_TEST_BACKOFF_LOG") == "" {
			fmt.Fprintln(os.Stderr, "AGENT_SECRETS_TEST_BACKOFF_LOG is not set, and AGENT_SECRETS_TEST_BACKOFF_VIRTUAL needs it")
			os.Exit(2)
		}
		virtual = true
	}
	if value, set := os.LookupEnv("AGENT_SECRETS_TEST_HELPER_PATIENCE"); set {
		patience, err := time.ParseDuration(value)
		if err != nil || patience < 0 {
			fmt.Fprintf(os.Stderr, "AGENT_SECRETS_TEST_HELPER_PATIENCE=%q: want a Go duration of at least 0\n", value)
			os.Exit(2)
		}
		helperConnectPatience = patience
	}
	if value, set := os.LookupEnv("AGENT_SECRETS_TEST_PEER_PATIENCE"); set {
		patience, err := time.ParseDuration(value)
		if err != nil || patience <= 0 {
			fmt.Fprintf(os.Stderr, "AGENT_SECRETS_TEST_PEER_PATIENCE=%q: want a Go duration above 0\n", value)
			os.Exit(2)
		}
		identityDeadline = max(identityDeadline, patience)
		clientTimeout = max(clientTimeout, patience)
		sourceSettingsTimeout = max(sourceSettingsTimeout, patience)
		googleidentity.StretchBoundsForTest(patience)
		cipherclient.StretchTimeoutsForTest(patience)
	}
	path := os.Getenv("AGENT_SECRETS_TEST_BACKOFF_LOG")
	if path == "" {
		return
	}
	var moment struct {
		sync.Mutex
		at time.Time
	}
	if virtual {
		moment.at = time.Now()
		pollNow = func() time.Time {
			moment.Lock()
			defer moment.Unlock()
			return moment.at
		}
	}
	sleep := pollBackoff
	clockURL := os.Getenv("AGENT_SECRETS_TEST_BACKOFF_CLOCK")
	pollBackoff = func(d time.Duration) {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, d)
			_ = f.Close()
		}
		if virtual {
			moment.Lock()
			moment.at = moment.at.Add(d)
			moment.Unlock()
			return
		}
		if clockURL != "" {
			response, err := http.Post(clockURL+"?by="+d.String(), "", nil)
			if err != nil {
				fmt.Fprintln(os.Stderr, "advancing the test clock:", err)
				os.Exit(1)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				fmt.Fprintln(os.Stderr, "advancing the test clock:", response.Status)
				os.Exit(1)
			}
			return
		}
		sleep(d)
	}
}
