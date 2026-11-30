// packages/envoy/cmd/cipher/relogin_linux_test.go
//go:build linux

// The weekly re-login runs while the helper still holds the credential the last login issued. A
// re-login the operator denies, or lets expire, leaves that credential in place, and the helper
// keeps enrolling sessions with it, so login-status reports the credential the helper holds
// rather than the outcome of the most recent login. These tests drive the real CLI against a real
// helper and a real broker (ciphertest.NewRig), as internal/cipher/helper's contract test does.
// Linux-only for the real helper's pidfd pinning.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestLoginStatusFollowsTheCredentialTheHelperHolds: an approved machine login, then a re-login
// the operator denies. The denied `machine login` exits 1 naming the denial, while login-status
// reads issued and exits 0, since the helper still holds the first login's credential, and says on
// stderr that the most recent login was denied. While the credential is held, login-status ends
// with the expiry the broker minted it with, a week out, and a box the helper enrolls with it
// reads its grants through `agent-secrets self` and an agent-tier secret's value through the client's
// grant values. Once the broker refuses that credential, login-status exits 1 saying so, and a
// re-login denied while the helper holds no credential reads denied and exits 1.
func TestLoginStatusFollowsTheCredentialTheHelperHolds(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	loginStatus := func() (string, string, int) {
		t.Helper()
		return runAgentSecrets(t, binary, rig.URL, t.TempDir(), []string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock}, "machine", "login-status")
	}
	const prefix = "agent-secrets machine login-status: "

	// --- an approved login: the helper holds its credential ---
	if code, exit, stderr := machineLoginThen(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("approved machine login (code %s): exit %d, stderr %q; want 0", code, exit, stderr)
	}
	if !h.srv.Broker.HasCredential() {
		t.Fatal("the approved login installed no launcher credential")
	}
	var minted time.Time
	if err := rig.Store.Pool.QueryRow(testwait.Context(t), `select expires_at from launcher_credentials where expires_at > now()`).Scan(&minted); err != nil {
		t.Fatalf("read the minted credential's expiry: %v", err)
	}
	// A week less the seconds the test has run so far.
	expiry := prefix + "the machine login renews itself; without a refresh it lapses at " + minted.UTC().Format(time.RFC3339) + " (in 6d23h"
	const expiryEnd = "m)\n"
	if stdout, stderr, exit := loginStatus(); exit != 0 || stdout != "issued\n" || !strings.HasPrefix(stderr, expiry) || !strings.HasSuffix(stderr, expiryEnd) || strings.Count(stderr, "\n") != 1 {
		t.Fatalf("login-status after the approved login: exit %d, stdout %q, stderr %q; want 0, %q, %q…%q", exit, stdout, stderr, "issued\n", expiry, expiryEnd)
	}

	// --- a box the helper enrolls: self lists its grant, and its agent-tier secret comes back ---
	boxKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := helper.CallContext(testwait.Context(t), h.sock, helper.Request{Op: "enroll-session-key", RuntimeID: "self-box-" + t.Name(), Thumbprint: thumbprint})
	if err != nil || !enrolled.OK {
		t.Fatalf("enroll-session-key with the approved login's credential: %+v %v", enrolled, err)
	}
	keyDir := writeKeyDir(t, boxKey, enrolled.EnrollmentID)
	stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "request", "TEST_AUTO_SECRET", "--json")
	var granted RequestResult
	if err := json.Unmarshal([]byte(stdout), &granted); exit != 0 || err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("request TEST_AUTO_SECRET from the box: exit %d, stdout %q, stderr %q; want it granted at once", exit, stdout, stderr)
	}
	wantGrant := "grant: " + *granted.GrantID + " (request " + granted.RequestID + ", expires "
	if stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "self"); exit != 0 || !strings.Contains(stdout, wantGrant) {
		t.Fatalf("self after the grant: exit %d, stdout %q, stderr %q; want a line starting %q", exit, stdout, stderr, wantGrant)
	}
	values, err := newClient(cipheraddr.New(rig.URL)).GrantValues(testwait.Context(t), &fileSigner{key: boxKey, enrollmentID: enrolled.EnrollmentID}, *granted.GrantID, releaseCall{})
	if err != nil || values.Values["TEST_AUTO_SECRET"] != "test-auto-secret-v1" {
		t.Fatalf("grant values of the agent-tier secret: %+v %v; want TEST_AUTO_SECRET released", values, err)
	}

	// --- a re-login the operator denies: the first credential is still held ---
	denied, exit, stderr := machineLoginThen(t, rig, binary, h, "deny", nil)
	if exit != 1 || stderr != "agent-secrets machine login: denied\n" {
		t.Fatalf("denied machine login (code %s): exit %d, stderr %q; want 1 naming the denial", denied, exit, stderr)
	}
	if !h.srv.Broker.HasCredential() {
		t.Fatal("a denied re-login must leave the earlier login's credential in place")
	}
	want := prefix + "the most recent machine login (code " + denied + ") was denied; the helper still holds the launcher credential an earlier login issued\n" + expiry
	if stdout, stderr, exit := loginStatus(); exit != 0 || stdout != "issued\n" || !strings.HasPrefix(stderr, want) || !strings.HasSuffix(stderr, expiryEnd) || strings.Count(stderr, "\n") != 2 {
		t.Fatalf("login-status after a denied re-login: exit %d, stdout %q, stderr %q; want 0, %q, %q…%q", exit, stdout, stderr, "issued\n", want, expiryEnd)
	}

	// --- the broker refuses the held credential ---
	refuseTheHeldCredential(t, rig, h.srv, h.sock)
	want = prefix + "the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); run: agent-secrets machine login, and have a human approve it\n"
	if stdout, stderr, exit := loginStatus(); exit != 1 || stdout != "expired\n" || stderr != want {
		t.Fatalf("login-status after the broker refused the credential: exit %d, stdout %q, stderr %q; want 1, %q, %q", exit, stdout, stderr, "expired\n", want)
	}

	// --- a re-login denied while the helper holds no credential ---
	if code, exit, stderr := machineLoginThen(t, rig, binary, h, "deny", nil); exit != 1 {
		t.Fatalf("denied machine login (code %s): exit %d, stderr %q; want 1", code, exit, stderr)
	}
	want = prefix + "the most recent machine login was denied; run: agent-secrets machine login, and have a human approve it\n"
	if stdout, stderr, exit := loginStatus(); exit != 1 || stdout != "denied\n" || stderr != want {
		t.Fatalf("login-status after a denied login with no credential held: exit %d, stdout %q, stderr %q; want 1, %q, %q", exit, stdout, stderr, "denied\n", want)
	}
}

