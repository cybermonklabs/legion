package sessionproxy

import (
	"context"
	"net"
	"testing"
)

func TestPeaksCountConcurrentPairsBySide(t *testing.T) {
	t.Parallel()
	p := &Proxy{conns: make(map[net.Conn]net.Conn), sides: make(map[net.Conn]Side)}
	pair := func(side Side) net.Conn {
		client, peer := net.Pipe()
		upstream, remote := net.Pipe()
		t.Cleanup(func() { client.Close(); peer.Close(); upstream.Close(); remote.Close() })
		if !p.track(client, upstream, side) { t.Fatal("track refused") }
		return client
	}
	a := pair(SideAgent)
	b := pair(SideAgent)
	l := pair(SideLauncher)
	p.untrack(a)
	p.untrack(b)
	p.untrack(l)
	pair(SideLauncher)
	if agent, launcher := p.Peaks(); agent != 2 || launcher != 1 {
		t.Fatalf("peaks = (%d, %d), want (2, 1)", agent, launcher)
	}
}

func TestProxyClassifiesConnectedPeers(t *testing.T) {
	t.Parallel()
	requirePeerReads(t)
	up := newUpstream(t)
	dialer := &fakeDialer{addr: up.listener.Addr().String()}
	socket := socketPath(t)
	proxy := startConfigured(context.Background(), t, up, Config{
		Socket: socket, NewDialer: dialer.build,
		Side: func(Peer) Side { return SideLauncher },
	})
	t.Cleanup(func() { _ = proxy.Close() })
	client, err := net.Dial("unix", socket)
	if err != nil { t.Fatal(err) }
	defer client.Close()
	server := up.next(t)
	defer server.Close()
	writeAll(t, client, "x")
	if got := readString(t, server, 1); got != "x" { t.Fatalf("upstream read %q", got) }
	if agent, launcher := proxy.Peaks(); agent != 0 || launcher != 1 {
		t.Fatalf("peaks = (%d, %d), want (0, 1)", agent, launcher)
	}
}
