package testport

import (
	"math/rand/v2"
	"net"
	"runtime"
)

// LoopbackIP is an address for one test listener a client dials: on Linux, where every address of
// 127.0.0.0/8 is the loopback, one of them chosen at random and never 127.0.0.1, and elsewhere
// 127.0.0.1.
//
// A listener holds its port only while its test runs. A client that test leaves behind keeps
// dialing the address (nats.go reconnects for minutes, a bus client forever), and Docker or the
// kernel can give the same port to a later listener, in the same test binary or in another of
// the binaries go test runs beside it, and that listener's test then takes a stranger's
// connections for its own. The leftover client dials the address its own listener had, so a
// listener on an address of its own is out of its reach, whichever port it gets.
//
// It is a copy of packages/envoy/internal/testport's LoopbackIP, for the reason
// packages/envoy/internal/testtmp gives: Go's internal rule keeps each module from importing the
// other's. Change one and change the other.
func LoopbackIP() net.IP {
	if runtime.GOOS != "linux" {
		return net.IPv4(127, 0, 0, 1).To4()
	}
	return net.IPv4(127, byte(1+rand.IntN(254)), byte(rand.IntN(256)), byte(1+rand.IntN(254))).To4()
}

// ListenLoopback listens on a port the kernel chooses at an address LoopbackIP picks.
func ListenLoopback() (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort(LoopbackIP().String(), "0"))
}