// machineLoginThen is machineLoginAround: the rows that log the machine in and then act under
// that login call it by this name.
func machineLoginThen(t *testing.T, rig *ciphertest.Rig, binary string, h *loginHelper, action string, before func()) (code string, exit int, stderr string) {
	t.Helper()
	return machineLoginAround(t, rig, binary, h, action, before)
}

// machineLoginAround runs `agent-secrets machine login` against h's helper and reads the code it
// prints. The command reaches the helper through a proxy that holds its login-status reads
// (holdLoginStatus), and nothing decides the login before its first read is held there: so the
// command reads the login only once the helper has settled it, and never sleeps between two reads.
// While that read is held, it runs before (when non-nil) with the login still pending, then
// decides the login on the broker as the operator does on Dispatch's machine-login page
// (ciphertest.Rig.DecideMachineLogin; action is "approve" or "deny"), moves the helper's poll of
// the decided login past its wait (h.poll), waits until the helper's login state holds this code
// settled, and lets the held read go. The held read is the built command's own read, which its
// 10 s bound on the wall clock (machine.go) still bounds, so everything a row runs while the read
// is held (before, the decision, the poll, the settle) must take well under 10 s: a before that
// takes longer makes the command exit 1 with an i/o timeout. It returns the code with the
// command's exit status and stderr once the command has read the decision and exited. Each wait is
// testwait's, so a command that prints no code, sends no status read or never exits, and a helper
// that never settles the login, fail the test before the binary's deadline naming what it waited
// for, and a command still running at the test's end is killed and its stderr logged.
func machineLoginAround(t *testing.T, rig *ciphertest.Rig, binary string, h *loginHelper, action string, before func()) (code string, exit int, stderr string) {
	t.Helper()
	hold := holdLoginStatus(t, h.sock)
	cmd := exec.Command(binary, "machine", "login")
	cmd.Env = append(os.Environ(), "AGENT_SECRETS_HELPER_SOCK="+hold.sock, "AGENT_SECRETS_URL="+rig.URL, "AGENT_SECRETS_KEY_DIR=", "AGENT_SECRETS_APPROVE_URL=")
	var errOut strings.Builder
	cmd.Stderr = &errOut
	out, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var waitErr error
	waited := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(waited) }()
	t.Cleanup(func() {
		killed := cmd.Process.Kill() == nil
		testwait.Receive(t, "the killed machine login to exit", waited)
		if killed {
			t.Logf("machine login still ran at the test's end and was killed; its stderr: %q", errOut.String())
		}
	})
	// The first line of stdout, or that there was none, is stored before first closes; the rest
	// is read on, so the command never blocks writing it.
	var firstLine string
	var printed bool
	first := make(chan struct{})
	go func() {
		lines := bufio.NewScanner(out)
		if printed = lines.Scan(); printed {
			firstLine = lines.Text()
		}
		close(first)
		for lines.Scan() {
		}
	}()
	testwait.Receive(t, "machine login to print its first line", first)
	if !printed {
		testwait.Receive(t, "machine login to exit after it printed no code", waited)
		t.Fatalf("machine login printed no code; stderr %q", errOut.String())
	}
	code, ok := strings.CutPrefix(firstLine, "machine login code: ")
	if !ok {
		t.Fatalf("machine login's first line is %q, want the machine login code", firstLine)
	}
	// The command prints its code before it sends its first read. This wait makes before, the
	// decision, the poll and the settle all come while that read is held at the proxy; without it
	// they could all end before the read was sent. A command that exits before that read fails the
	// row at once with its stderr.
	testwait.Until(t, "machine login's first status read to reach the proxy", func() (string, bool) {
		select {
		case <-hold.held:
			return "the proxy holds it", true
		case <-waited:
			t.Fatalf("machine login printed code %s, then exited before its first status read reached the proxy (%v); stderr %q", code, waitErr, errOut.String())
		default:
		}
		return "no status read held, the command still running", false
	})
	if before != nil {
		before()
	}

	rig.DecideMachineLogin(t, code, action == "approve")
	h.poll(t)
	testwait.Until(t, "the helper to settle machine login "+code+" (its login state)", func() (string, bool) {
		ls := h.srv.Broker.LoginStatus()
		return fmt.Sprintf("%+v", ls), ls.Code == code && ls.State != "pending"
	})
	hold.release()

	testwait.Receive(t, "machine login to read the "+action+" decision and exit", waited)
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		t.Fatalf("machine login: %v", waitErr)
	}
	return code, cmd.ProcessState.ExitCode(), errOut.String()
}

