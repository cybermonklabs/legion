//go:build linux

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEnrollThroughTheHelperPastTheBoundSaysTheOutcomeIsUnknown(t *testing.T) {
	t.Parallel()
	const (
		pollWait = 5 * time.Second
		opBound  = 20 * time.Second
		opSlack  = time.Second
		opSpare  = 4 * time.Second
	)
	start := time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)
	opFake, loginFake := clocktest.New(start), clocktest.New(start)
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	slow := &slowEnrollments{base: http.DefaultTransport}
	srv, sock := serveRealHelperWith(t, rig.URL, rig.Operator, &http.Client{Transport: slow}, func(srv *helper.Server) {
		srv.Clock = opFake
		srv.Broker.Clock = loginFake
	})
	firstPoll := func() {
		armed := loginFake.AwaitArmed(t, "the helper's first poll of the machine login to arm its wait", 1)
		if want := start.Add(pollWait); len(armed) != 1 || !armed[0].Equal(want) {
			t.Fatalf("the helper's first poll of the machine login waits on its clock until %v; want only %s (%s after %s)", armed, want, pollWait, start)
		}
		loginFake.Advance(pollWait)
	}
	h := &loginHelper{srv: srv, sock: sock, poll: func(*testing.T) { firstPoll() }}
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("approved machine login (code %s): exit %d, stderr %q; want 0", code, exit, stderr)
	}
	if status, err := helper.CallContext(testwait.Context(t), sock, helper.Request{Op: "login-status"}); err != nil || status.LoginState != "issued" {
		t.Fatalf("login-status after the approved login: %+v %v; want issued", status, err)
	}
	runtimeID := "past-bound-box-" + t.Name()
	keyDir := filepath.Join(t.TempDir(), "keys")
	env := []string{"AGENT_SECRETS_HELPER_SOCK=" + sock}
	args := []string{"enroll", "--helper", "--runtime-id", runtimeID, "--thumbprint", freshThumbprint(t)}

	slow.holds.Store(1)
	c := startAgentSecrets(t, binary, rig.URL, keyDir, env, args...)
	type opState struct {
		Held  int64
		Armed []time.Time
	}
	requireNoAnswer := func(state opState) {
		if c.ended() {
			t.Fatalf("enroll --helper exited before the row moved the helper's op to its bound (the op's clock holds %+v): exit %d, stdout %q, stderr %q", state, c.cmd.ProcessState.ExitCode(), c.stdout.String(), c.stderr.String())
		}
	}
	held := testwait.Until(t, "the transport to hold the enrollment's answer while the helper's op arms its bound, its timer and its connection's deadline", func() (opState, bool) {
		state := opState{Held: slow.held.Load(), Armed: opFake.Armed()}
		requireNoAnswer(state)
		return state, state.Held == 1 && len(state.Armed) == 3
	})
	requireNoAnswer(held)
	now := opFake.Now()
	if want := []time.Time{now.Add(opBound), now.Add(opBound + opSlack), now.Add(opBound + opSlack + opSpare)}; !slices.EqualFunc(held.Armed, want, time.Time.Equal) {
		t.Fatalf("while the transport holds the enrollment's answer the helper's op has armed %v on its clock; want only %v: its %s bound, its timer %s after that and the connection's deadline %s after the timer", held.Armed, want, opBound, opSlack, opSpare)
	}
	opFake.Advance(opBound)
	exit := c.end(t)
	stdout, stderr := c.stdout.String(), c.stderr.String()
	c.requireRan(t, "run enroll --helper: %v\nstdout: %s\nstderr: %s", c.err, stdout, stderr)
	rows := enrollmentsOf(t, rig, runtimeID)
	outcome := fmt.Sprintf("exit %d, stdout %q, stderr %q; the broker's rows for %s: %+v", exit, stdout, stderr, runtimeID, rows)
	if n := slow.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of POST /v1/enrollments, want 1: %s", n, outcome)
	}
	if exit != 1 || stdout != "" || !strings.Contains(stderr, helper.CodeEnrollUnknown) || !strings.Contains(stderr, "the outcome is unknown") {
		t.Fatalf("enroll --helper past the helper's bound: %s; want exit 1 naming %s and saying the outcome is unknown", outcome, helper.CodeEnrollUnknown)
	}
	const settleCause = "the request may have reached the broker, but the helper did not get its result ("
	if !strings.Contains(stderr, settleCause) || strings.Contains(stderr, "did not end in") {
		t.Errorf("enroll --helper past the helper's bound: %s; want settle's cause %q, not the timer's \"did not end in\"", outcome, settleCause)
	}
	if _, err := os.Stat(filepath.Join(keyDir, "enrollment")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("enroll --helper past the helper's bound wrote an enrollment file (%v): %s", err, outcome)
	}
	live := liveIDs(rows)
	if len(live) != 1 {
		t.Fatalf("enroll --helper past the helper's bound: %s; want the one live row the broker made", outcome)
	}

	stdout, stderr, exit = runAgentSecrets(t, binary, rig.URL, keyDir, env, args...)
	rows = enrollmentsOf(t, rig, runtimeID)
	outcome = fmt.Sprintf("exit %d, stdout %q, stderr %q; the broker's rows for %s: %+v", exit, stdout, stderr, runtimeID, rows)
	if exit != 0 || stdout != live[0]+"\n" {
		t.Fatalf("the same enroll --helper again: %s; want exit 0 with %s, the row the first made", outcome, live[0])
	}
	if now := liveIDs(rows); len(now) != 1 || now[0] != live[0] {
		t.Fatalf("the same enroll --helper again: %s; want exactly one live row, %s", outcome, live[0])
	}
}

