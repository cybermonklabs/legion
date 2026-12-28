package holdnative

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The exact -test.run selector keeps this child from running a spawning test,
// including in a build without TestMain. It holds a real TCP client socket.
func TestOwnedTCPClientChild(t *testing.T) {
	peer := os.Getenv("HOLDNATIVE_TCP_CLIENT_CHILD")
	if peer == "" {
		return
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	conn, err := net.DialTimeout("tcp4", peer, time.Second)
	if err != nil {
		os.Exit(24)
	}
	fmt.Println(conn.LocalAddr())
	<-term
	_ = conn.Close()
	os.Exit(23)
}

func tcpClientProcess(t *testing.T, run *Run, name string, peer netip.AddrPort) *Process {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	proc, err := run.NewProcess(Command{Name: name, Path: executable, Dir: run.Dir(),
		Args: []string{"-test.run=^TestOwnedTCPClientChild$"}, Env: []string{"HOLDNATIVE_TCP_CLIENT_CHILD=" + peer.String()}})
	if err != nil {
		t.Fatal(err)
	}
	return proc
}

func tcpClientEndpoint(t *testing.T, ctx context.Context, id Identity) netip.AddrPort {
	t.Helper()
	for {
		text, err := os.ReadFile(id.LogPath)
		if err == nil {
			if endpoint, err := netip.ParseAddrPort(strings.TrimSpace(string(text))); err == nil {
				return endpoint
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child did not report its connected endpoint: %v", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Removing the fd/inode join makes the foreign parent's real connection appear
// in the child's reading and fails the exact socket assertion below.
func TestOwnedTCPReadingExcludesAnotherProcessesEstablishedSocket(t *testing.T) {
	t.Parallel()
	run := testRun(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	server := listenerProcess(t, run, "term-exit")
	serverID, err := server.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	peer := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(childPort(t, ctx, serverID)))
	owner := tcpClientProcess(t, run, "owner", peer)
	ownerID, err := owner.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local := tcpClientEndpoint(t, ctx, ownerID)
	foreign, err := net.DialTimeout("tcp4", peer.String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = foreign.Close() }()
	other := tcpClientProcess(t, run, "other", peer)
	otherID, err := other.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	otherLocal := tcpClientEndpoint(t, ctx, otherID)
	reading, err := owner.ReadTCP(ctx, ownerID, peer)
	if err != nil || reading.Before != ownerID || reading.After != ownerID || len(reading.Sockets) != 1 {
		t.Fatalf("owner's reading = %+v, %v; want exactly its own established socket", reading, err)
	}
	socket := reading.Sockets[0]
	if socket.Local != local || socket.Remote != peer || socket.Inode == 0 || socket.FD < 0 || socket.State != "01" {
		t.Fatalf("owned socket = %+v, want %s -> %s with an inode and fd", socket, local, peer)
	}
	otherReading, err := other.ReadTCP(ctx, otherID, peer)
	if err != nil || len(otherReading.Sockets) != 1 || otherReading.Sockets[0].Local != otherLocal ||
		otherReading.Sockets[0].Local == local || otherReading.Sockets[0].Inode == socket.Inode {
		t.Fatalf("other generation's reading = %+v, %v; it must not own the first client's socket", otherReading, err)
	}
	differentPeer := foreign.LocalAddr().(*net.TCPAddr).AddrPort()
	absent, err := owner.ReadTCP(ctx, ownerID, differentPeer)
	if err != nil || len(absent.Sockets) != 0 || absent.After != ownerID {
		t.Fatalf("a different remote endpoint matched: %+v, %v", absent, err)
	}
	// A complete empty reading is valid absence evidence for a different peer,
	// but neither a LISTEN socket nor a connection to another port is a match.
	listening, err := server.ReadTCP(ctx, serverID, peer)
	if err != nil || len(listening.Sockets) != 0 || listening.After != serverID {
		t.Fatalf("LISTEN was treated as an owned established client: %+v, %v", listening, err)
	}
	if _, err := owner.ReadTCP(ctx, otherID, peer); err == nil {
		t.Fatal("accepted another live child's identity")
	}
	reused := ownerID
	reused.StartTicks++
	stale := ownerID
	stale.Generation++
	for _, changed := range []Identity{{}, reused, stale} {
		if _, err := owner.ReadTCP(ctx, changed, peer); err == nil {
			t.Fatalf("accepted an unowned or reused process identity: %+v", changed)
		}
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := owner.ReadTCP(cancelled, ownerID, peer); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ownership read = %v", err)
	}
}

func TestOwnedTCPReadingRejectsAStoppedOrReplacedGeneration(t *testing.T) {
	t.Parallel()
	run := testRun(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	server := listenerProcess(t, run, "term-exit")
	serverID, err := server.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	peer := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(childPort(t, ctx, serverID)))
	client := tcpClientProcess(t, run, "client", peer)
	first, err := client.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = tcpClientEndpoint(t, ctx, first)
	if _, err := client.ReadTCP(ctx, first, peer); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stop(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadTCP(ctx, first, peer); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stopped generation supplied ownership evidence: %v", err)
	}
	second, err := client.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local := tcpClientEndpoint(t, ctx, second)
	if _, err := client.ReadTCP(ctx, first, peer); err == nil {
		t.Fatal("a replacement generation supplied ownership for the original child")
	}
	reading, err := client.ReadTCP(ctx, second, peer)
	if err != nil || reading.Before != second || reading.After != second || len(reading.Sockets) != 1 || reading.Sockets[0].Local != local {
		t.Fatalf("replacement's own socket was not readable: %+v, %v", reading, err)
	}
	if _, err := client.ReadTCP(ctx, second, netip.AddrPort{}); err == nil {
		t.Fatal("accepted an unavailable peer endpoint")
	}
}
