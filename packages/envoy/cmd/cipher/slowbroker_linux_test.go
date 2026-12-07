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
	"github.com/sjawhar/envoy/internal/cmdtest"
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
	if srv.Clock == nil {
		// Past every call this package's tests make of it (testwait.UntilGiveUp): a call is not
		// dropped because the machine held its client between its connect and its write. A
		// helper on a fake keeps helper.DefaultExchangeBound, which only a move of the fake ends.
		srv.ExchangeBound = testwait.UntilGiveUp(t)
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

// TestEnrollThroughTheHelperAnswersTheBrokersOutcomeWhenTheBrokerIsSlow runs `enroll --helper`
// (cmdEnrollHelper, in process) through a real helper whose broker makes the enrollment at once
// and whose answer the transport holds until the row lets it go. The command and the helper's op
// run on one fake clock of the row's own. While the transport holds the answer, the command has
// armed its wait for the enroll op at exactly 30 s and the helper's op its bound at 20 s, its
// timer at 21 s and its connection's deadline at 25 s, the deadline its write of the answer has;
// the row moves that clock 8 s, the time the broker's answer takes to reach the helper, requires
// that the same four deadlines are still armed (nothing on the clock ended in the move) and that
// the command has not returned, and lets the answer go. The command returns 0, prints the
// enrollment id alone, records it in the key directory's enrollment file, and the broker holds
// exactly that one live enrollment for the runtime id. The broker's rows are read before the exit
// is judged, and every failure names the exit, both streams and those rows, so a failure shows
// whether the broker made an enrollment the client was not told about.
//
// A client that waits less than the broker takes (5 s, say) fails the armed check, naming
// start+5s in place of start+30s, and so does a helper whose write deadline is 5 s, naming
// start+5s in place of start+25s.
func TestEnrollThroughTheHelperAnswersTheBrokersOutcomeWhenTheBrokerIsSlow(t *testing.T) {
	// Not parallel: t.Setenv of AGENT_SECRETS_HELPER_SOCK and AGENT_SECRETS_KEY_DIR, which cmdEnrollHelper reads from the process.

	// The row's own durations, never read from the code under test: the client's wait for the
	// enroll op, the helper's bound on one broker-call op, how long after the bound the helper's
	// timer answers, and how long after the timer the connection stays open for the answer's write.
	const (
		clientWait = 30 * time.Second
		opBound    = 20 * time.Second
		opSlack    = time.Second
		opSpare    = 4 * time.Second
	)
	start := time.Now()
	calls := clocktest.New(start)
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	slow := &slowEnrollments{base: http.DefaultTransport, release: release}
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, &http.Client{Transport: slow}, func(srv *helper.Server) { srv.Clock = calls })
	// done closes once cmdEnrollHelper returns, and stays nil until the command starts. Cleanups
	// run last first, so on a failure before the row lets the held answer go, letGo lets it go.
	// Then this cleanup, where the command has not returned, moves the row's clock on by the
	// client's 30 s wait, the longest wait the command and the helper's op arm on it, so the move
	// reaches every deadline they have armed: it ends the command's call context, the helper's
	// timer at its bound plus 1 s and the drain retry's sleep, after which the retry's deadline has
	// come and its next answer is its last. So the command returns on every answer or silence of
	// the helper but one: a helper that answered DRAINING and then never answers the next call,
	// whose context is armed after the move (no helper of this row drains). The cleanup then joins
	// the command, and only then the helper's cleanup waits for Serve. On the passing path the
	// command has already returned and the clock does not move.
	var done chan struct{}
	t.Cleanup(func() {
		if done != nil {
			select {
			case <-done:
			default:
				calls.Advance(clientWait)
			}
			<-done
		}
	})
	t.Cleanup(letGo)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("approved machine login (code %s): exit %d, stderr %q; want 0", code, exit, stderr)
	}
	runtimeID := "slow-box-" + t.Name()
	keyDir := filepath.Join(t.TempDir(), "keys")
	thumbprint := freshThumbprint(t)

	slow.holds.Store(1)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", h.sock)
	t.Setenv("AGENT_SECRETS_KEY_DIR", keyDir)
	var stdout, stderr cmdtest.LockedBuffer
	var exit int
	done = make(chan struct{})
	go func() {
		defer close(done)
		exit = cmdEnrollHelper(calls, runtimeID, thumbprint, "", nil, &stdout, &stderr)
	}()

	// offsets names each deadline by how far past the row's start it is.
	offsets := func(armed []time.Time) []string {
		named := make([]string, len(armed))
		for i, at := range armed {
			named[i] = fmt.Sprintf("start+%s", at.Sub(start))
		}
		return named
	}
	type opState struct {
		Held  int64
		Armed []string
	}
	// requireRunning fails the row once the command has returned: the transport holds the answer,
	// so no return may come before the row lets it go.
	requireRunning := func(when string) {
		select {
		case <-done:
			t.Fatalf("enroll --helper returned %s (the clock holds %v): exit %d, stdout %q, stderr %q", when, offsets(calls.Armed()), exit, stdout.String(), stderr.String())
		default:
		}
	}
	held := testwait.Until(t, "the transport to hold the enrollment's answer while the command arms its wait and the helper's op its bound, its timer and its connection's deadline", func() (opState, bool) {
		requireRunning("while the transport held the enrollment's answer")
		state := opState{Held: slow.held.Load(), Armed: offsets(calls.Armed())}
		return state, state.Held == 1 && len(state.Armed) == 4
	})
	want := offsets([]time.Time{start.Add(opBound), start.Add(opBound + opSlack), start.Add(opBound + opSlack + opSpare), start.Add(clientWait)})
	if !slices.Equal(held.Armed, want) {
		t.Fatalf("while the transport holds the enrollment's answer the command and the helper's op have armed %v on their clock; want only %v: the helper's %s bound, its timer %s after that, the connection's deadline %s after the timer, and the command's %s wait",
			held.Armed, want, opBound, opSlack, opSpare, clientWait)
	}
	calls.Advance(8 * time.Second)
	if after := offsets(calls.Armed()); !slices.Equal(after, want) {
		t.Fatalf("8s into the transport's hold the command and the helper's op have armed %v on their clock; want still %v: nothing on the clock ends before the broker's answer reaches the helper",
			after, want)
	}
	requireRunning("8s into the transport's hold, before the row let the answer go")
	letGo()
	testwait.Receive(t, "enroll --helper to read the helper's answer and return", done)
	printed := stdout.String()
	rows := enrollmentsOf(t, rig, runtimeID)
	outcome := fmt.Sprintf("exit %d, stdout %q, stderr %q; the broker's rows for %s: %+v", exit, printed, stderr.String(), runtimeID, rows)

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
	if printed != live[0]+"\n" {
		t.Fatalf("enroll --helper against a broker 8 s slow to answer: %s; want stdout to be the live row's id alone", outcome)
	}
	if recorded, err := os.ReadFile(filepath.Join(keyDir, "enrollment")); err != nil || string(recorded) != live[0]+"\n" {
		t.Fatalf("the key directory's enrollment file holds %q (%v): %s; want the live row's id", recorded, err, outcome)
	}
}