func hangUpHelper(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadBytes('\n')
			conn.Close()
		}
	}()
	return sock
}

func TestEnrollAndUnenrollSayTheOutcomeIsUnknownWhenTheHelperGivesNoAnswer(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	env := []string{"AGENT_SECRETS_HELPER_SOCK=" + hangUpHelper(t)}
	keyDir := filepath.Join(t.TempDir(), "keys")

	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", keyDir, env, "enroll", "--helper", "--runtime-id", "box-12", "--thumbprint", "tp-12")
	if exit != 1 || stdout != "" || !strings.Contains(stderr, "not known if the broker made the enrollment") {
		t.Fatalf("enroll --helper with no answer from the helper: exit %d, stdout %q, stderr %q; want 1 saying it is not known if the broker made the enrollment", exit, stdout, stderr)
	}
	stdout, stderr, exit = runAgentSecrets(t, binary, "http://unused", keyDir, env, "unenroll", "--helper", "--enrollment", "e")
	if exit != 1 || stdout != "" || !strings.Contains(stderr, "not known if the broker revoked the enrollment") {
		t.Fatalf("unenroll --helper with no answer from the helper: exit %d, stdout %q, stderr %q; want 1 saying it is not known if the broker revoked the enrollment", exit, stdout, stderr)
	}
}

func TestEnrollNamesTheEnrollmentWhenItCannotRecordIt(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, EnrollmentID: "enr-13", LeaseExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	keyDir := t.TempDir()
	path := filepath.Join(keyDir, "enrollment")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", keyDir, []string{"AGENT_SECRETS_HELPER_SOCK=" + sock},
		"enroll", "--helper", "--runtime-id", "box-13", "--thumbprint", "tp-13")
	if exit != 1 || stdout != "" || !strings.Contains(stderr, "enr-13") || !strings.Contains(stderr, "AGENT_SECRETS_KEY_DIR") || strings.Contains(stderr, keyDir) {
		t.Fatalf("enroll --helper with the enrollment path a directory: exit %d, stdout %q, stderr %q; want 1 naming enr-13 and AGENT_SECRETS_KEY_DIR, not %s", exit, stdout, stderr, keyDir)
	}
}

func TestEnrollMakesItsKeyDirectoryBeforeItAsksTheHelper(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, reqs := fakeHelper(t, helper.Response{OK: true, EnrollmentID: "enr-should-not-happen",
		LeaseExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Join(file, "keys")

	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", keyDir, []string{"AGENT_SECRETS_HELPER_SOCK=" + sock},
		"enroll", "--helper", "--runtime-id", "box-d4", "--thumbprint", "tp-d4")
	if exit != 1 || stdout != "" || !strings.Contains(stderr, "AGENT_SECRETS_KEY_DIR") || strings.Contains(stderr, file) {
		t.Fatalf("enroll --helper with a key dir that cannot be made: exit %d, stdout %q, stderr %q; want 1 naming AGENT_SECRETS_KEY_DIR, not %s", exit, stdout, stderr, file)
	}
	if n := len(reqs); n != 0 {
		t.Fatalf("the fake helper received %d requests; want none, since the key dir must be made before the helper is asked", n)
	}
}