// loginHelper is a real helper a row logs the machine in at (serveLoginHelper): its server, its
// socket, and poll, the step that moves the helper's first device poll of a decided login past
// its wait. poll is the one owner of that move for each login.
type loginHelper struct {
	srv  *helper.Server
	sock string
	poll func(t *testing.T)
}

// serveLoginHelper serves a real helper (serveRealHelperWith) against the broker at brokerURL,
// whose device authorization answers interval, sending its broker calls through client; a nil
// client is a client of its own, as serveRealHelper makes one. The helper's Broker.Clock is a fake
// of the row's own, set before each tune runs, so it holds the wait before each device poll
// (loginWait) until poll moves it. The fake starts at the wall clock's moment, since the expiry
// watch arms the wall-clock expiry less the fake's moment. poll moves the fake past the decided
// login's one poll (pollDecidedLogin on that fake and the helper's Broker).
func serveLoginHelper(t *testing.T, brokerURL, operator string, interval time.Duration, client *http.Client, tune ...func(*helper.Server)) *loginHelper {
	t.Helper()
	if client == nil {
		client = &http.Client{Transport: &http.Transport{}}
		t.Cleanup(client.CloseIdleConnections)
	}
	polls := clocktest.New(time.Now())
	tune = append([]func(*helper.Server){func(srv *helper.Server) { srv.Broker.Clock = polls }}, tune...)
	srv, sock := serveRealHelperWith(t, brokerURL, operator, client, tune...)
	return &loginHelper{srv: srv, sock: sock, poll: func(t *testing.T) {
		t.Helper()
		pollDecidedLogin(t, polls, interval, srv.Broker)
	}}
}

// pollDecidedLogin is the one device poll of a machine login the broker has decided, where polls
// is b's Clock. It requires that b's poll of that login waits exactly interval from the
// fake's moment, with no earlier timer armed (no poll ran before the decision, so no slow_down
// lengthened the wait), then moves the fake that far: one poll, which the decided code answers.
// It waits for that one deadline rather than for a count of timers, since after b's first login
// its refresh loop and its expiry watch are armed on the same clock, a day or more out. A failure
// prints the deadlines armed and b's login state. serveLoginHelper's poll and loggedInElsewhere
// each move their login's poll through it.
func pollDecidedLogin(t *testing.T, polls *clocktest.Fake, interval time.Duration, b *helper.Broker) {
	t.Helper()
	want := polls.Now().Add(interval)
	armed := polls.AwaitArmedAt(t, "the helper's poll of the decided machine login to arm its wait", want)
	if !armed[0].Equal(want) {
		t.Fatalf("the helper's poll of the decided machine login waits on its clock until %v; want %s first (%s after %s), the helper's login state %+v", armed, want, interval, want.Add(-interval), b.LoginStatus())
	}
	polls.Advance(interval)
}

// statusHold is a proxy in front of a helper's socket (holdLoginStatus). sock is the proxy's
// socket, held closes at the first login-status read the proxy holds, and release lets every held
// read go to the helper.
type statusHold struct {
	sock    string
	held    <-chan struct{}
	release func()
}

