//go:build linux

package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type lookupFunc func(context.Context, string) (uuid.UUID, bool, error)

func (f lookupFunc) SessionForCgroup(ctx context.Context, path string) (uuid.UUID, bool, error) {
	return f(ctx, path)
}

func noSession(context.Context, string) (uuid.UUID, bool, error) { return uuid.Nil, false, nil }

// peerConnectEnv names the socket a copy of this test binary connects to. A copy started with
// -test.run=^TestPeerConnectCopy$ runs that test alone, so it starts no copy of its own.
const (
	peerConnectEnv = "GATEWAY_TEST_PEER_CONNECT"
	peerHoldEnv    = "GATEWAY_TEST_PEER_HOLD"
)

func TestPeerConnectCopy(t *testing.T) {
	path := os.Getenv(peerConnectEnv)
	if path == "" {
		t.Skip("runs only as a copy started by the peer tests")
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(peerHoldEnv) != "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
	_ = conn.Close()
}

// peerCopy is another process connected to a socket of the test's.
type peerCopy struct {
	cmd     *exec.Cmd
	release io.WriteCloser
	conn    *net.UnixConn
	bound   unix.Timespec
}

func connectFromCopy(t *testing.T, hold bool) *peerCopy {
	t.Helper()
	path := filepath.Join(t.TempDir(), "acp.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestPeerConnectCopy$")
	cmd.Env = append(os.Environ(), peerConnectEnv+"="+path)
	p := &peerCopy{cmd: cmd}
	if hold {
		cmd.Env = append(cmd.Env, peerHoldEnv+"=1")
		if p.release, err = cmd.StdinPipe(); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if p.release != nil {
			_ = p.release.Close()
		}
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	a, err := newUnixAcceptor(ln)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if p.conn, p.bound, err = a.next(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.conn.Close() })
	return p
}

// exit waits until the copy has ended, leaving it unreaped (a zombie) or reaped.
func (p *peerCopy) exit(t *testing.T, reap bool) {
	t.Helper()
	if p.release != nil {
		_ = p.release.Close()
	}
	if _, err := io.Copy(io.Discard, p.conn); err != nil {
		t.Fatal(err)
	}
	if reap {
		if err := p.cmd.Wait(); err != nil {
			t.Fatalf("the copy failed: %v", err)
		}
		return
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(p.cmd.Process.Pid) + "/stat")
		if err == nil {
			if end := strings.LastIndexByte(string(data), ')'); end > 0 && strings.HasPrefix(string(data[end+1:]), " Z") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the copy never became a zombie: %s, %v", data, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func testProbe(t *testing.T, mode peerMode, delegated string, lookup SessionCgroupLookup) peerProbe {
	t.Helper()
	p, err := newPeerProbe(mode, delegated, lookup)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func supportedModes(t *testing.T) []peerMode {
	t.Helper()
	mode, err := probePeerMode()
	if err != nil {
		t.Fatal(err)
	}
	if mode == peerPidfdSocket {
		return []peerMode{peerPidfdSocket, peerPidfdOpen}
	}
	t.Logf("this kernel has no SO_PEERPIDFD; only %s is tested", peerPidfdOpen)
	return []peerMode{peerPidfdOpen}
}

func TestSocketAuthorityByCgroup(t *testing.T) {
	t.Parallel()
	for _, mode := range supportedModes(t) {
		t.Run(mode.String(), func(t *testing.T) {
			p := connectFromCopy(t, true)
			time.Sleep(20 * time.Millisecond)
			bound, err := bootTime()
			if err != nil {
				t.Fatal(err)
			}
			session := uuid.New()
			tool, err := testProbe(t, mode, "/", lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) {
				return session, true, nil
			})).inspect(t.Context(), p.conn, bound)
			if err != nil || !tool.IsTool || tool.Session != session || tool.UID != uint32(os.Getuid()) {
				t.Fatalf("a peer in a session's cgroup = %+v, %v", tool, err)
			}
			if _, err := testProbe(t, mode, "/", lookupFunc(noSession)).inspect(t.Context(), p.conn, bound); err == nil {
				t.Fatal("a peer in the service's cgroup with no session was admitted")
			}
			person, err := testProbe(t, mode, "/not-the-service", lookupFunc(func(context.Context, string) (uuid.UUID, bool, error) {
				t.Fatal("a peer outside the service's cgroup reached the session lookup")
				return uuid.Nil, false, nil
			})).inspect(t.Context(), p.conn, bound)
			if err != nil || person.IsTool || person.UID != uint32(os.Getuid()) {
				t.Fatalf("a peer outside the service's cgroup = %+v, %v", person, err)
			}
		})
	}
}

func TestAnExitedPeerIsRefused(t *testing.T) {
	t.Parallel()
	for _, mode := range supportedModes(t) {
		for _, reap := range []bool{false, true} {
			name := mode.String() + "/zombie"
			if reap {
				name = mode.String() + "/reaped"
			}
			t.Run(name, func(t *testing.T) {
				p := connectFromCopy(t, false)
				p.exit(t, reap)
				if peer, err := testProbe(t, mode, "/not-the-service", lookupFunc(noSession)).inspect(t.Context(), p.conn, p.bound); err == nil {
					t.Fatalf("an exited peer was admitted as %+v", peer)
				}
			})
		}
	}
}

// The pid a connection's credentials name is taken by another process between the accept and the
// reads of /proc. Through the socket's own pidfd the gateway sees the connector gone, whatever the
// pid's new process shows.
func TestAPidReusedAfterTheAcceptIsRefused(t *testing.T) {
	t.Parallel()
	for _, mode := range supportedModes(t) {
		if mode != peerPidfdSocket {
			continue
		}
		p := connectFromCopy(t, true)
		proc := t.TempDir()
		probe := testProbe(t, mode, "/not-the-service", lookupFunc(noSession))
		probe.procRoot = proc
		probe.held = func(pid int) {
			p.exit(t, true)
			dir := filepath.Join(proc, strconv.Itoa(pid))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(strconv.Itoa(pid)+" (sh) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 1 0 0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte("0::/user.slice\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if peer, err := probe.inspect(t.Context(), p.conn, p.bound); err == nil {
			t.Fatalf("a peer whose pid was reused was admitted as %+v", peer)
		}
	}
}

// On a kernel without SO_PEERPIDFD, the pid may name a process that took it after the connector
// left; it is refused when it did not start before the accept.
func TestAPeerThatStartedAfterTheAcceptIsRefused(t *testing.T) {
	t.Parallel()
	early, err := bootTime()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	p := connectFromCopy(t, true)
	probe := testProbe(t, peerPidfdOpen, "/not-the-service", lookupFunc(noSession))
	if peer, err := probe.inspect(t.Context(), p.conn, early); err == nil {
		t.Fatalf("a process that started after the bound was admitted as %+v", peer)
	}
	time.Sleep(20 * time.Millisecond)
	late, err := bootTime()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probe.inspect(t.Context(), p.conn, late); err != nil {
		t.Fatalf("a process that started before the bound was refused: %v", err)
	}
}

// An error taking the socket's own pidfd refuses the connection; it never falls back to opening
// the pid, which may name another process.
func TestThePidfdModeNeverFallsBack(t *testing.T) {
	t.Parallel()
	modes := supportedModes(t)
	if modes[0] != peerPidfdSocket {
		t.Skip("this kernel has no SO_PEERPIDFD")
	}
	p := connectFromCopy(t, true)
	probe := testProbe(t, peerPidfdSocket, "/not-the-service", lookupFunc(noSession))
	probe.peerPidfd = func(int) (int, error) { return -1, unix.EINVAL }
	if peer, err := probe.inspect(t.Context(), p.conn, p.bound); !errors.Is(err, unix.EINVAL) {
		t.Fatalf("a failed SO_PEERPIDFD gave %+v, %v; want the refusal", peer, err)
	}
}

func TestStartedBeforeTheBoundRefusesTheSameTick(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		start uint64
		bound unix.Timespec
		want  bool
	}{
		{99, unix.Timespec{Sec: 1}, true},
		{100, unix.Timespec{Sec: 1}, false},
		{101, unix.Timespec{Sec: 1}, false},
		{100, unix.Timespec{Sec: 1, Nsec: 9_999_999}, false},
		{100, unix.Timespec{Sec: 1, Nsec: 10_000_000}, true},
		{0, unix.Timespec{Sec: -1}, false},
		{0, unix.Timespec{Sec: 1, Nsec: 1_000_000_000}, false},
	} {
		if got := startedBefore(tc.start, tc.bound, 100); got != tc.want {
			t.Errorf("startedBefore(%d, %+v) = %v, want %v", tc.start, tc.bound, got, tc.want)
		}
	}
}
