// packages/envoy/cmd/dev-proxy-stands/main_test.go
//
// Shared process helpers for the stand-in command's tests.
package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// buildStands builds the command and returns its path.
func buildStands(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "dev-airlock-stands"})
}

// recordsOf reads one stand's recording route. Its one bound is the test binary's deadline
// (testwait.Context), so a stand the machine's load slows is waited for.
func recordsOf(t *testing.T, url string) []proxyrulestest.Request {
	t.Helper()
	var records []proxyrulestest.Request
	getJSON(t, url, &records)
	return records
}

// startStands starts the command with args, answers the report it printed, and stops it when
// the row ends.
func startStands(t *testing.T, args ...string) report {
	t.Helper()
	cmd, done, _, out := launchStands(t, args...)
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		testwait.Receive(t, "the stands command to exit on SIGTERM", done)
	})
	return out
}

// launchStands starts the command with args and answers it, the channel its exit comes on, its
// stderr and the report it printed, read through the shared wait. A cleanup kills it and waits
// for it to be reaped; a caller that stops it with a signal registers that stop after this call,
// so the stop runs before the kill.
func launchStands(t *testing.T, args ...string) (*exec.Cmd, <-chan error, *strings.Builder, report) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(buildStands(t), args...)
	cmd.Stdout = w
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		t.Fatalf("start the command: %v", err)
	}
	_ = w.Close()
	done := make(chan error, 1)
	reaped := make(chan struct{})
	go func() {
		defer close(reaped)
		done <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
		_ = r.Close()
	})
	var out report
	var decodeErr error
	testwait.Returns(t, "the stands command's JSON report", func() {
		decodeErr = json.NewDecoder(bufio.NewReader(r)).Decode(&out)
	})
	if decodeErr != nil {
		_ = cmd.Process.Kill()
		testwait.Receive(t, "the stands command to be reaped once killed", reaped)
		t.Fatalf("read the command's JSON: %v\n%s", decodeErr, stderr.String())
	}
	return cmd, done, stderr, out
}

// setTheAnswer posts one answer to a stand's answer route.
func setTheAnswer(t *testing.T, url, answer string) (int, string) {
	t.Helper()
	return askStand(t, http.MethodPost, url, map[string]string{"Content-Type": "application/json"}, answer)
}
