// packages/envoy/cmd/cipher/slowbroker_linux_test.go
//go:build linux

// `agent-secrets enroll --helper` against a real helper and a real broker (ciphertest.NewRig)
// that is slow to answer. The row holds this defect: a helper that gives itself less time to write
// its answer than the broker takes to answer (8 s here) closes the connection with no answer,
// while the broker makes an enrollment that the client is never told about. Linux-only for the
// real helper's pidfd pinning.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// serveRealHelperWith serves a real helper.Server against the broker at brokerURL, sending its
// broker calls through client, with an operator file naming operator (an email, as Dispatch
// names the person who approves) so a test can log it in (Broker.Login). Each tune runs on the
// server, in order, before it serves, to set what the test needs (its clocks). The served
// helper's lifetime ends with testwait.Context(t), so a helper still serving at the binary's
// deadline less the margin stops there. It waits for every session to be retired and the server
// to stop, then closes the registry, which lets a save still finishing a registration, a retire or
// an enrollment complete and makes any later one write nothing, and the broker, which does the
// same for its machine file, before the test's temporary directories go.
func serveRealHelperWith(t *testing.T, brokerURL, operator string, client *http.Client, tune ...func(*helper.Server)) (*helper.Server, string) {
	t.Helper()
	dir := t.TempDir()
	operatorFile := filepath.Join(dir, "operator")
	if err := os.WriteFile(operatorFile, []byte(operator+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &helper.Server{
		Registry: helper.NewRegistry(filepath.Join(dir, "sessions.json")),
		Broker:   &helper.Broker{URL: cipheraddr.New(brokerURL), OperatorFile: operatorFile, MachineFile: filepath.Join(dir, "machine.json"), HTTP: client},
		Hostname: "testhost",
		PeerOf:   helper.PeerOf,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		MinRenew: 50 * time.Millisecond,
	}
	for _, apply := range tune {
		apply(srv)
	}
	sock := filepath.Join(shortTempDir(t), "helper.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		testwait.Until(t, "the helper's registry to hold no session", func() (string, bool) {
			n := len(srv.Registry.List())
			return fmt.Sprintf("it holds %d", n), n == 0
		})
		cancel()
		testwait.Receive(t, "the helper's Serve to return", served)
		srv.Registry.Close()
		srv.Broker.Close()
	})
	return srv, sock
}

// slowEnrollments sends each request through base and holds the broker's answer to the next holds
// POST /v1/enrollments until release closes before it hands it on: a broker that made the
// enrollment at once and is slow to say so. A nil release holds it until the request's context
// ends. It watches the request's context while it holds, as a transport waiting on a slow answer
// does, so whatever ends the helper's call ends the hold: the answer's body is closed and the
// context's error returned. held counts the answers it began to hold.
type slowEnrollments struct {
	base    http.RoundTripper
	release <-chan struct{}
	holds   atomic.Int64
	held    atomic.Int64
}

func (s *slowEnrollments) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || req.URL.Path != "/v1/enrollments" || s.holds.Add(-1) < 0 {
		return resp, err
	}
	s.held.Add(1)
	select {
	case <-s.release:
		return resp, nil
	case <-req.Context().Done():
		resp.Body.Close()
		return nil, req.Context().Err()
	}
}

// freshThumbprint is the thumbprint of a new session key.
func freshThumbprint(t *testing.T) string {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return thumbprint
}

// brokerEnrollment is one row of the broker's enrollments table: its id, and whether it is live
// (not revoked and its lease not passed).
type brokerEnrollment struct {
	ID   string
	Live bool
}

// enrollmentsOf reads rig's enrollments of runtimeID, oldest first.
func enrollmentsOf(t *testing.T, rig *ciphertest.Rig, runtimeID string) []brokerEnrollment {
	t.Helper()
	// Query's error comes back from the rows, and CollectRows returns it (pgx's Query doc allows this).
	rows, _ := rig.Store.Pool.Query(testwait.Context(t),
		`select id::text, revoked_at is null and lease_expires_at > now() from enrollments where runtime_id = $1 order by created_at`, runtimeID)
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[brokerEnrollment])
	if err != nil {
		t.Fatalf("read the broker's enrollments of %s: %v", runtimeID, err)
	}
	return got
}

