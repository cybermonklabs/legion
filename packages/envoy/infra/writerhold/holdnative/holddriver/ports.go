//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	kernelAutomaticPortRange = "/proc/sys/net/ipv4/ip_local_port_range"
	firstFixedPort           = 1024
	lastFixedPort            = 65535
)

var (
	errInvalidAutomaticPortRange = errors.New("invalid kernel automatic TCP port range")
	errInvalidFixedPortWindow    = errors.New("invalid fixed loopback TCP port window")
	errFixedPortsExhausted       = errors.New("fixed loopback TCP port space exhausted")
	errFixedPortsUninitialized   = errors.New("fixed NATS port allocator is not initialized")
)

// fixedPortAllocator belongs to one TestRuntimeExclusion run, shared by every case and attempt.
// Fixed ports stay inside the run's window and outside the kernel's automatic range, including
// while NATS restarts. A probe does not reserve a port against another program that explicitly
// binds it, so runs beside each other take windows apart.
// The cursor consumes every candidate it probes, even an occupied port or a failed batch.
type fixedPortAllocator struct {
	mu             sync.Mutex
	next           int
	last           int
	automaticFirst int
	automaticLast  int
}

// rangePath is the kernel range file in the runtime test. Tests can supply a private file.
// first and last bound the window of ports it allocates, within firstFixedPort..lastFixedPort.
func newFixedPortAllocator(rangePath string, first, last int) (*fixedPortAllocator, error) {
	if first < firstFixedPort || last > lastFixedPort || first > last {
		return nil, fmt.Errorf("%w %d-%d: require %d <= first <= last <= %d", errInvalidFixedPortWindow, first, last, firstFixedPort, lastFixedPort)
	}
	raw, err := os.ReadFile(rangePath)
	if err != nil {
		return nil, fmt.Errorf("read kernel automatic TCP port range %q: %w", rangePath, err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 {
		return nil, fmt.Errorf("%w in %q: want two port numbers", errInvalidAutomaticPortRange, rangePath)
	}
	automaticFirst, firstErr := strconv.Atoi(fields[0])
	automaticLast, lastErr := strconv.Atoi(fields[1])
	if firstErr != nil || lastErr != nil || automaticFirst < 1 || automaticLast > lastFixedPort || automaticFirst > automaticLast {
		return nil, fmt.Errorf("%w in %q: require 1 <= first <= last <= %d", errInvalidAutomaticPortRange, rangePath, lastFixedPort)
	}
	return &fixedPortAllocator{next: first, last: last, automaticFirst: automaticFirst, automaticLast: automaticLast}, nil
}

func (a *fixedPortAllocator) allocate(ctx context.Context, n int) ([]int, error) {
	if a == nil {
		return nil, errFixedPortsUninitialized
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.next < firstFixedPort {
		return nil, errFixedPortsUninitialized
	}
	ports := make([]int, 0, n)
	for len(ports) < n {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("allocate fixed NATS ports: %w", err)
		}
		if a.next > a.last {
			return nil, errFixedPortsExhausted
		}
		port := a.next
		a.next++
		if port >= a.automaticFirst && port <= a.automaticLast {
			a.next = a.automaticLast + 1
			continue
		}
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		ln, err := net.Listen("tcp4", addr)
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("probe fixed NATS port %s: %w", addr, err)
		}
		if err := ln.Close(); err != nil {
			return nil, fmt.Errorf("close fixed NATS port probe %s: %w", addr, err)
		}
		ports = append(ports, port)
	}
	return ports, nil
}