// holdLoginStatus serves a proxy in front of the helper at upstream, for the `machine login`
// command alone: the other commands and the helper reads of a row use the helper's own socket.
// Each connection carries one request (helper.Server's Serve), so the proxy reads that line before
// it dials the helper. A login-status request that comes before release waits there, with nothing
// sent to the helper, until release or the test's end; every other request, and each login-status
// that comes after release, goes to the helper at once. The proxy writes the helper's own reply
// back unchanged and closes both ends: it makes no reply of its own, so the command reads only
// what the helper says. login and login-status are no peer ops, so the helper judges no request by
// the proxy's process. A held read is the command's own read, which the command's 10 s bound
// (machine.go) still bounds; for the built command machineLoginAround runs, that bound is on the
// wall clock, so everything a row runs while the read is held (before, the decision, the poll, the
// settle) must take well under 10 s, and a before that takes longer makes the command exit 1 with
// an i/o timeout. Its goroutines call no method of t: a forwarding error is kept and reported by
// its cleanup, which closes the listener and every connection the proxy holds, then waits for each
// of its goroutines.
func holdLoginStatus(t *testing.T, upstream string) *statusHold {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "hold.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	held, released, stopping := make(chan struct{}), make(chan struct{}), make(chan struct{})
	markHeld := sync.OnceFunc(func() { close(held) })
	var (
		mu      sync.Mutex
		stopped bool
		open    []net.Conn
		failed  []error
	)
	// keep records c for the cleanup to close, or closes it at once when the cleanup has begun, so
	// no connection the proxy opens or accepts outlives the cleanup.
	keep := func(c net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			c.Close()
			return false
		}
		open = append(open, c)
		return true
	}
	// fail keeps a forwarding error for the cleanup to report. An error that comes once the cleanup
	// has begun is the cleanup's own close of a connection, so it is not kept.
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			failed = append(failed, err)
		}
	}
	var running sync.WaitGroup
	running.Add(1)
	go func() {
		defer running.Done()
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			if !keep(conn) {
				continue
			}
			running.Add(1)
			go func(conn *net.UnixConn) {
				defer running.Done()
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					fail(fmt.Errorf("read the request: %w", err))
					return
				}
				var req helper.Request
				if json.Unmarshal(line, &req) == nil && req.Op == "login-status" {
					select {
					case <-released:
					default:
						markHeld()
						select {
						case <-released:
						case <-stopping:
							return
						}
					}
				}
				up, err := net.Dial("unix", upstream)
				if err != nil {
					fail(fmt.Errorf("dial the helper for %s: %w", req.Op, err))
					return
				}
				if !keep(up) {
					return
				}
				defer up.Close()
				if _, err := up.Write(line); err != nil {
					fail(fmt.Errorf("send %s to the helper: %w", req.Op, err))
					return
				}
				if _, err := io.Copy(conn, up); err != nil {
					fail(fmt.Errorf("relay the helper's reply to %s: %w", req.Op, err))
				}
			}(conn)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		stopped = true
		for _, c := range open {
			c.Close()
		}
		mu.Unlock()
		close(stopping)
		ended := make(chan struct{})
		go func() { running.Wait(); close(ended) }()
		testwait.Receive(t, "the login-status proxy's goroutines to end", ended)
		for _, err := range failed {
			t.Errorf("the login-status proxy in front of the helper at %s: %v", upstream, err)
		}
	})
	return &statusHold{sock: sock, held: held, release: sync.OnceFunc(func() { close(released) })}
}

// refuseTheHeldCredential makes the broker refuse the launcher credential srv's helper holds:
// it expires every live credential by direct SQL, then asks the helper at sock to enroll a box,
// which the broker answers 401 LAUNCHER_INVALID, and requires that the helper cleared it.
func refuseTheHeldCredential(t *testing.T, rig *ciphertest.Rig, srv *helper.Server, sock string) {
	t.Helper()
	if _, err := rig.Store.Pool.Exec(testwait.Context(t),
		`update launcher_credentials set expires_at = now() - interval '1 minute' where expires_at > now()`); err != nil {
		t.Fatalf("expire the launcher credential: %v", err)
	}
	boxKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := helper.CallContext(testwait.Context(t), sock, helper.Request{Op: "enroll-session-key", RuntimeID: "box-" + t.Name(), Thumbprint: thumbprint}); err != nil || resp.OK {
		t.Fatalf("enroll-session-key with an expired credential: %+v %v; want the broker's refusal", resp, err)
	}
	if srv.Broker.HasCredential() {
		t.Fatal("the broker's refusal must clear the launcher credential")
	}
}