// liveIDs are the ids of the live rows among rows.
func liveIDs(rows []brokerEnrollment) []string {
	var ids []string
	for _, e := range rows {
		if e.Live {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// TestEnrollThroughTheHelperAnswersTheBrokersOutcomeWhenTheBrokerIsSlow: the broker makes the
// enrollment at once, and its answer reaches the helper 8 s later on the helper's own clock, a
// fake the row moves. While the transport holds the answer, the helper's op has armed its bound at
// exactly 20 s, its timer at 21 s and its connection's deadline at 25 s, the deadline its write of
// the answer has; the row moves that clock 8 s, past a 5 s write deadline, requires that the
// command has not ended, and lets the answer go. `enroll --helper` exits 0, prints the enrollment
// id alone, records it in the key directory's enrollment file, and the broker holds exactly that
// one live enrollment for the runtime id. The broker's rows are read before the exit is judged,
// and every failure names the exit, both streams and those rows, so a failure shows whether the
// broker made an enrollment the client was not told about.
func TestEnrollThroughTheHelperAnswersTheBrokersOutcomeWhenTheBrokerIsSlow(t *testing.T) {
	t.Parallel()
	// The row's own durations, never read from the code under test: the helper's bound on one
	// broker-call op, how long after the bound the helper's timer answers, and how long after the
	// timer the connection stays open for the answer's write.
	const (
		opBound = 20 * time.Second
		opSlack = time.Second
		opSpare = 4 * time.Second
	)
	calls := clocktest.New(time.Now())
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	slow := &slowEnrollments{base: http.DefaultTransport, release: release}
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, &http.Client{Transport: slow}, func(srv *helper.Server) { srv.Clock = calls })
	// Cleanups run last first, so on a failure before the row lets the held answer go, this one
	// lets it go before the helper's cleanup waits for Serve, which waits for each broker call's
	// answer: the row ends with its own message rather than at the test binary's deadline.
	t.Cleanup(letGo)
	if code, exit, stderr := machineLoginThen(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("approved machine login (code %s): exit %d, stderr %q; want 0", code, exit, stderr)
	}
	runtimeID := "slow-box-" + t.Name()
	keyDir := filepath.Join(t.TempDir(), "keys")

	slow.holds.Store(1)
	c := startAgentSecrets(t, binary, rig.URL, keyDir, []string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock},
		"enroll", "--helper", "--runtime-id", runtimeID, "--thumbprint", freshThumbprint(t))
	type opState struct {
		Held  int64
		Armed []time.Time
	}
	// requireRunning fails the row once enroll --helper has exited: the transport holds the
	// answer, so no exit may come before the row lets it go.
	requireRunning := func(state opState) {
		if c.ended() {
			t.Fatalf("enroll --helper exited while the transport held the enrollment's answer (the op's clock holds %+v): exit %d, stdout %q, stderr %q", state, c.cmd.ProcessState.ExitCode(), c.stdout.String(), c.stderr.String())
		}
	}
	held := testwait.Until(t, "the transport to hold the enrollment's answer while the helper's op arms its bound, its timer and its connection's deadline", func() (opState, bool) {
		state := opState{Held: slow.held.Load(), Armed: calls.Armed()}
		requireRunning(state)
		return state, state.Held == 1 && len(state.Armed) == 3
	})
	now := calls.Now()
	if want := []time.Time{now.Add(opBound), now.Add(opBound + opSlack), now.Add(opBound + opSlack + opSpare)}; !slices.EqualFunc(held.Armed, want, time.Time.Equal) {
		t.Fatalf("while the transport holds the enrollment's answer the helper's op has armed %v on its clock; want only %v: its %s bound, its timer %s after that and the connection's deadline %s after the timer", held.Armed, want, opBound, opSlack, opSpare)
	}
	calls.Advance(8 * time.Second)
	requireRunning(opState{Held: slow.held.Load(), Armed: calls.Armed()})
	letGo()
	exit := c.end(t)
	stdout, stderr := c.stdout.String(), c.stderr.String()
	c.requireRan(t, "run enroll --helper: %v\nstdout: %s\nstderr: %s", c.err, stdout, stderr)
	rows := enrollmentsOf(t, rig, runtimeID)
	outcome := fmt.Sprintf("exit %d, stdout %q, stderr %q; the broker's rows for %s: %+v", exit, stdout, stderr, runtimeID, rows)

	if n := slow.held.Load(); n != 1 {
		t.Fatalf("the transport held %d answers of POST /v1/enrollments, want 1: %s", n, outcome)
	}
	if exit != 0 {
		t.Fatalf("enroll --helper against a broker 8 s slow to answer: %s; want exit 0", outcome)
	}
	live := liveIDs(rows)
	if len(live) != 1 {
		t.Fatalf("enroll --helper against a broker 8 s slow to answer: %s; want exactly one live row", outcome)
	}
	if stdout != live[0]+"\n" {
		t.Fatalf("enroll --helper against a broker 8 s slow to answer: %s; want stdout to be the live row's id alone", outcome)
	}
	if recorded, err := os.ReadFile(filepath.Join(keyDir, "enrollment")); err != nil || string(recorded) != live[0]+"\n" {
		t.Fatalf("the key directory's enrollment file holds %q (%v): %s; want the live row's id", recorded, err, outcome)
	}
}
