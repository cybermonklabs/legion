package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/testwait"
)

// drainingHelper listens at a fresh socket and answers register DRAINING for its first drains
// calls, then enrolled; it counts the calls.
func drainingHelper(t *testing.T, drains int32) (string, *atomic.Int32) {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var calls atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadBytes('\n')
			resp := helper.Response{Code: helper.CodeDraining, Error: "the helper is restarting; retry"}
			if calls.Add(1) > drains {
				resp = helper.Response{OK: true, State: "enrolled", RuntimeID: "rt", EnrollmentID: "e"}
			}
			data, _ := json.Marshal(resp)
			_, _ = conn.Write(append(data, '\n'))
			_ = conn.Close()
		}
	}()
	return sock, &calls
}

// TestRegisterRetriesADrainingHelper: a helper that answers DRAINING is about to be restarted, so
// register retries it and registers with the restarted helper rather than giving up at once.
func TestRegisterRetriesADrainingHelper(t *testing.T) {
	t.Parallel()
	sock, calls := drainingHelper(t, 2)
	resp, err := registerWithPatience(sock, helper.Request{WaitSeconds: 5}, 0)
	if err != nil || !resp.OK || resp.State != "enrolled" || calls.Load() != 3 {
		t.Fatalf("register against a helper draining twice = %+v, %v after %d calls; want enrolled on the third", resp, err, calls.Load())
	}
}

// TestRegisterStopsRetryingDrainingAtItsWait: a helper still draining when the --wait budget runs
// out is reported, as before, with its DRAINING code, and not before that budget has passed. A
// retry that never stops, or one that stops late, is caught by timing the call against its 1 s
// wait, allowing for the time this process was held up (endsByItsDeadline).
//
//nolint:paralleltest // it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (endsByItsDeadline at register_draining_test.go:72).
func TestRegisterStopsRetryingDrainingAtItsWait(t *testing.T) {
	sock, _ := drainingHelper(t, 1<<30)
	done := make(chan error, 1)
	meter := testwait.StartStallMeter(t)
	start := time.Now()
	go func() {
		_, err := registerWithPatience(sock, helper.Request{WaitSeconds: 1}, 0)
		done <- err
	}()
	err := endsByItsDeadline(t, meter, "register against a helper that stays draining", start, time.Second, done)
	if elapsed := time.Since(start); err == nil || !strings.Contains(err.Error(), helper.CodeDraining) || elapsed < time.Second {
		t.Fatalf("register against a helper that stays draining = %v after %s; want DRAINING once its 1 s wait passed", err, elapsed)
	}
}

// TestRegisterRefusesAWaitOutOfRange: --wait takes 0 to 9223368436 seconds, the longest span that
// with an hour to spare for the client's and the helper's own allowances is still a
// time.Duration. A wait outside it is a usage error, one line naming --wait, the value and the
// range, and no request reaches the helper: 2^62 s wraps to a 10 s call timeout, 9223372027 s to
// a negative one, and -11 s gives a call timeout below zero. The longest wait in range does reach
// the helper, the control that shows the refusals are the range's doing.
func TestRegisterRefusesAWaitOutOfRange(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	sock, calls := drainingHelper(t, 0)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	for _, wait := range []string{"4611686018427387904", "9223372027", "9223368437", "-1", "-11"} {
		before := calls.Load()
		var stdout, stderr bytes.Buffer
		code := cmdRegister([]string{"--wait", wait}, &stdout, &stderr)
		line := stderr.String()
		if code != exitUsageError || strings.Count(line, "\n") != 1 || !strings.Contains(line, "--wait "+wait) || !strings.Contains(line, "0 to 9223368436") {
			t.Errorf("register --wait %s: exit %d, stderr %q; want %d and one line naming --wait %s and the range 0 to 9223368436", wait, code, line, exitUsageError, wait)
		}
		if sent := calls.Load() - before; sent != 0 {
			t.Errorf("register --wait %s sent the helper %d requests; want none", wait, sent)
		}
	}
	before := calls.Load()
	var stdout, stderr bytes.Buffer
	cmdRegister([]string{"--wait", "9223368436"}, &stdout, &stderr)
	if sent := calls.Load() - before; sent != 1 {
		t.Fatalf("register --wait 9223368436 sent the helper %d requests, stderr %q; want 1", sent, stderr.String())
	}
}
