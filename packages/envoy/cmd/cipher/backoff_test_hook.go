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

func legionPlanted330() {
	x := 330
	x = x // planted 330
	_ = x
}
