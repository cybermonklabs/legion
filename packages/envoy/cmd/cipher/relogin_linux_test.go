//go:build linux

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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("approved machine login (code %s): exit %d, stderr %q; want 0", code, exit, stderr)
	}
	if !h.srv.Broker.HasCredential() {
		t.Fatal("the approved login installed no launcher credential")
	}
	var minted time.Time
	if err := rig.Store.Pool.QueryRow(testwait.Context(t), `select expires_at from launcher_credentials where expires_at > now()`).Scan(&minted); err != nil {
		t.Fatalf("read the minted credential's expiry: %v", err)
	}
	expires := minted.UTC().Truncate(time.Second)
	const left = "(in LEFT)"
	loginStatusAt := func(want string) (stdout, stderr string, exit int, lines []string) {
		t.Helper()
		before := time.Now()
		stdout, stderr, exit = loginStatus()
		return stdout, stderr, exit, expiryLines(want, left, expires, before, time.Now())
	}
	expiry := prefix + "the machine login renews itself; without a refresh it lapses at " + expires.Format(time.RFC3339) + " " + left + "\n"
	if stdout, stderr, exit, lines := loginStatusAt(expiry); exit != 0 || stdout != "issued\n" || !slices.Contains(lines, stderr) {
		t.Fatalf("login-status after the approved login: exit %d, stdout %q, stderr %q; want 0, %q, one of %q", exit, stdout, stderr, "issued\n", lines)
	}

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

	denied, exit, stderr := machineLoginAround(t, rig, binary, h, "deny", nil)
	if exit != 1 || stderr != "agent-secrets machine login: denied\n" {
		t.Fatalf("denied machine login (code %s): exit %d, stderr %q; want 1 naming the denial", denied, exit, stderr)
	}
	if !h.srv.Broker.HasCredential() {
		t.Fatal("a denied re-login must leave the earlier login's credential in place")
	}
	want := prefix + "the most recent machine login (code " + denied + ") was denied; the helper still holds the launcher credential an earlier login issued\n" + expiry
	if stdout, stderr, exit, lines := loginStatusAt(want); exit != 0 || stdout != "issued\n" || !slices.Contains(lines, stderr) {
		t.Fatalf("login-status after a denied re-login: exit %d, stdout %q, stderr %q; want 0, %q, one of %q", exit, stdout, stderr, "issued\n", lines)
	}

	refuseTheHeldCredential(t, rig, h.srv, h.sock)
	want = prefix + "the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); run: agent-secrets machine login, and have a human approve it\n"
	if stdout, stderr, exit := loginStatus(); exit != 1 || stdout != "expired\n" || stderr != want {
		t.Fatalf("login-status after the broker refused the credential: exit %d, stdout %q, stderr %q; want 1, %q, %q", exit, stdout, stderr, "expired\n", want)
	}

	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "deny", nil); exit != 1 {
		t.Fatalf("denied machine login (code %s): exit %d, stderr %q; want 1", code, exit, stderr)
	}
	want = prefix + "the most recent machine login was denied; run: agent-secrets machine login, and have a human approve it\n"
	if stdout, stderr, exit := loginStatus(); exit != 1 || stdout != "denied\n" || stderr != want {
		t.Fatalf("login-status after a denied login with no credential held: exit %d, stdout %q, stderr %q; want 1, %q, %q", exit, stdout, stderr, "denied\n", want)
	}
}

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
		<-waited
		if killed {
			t.Logf("machine login still ran at the test's end and was killed; its stderr: %q", errOut.String())
		}
	})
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

type loginHelper struct {
	srv  *helper.Server
	sock string
	poll func(t *testing.T)
}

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

func pollDecidedLogin(t *testing.T, polls *clocktest.Fake, interval time.Duration, b *helper.Broker) {
	t.Helper()
	want := polls.Now().Add(interval)
	armed := polls.AwaitArmedAt(t, "the helper's poll of the decided machine login to arm its wait", want)
	if !armed[0].Equal(want) {
		t.Fatalf("the helper's poll of the decided machine login waits on its clock until %v; want %s first (%s after %s), the helper's login state %+v", armed, want, interval, want.Add(-interval), b.LoginStatus())
	}
	polls.Advance(interval)
}

type statusHold struct {
	sock    string
	held    <-chan struct{}
	release func()
}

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
		running.Wait()
		for _, err := range failed {
			t.Errorf("the login-status proxy in front of the helper at %s: %v", upstream, err)
		}
	})
	return &statusHold{sock: sock, held: held, release: sync.OnceFunc(func() { close(released) })}
}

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
