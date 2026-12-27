//go:build linux

package holddriver

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestFixedPortsConcurrentAllocationsExcludeAutomaticRange(t *testing.T) {
	// Not parallel: independent allocator fixtures probe the same fixed loopback port space.
	a, err := newFixedPortAllocator(kernelAutomaticPortRange, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(kernelAutomaticPortRange)
	if err != nil {
		t.Fatal(err)
	}
	var first, last int
	if n, err := fmt.Sscan(string(raw), &first, &last); err != nil || n != 2 {
		t.Fatalf("read actual automatic range: scanned %d ports: %v", n, err)
	}

	const workers, batch = 8, 8
	type allocation struct {
		ports []int
		err   error
	}
	start := make(chan struct{})
	results := make(chan allocation, workers)
	for range workers {
		go func() {
			<-start
			ports, err := a.allocate(t.Context(), batch)
			results <- allocation{ports, err}
		}()
	}
	close(start)
	seen := make(map[int]bool, workers*batch)
	for range workers {
		result := <-results
		if result.err != nil {
			t.Errorf("concurrent allocation: %v", result.err)
			continue
		}
		if len(result.ports) != batch {
			t.Errorf("allocation returned %d ports, want %d", len(result.ports), batch)
		}
		for _, port := range result.ports {
			if port < firstFixedPort || port > lastFixedPort || (port >= first && port <= last) {
				t.Fatalf("fixed port %d is not unprivileged and outside actual automatic range %d-%d", port, first, last)
			}
			if seen[port] {
				t.Fatalf("concurrent allocations both returned port %d", port)
			}
			seen[port] = true
			listenTestFixedPort(t, port)
		}
	}
	if len(seen) != workers*batch {
		t.Fatalf("allocated %d distinct ports, want %d", len(seen), workers*batch)
	}
	// These sockets use the same automatic assignment as the other runtime fixtures.
	for range workers {
		ln := listenTestFixedPort(t, 0)
		port := ln.Addr().(*net.TCPAddr).Port
		if port < first || port > last || seen[port] {
			t.Fatalf("automatic port %d overlaps fixed ports or is outside actual range %d-%d", port, first, last)
		}
	}
}

func TestFixedPortsNeverReuseClosedOrOccupiedCandidates(t *testing.T) {
	// Not parallel: independent allocator fixtures probe the same fixed loopback port space.
	scout, err := newFixedPortAllocator(kernelAutomaticPortRange, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	occupiedPort := allocateTestFixedPorts(t, scout, 1)[0]
	occupied := listenTestFixedPort(t, occupiedPort)
	a, err := newFixedPortAllocator(kernelAutomaticPortRange, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	first := allocateTestFixedPorts(t, a, 1)[0]
	if first <= occupiedPort {
		t.Fatalf("allocated port %d, want a port after occupied candidate %d", first, occupiedPort)
	}
	if err := occupied.Close(); err != nil {
		t.Fatal(err)
	}
	// The occupied candidate and the first successful probe are now both closed.
	second := allocateTestFixedPorts(t, a, 1)[0]
	if second <= first {
		t.Fatalf("allocated port %d after closed probe %d, want a strictly later port", second, first)
	}
	caseSocket := listenTestFixedPort(t, second)
	if err := caseSocket.Close(); err != nil {
		t.Fatal(err)
	}
	third := allocateTestFixedPorts(t, a, 1)[0]
	if third <= second {
		t.Fatalf("allocated port %d after closed case socket %d, want a strictly later port", third, second)
	}
	listenTestFixedPort(t, occupiedPort)
	listenTestFixedPort(t, first)
	listenTestFixedPort(t, second)
	listenTestFixedPort(t, third)
}

func TestFixedPortsSkipBothAutomaticRangeBoundaries(t *testing.T) {
	// Not parallel: independent allocator fixtures probe the same fixed loopback port space.
	scout, err := newFixedPortAllocator(kernelAutomaticPortRange, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	ports := allocateTestFixedPorts(t, scout, 4)
	for _, row := range []struct {
		name string
		next int
	}{
		{"first excluded port", ports[1]},
		{"last excluded port", ports[2]},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := testFixedPortAllocator(t, fmt.Sprintf("%d\t%d\n", ports[1], ports[2]))
			a.next = ports[0]
			if got := allocateTestFixedPorts(t, a, 1)[0]; got != ports[0] {
				t.Fatalf("port before excluded range = %d, want %d", got, ports[0])
			}
			a.next = row.next
			got := allocateTestFixedPorts(t, a, 1)[0]
			if got != ports[3] {
				t.Fatalf("allocation from boundary %d = %d, want first available port %d after excluded range %d-%d", row.next, got, ports[3], ports[1], ports[2])
			}
			listenTestFixedPort(t, got)
		})
	}
}

func TestFixedPortsExhaustionDoesNotReuseAReleasedProbe(t *testing.T) {
	// Not parallel: independent allocator fixtures probe the same fixed loopback port space.
	scout, err := newFixedPortAllocator(kernelAutomaticPortRange, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	port := allocateTestFixedPorts(t, scout, 1)[0]
	a := testFixedPortAllocator(t, fmt.Sprintf("%d %d", port+1, lastFixedPort))
	a.next = port
	ports, err := a.allocate(t.Context(), 2)
	if !errors.Is(err, errFixedPortsExhausted) || ports != nil || a.next != lastFixedPort+1 {
		t.Fatalf("exhausted batch = %v, %v, cursor %d; want no ports, exhaustion and cursor %d", ports, err, a.next, lastFixedPort+1)
	}
	// The failed batch consumed this available candidate even though its probe closed.
	ln := listenTestFixedPort(t, port)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	ports, err = a.allocate(t.Context(), 1)
	if !errors.Is(err, errFixedPortsExhausted) || ports != nil || a.next != lastFixedPort+1 {
		t.Fatalf("allocation after exhaustion = %v, %v, cursor %d; want no ports, exhaustion and no cursor wrap", ports, err, a.next)
	}
	allAutomatic := testFixedPortAllocator(t, "1 65535\n")
	ports, err = allAutomatic.allocate(t.Context(), 1)
	if !errors.Is(err, errFixedPortsExhausted) || ports != nil {
		t.Fatalf("fully excluded port space = %v, %v; want no ports and exhaustion", ports, err)
	}
}

// A window bounds an allocator: it allocates the window's free ports from its first and is then
// exhausted, and a window outside firstFixedPort..lastFixedPort, or reversed, is refused before
// any port is probed. It fails when an allocator hands out a port past its window, which would let
// two runs beside each other take the same port.
func TestFixedPortsStayInTheirWindow(t *testing.T) {
	// Not parallel: independent allocator fixtures probe the same fixed loopback port space.
	scout, err := newFixedPortAllocator(kernelAutomaticPortRange, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	port := allocateTestFixedPorts(t, scout, 1)[0]
	a, err := newFixedPortAllocator(kernelAutomaticPortRange, port, port)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocateTestFixedPorts(t, a, 1)[0]; got != port {
		t.Fatalf("first port of window %d-%d = %d", port, port, got)
	}
	ports, err := a.allocate(t.Context(), 1)
	if !errors.Is(err, errFixedPortsExhausted) || ports != nil || a.next != port+1 {
		t.Fatalf("allocation past window %d-%d = %v, %v, cursor %d; want no ports, exhaustion and cursor %d", port, port, ports, err, a.next, port+1)
	}
	for _, window := range [][2]int{
		{firstFixedPort - 1, firstFixedPort}, {lastFixedPort, lastFixedPort + 1}, {port + 1, port},
	} {
		a, err := newFixedPortAllocator(kernelAutomaticPortRange, window[0], window[1])
		if a != nil || !errors.Is(err, errInvalidFixedPortWindow) {
			t.Fatalf("window %d-%d = %v, %v; want no allocator and invalid window", window[0], window[1], a, err)
		}
	}
}

func TestFixedPortsRefuseUnreadableKernelRange(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "missing-range")
	a, err := newFixedPortAllocator(path, firstFixedPort, lastFixedPort)
	var pathErr *os.PathError
	if a != nil || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || pathErr.Path != path {
		t.Fatalf("missing range = %v, %v; want no allocator and the range file's read error", a, err)
	}
}

func TestFixedPortsRefuseMalformedKernelRange(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"", "32768", "32768 60999 extra", "first 60999", "32768 last",
		"0 60999", "-1 60999", "60999 32768", "32768 65536",
		"99999999999999999999999999 65535",
	} {
		t.Run(raw, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "range")
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			a, err := newFixedPortAllocator(path, firstFixedPort, lastFixedPort)
			if a != nil || !errors.Is(err, errInvalidAutomaticPortRange) {
				t.Fatalf("range %q = %v, %v; want no allocator and invalid range", raw, a, err)
			}
		})
	}
}

func TestFixedPortsRefuseAnUninitializedAllocator(t *testing.T) {
	t.Parallel()
	for _, a := range []*fixedPortAllocator{nil, {}} {
		ports, err := a.allocate(t.Context(), 1)
		if ports != nil || !errors.Is(err, errFixedPortsUninitialized) {
			t.Fatalf("uninitialized allocation = %v, %v; want no ports and uninitialized allocator", ports, err)
		}
	}
}

func testFixedPortAllocator(t *testing.T, raw string) *fixedPortAllocator {
	t.Helper()
	path := filepath.Join(t.TempDir(), "range")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := newFixedPortAllocator(path, firstFixedPort, lastFixedPort)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func allocateTestFixedPorts(t *testing.T, a *fixedPortAllocator, n int) []int {
	t.Helper()
	ports, err := a.allocate(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != n {
		t.Fatalf("allocated %d ports, want %d", len(ports), n)
	}
	return ports
}

func listenTestFixedPort(t *testing.T, port int) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("listen on loopback port %d: %v", port, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}
