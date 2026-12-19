package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The run starts its Apalache server with --port=0, so the kernel picks the server's port as the
// server binds it, and the run learns the port from the server's own process: never from a probe
// of a port, which another process may hold, and never from the server's banner, which names the
// 0 it was given (RpcServer.welcome at Apalache 0.62.4). A port is the server's only where the
// process's own descriptors (/proc/<pid>/fd) hold a socket that the TCP tables of its network
// namespace (/proc/<pid>/net/tcp and tcp6) list in state LISTEN on that port. The tables list every
// socket of the namespace, so a row is no evidence without the descriptor. The launcher execs java
// (apalache-mc), so the process the run started is the JVM that binds. Off Linux /proc holds none of
// these files, so every look fails and the start ends at its bound with that failure: the pinned
// tools install on Linux alone.

// Readiness is what one look at the run's Apalache server showed. Its zero value is Unknown, so a
// look that decided nothing never reads as readiness.
type Readiness int

const (
	// Unknown: a read of the server's descriptors or tables failed, so whether it owns a port is
	// unknown.
	Unknown Readiness = iota
	// Unowned: the reads succeeded, and the server owns no LISTEN socket, owns LISTEN sockets on
	// more than one port, or owns none on the port its start saw.
	Unowned
	// Refused: the server owns LISTEN sockets on exactly one port, and a dial there failed.
	Refused
	// Ready: the server owns LISTEN sockets on exactly one port, and a dial there connected.
	Ready
	// Exited: the server's process has exited.
	Exited
	// Ended: the look's context ended before it decided.
	Ended
)

// Observation is one look at the server: what it showed, the port it owns where it is Ready, and,
// where it is Unknown, Unowned or Refused, what the look saw, which a diagnostic names.
type Observation struct {
	State  Readiness
	Port   int
	Detail string
}

// procReader reads one process's descriptors and its network namespace's TCP tables.
type procReader interface {
	// links is the target of each of the process's descriptor links.
	links(pid int) ([]string, error)
	// table is the bytes of the process's TCP table name, "tcp" or "tcp6".
	table(pid int, name string) ([]byte, error)
}

// procfs reads a process under the /proc root it names.
type procfs string

// links reads each descriptor link of /proc/<pid>/fd with os.Readlink.
func (root procfs) links(pid int) ([]string, error) {
	return root.linksWith(pid, os.Readlink)
}

// linksWith is the target of each descriptor link of /proc/<pid>/fd, each read with readlink. The
// process may close a descriptor between the read of the directory and the read of its link, and
// that read then fails with ENOENT. A closed descriptor holds no socket, so it is skipped. Every
// other failed read of a link is an error, and so is a failed open or read of the directory, as
// for a process that has gone.
func (root procfs) linksWith(pid int, readlink func(name string) (string, error)) ([]string, error) {
	dir := filepath.Join(string(root), strconv.Itoa(pid), "fd")
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(entries))
	for _, entry := range entries {
		target, err := readlink(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func (root procfs) table(pid int, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(root), strconv.Itoa(pid), "net", name))
}

// listening is the distinct ports, ascending, of the LISTEN sockets pid owns, and the count of the
// sockets its descriptors hold. A socket counts once whichever table lists it, so an IPv4 and an
// IPv6 socket on one port give one port. A descriptor that closes while its links are read is
// skipped, as it holds no socket by then. A failed read of the descriptor directory, of another
// descriptor's link or of either table is an error, never an empty answer.
func listening(r procReader, pid int) ([]int, int, error) {
	targets, err := r.links(pid)
	if err != nil {
		return nil, 0, err
	}
	owned := map[string]bool{}
	for _, target := range targets {
		if inode, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(inode, "]") {
			owned[strings.TrimSuffix(inode, "]")] = true
		}
	}
	ports := map[int]bool{}
	for _, name := range []string{"tcp", "tcp6"} {
		data, err := r.table(pid, name)
		if err == nil {
			err = listenRows(data, owned, ports)
		}
		if err != nil {
			return nil, len(owned), fmt.Errorf("pid %d's %s table: %w", pid, name, err)
		}
	}
	return slices.Sorted(maps.Keys(ports)), len(owned), nil
}

// listenRows adds to ports the port of each row of a TCP table in state LISTEN (0A) whose inode is
// in owned. It reads a row's port, state and inode alone: the address bytes are in the host's byte
// order, the port's hex digits are not. A table with no header, and a row it cannot read, are
// errors, so a short read is never taken for a table without the server's socket.
func listenRows(data []byte, owned map[string]bool, ports map[int]bool) error {
	header := false
	for line := range strings.Lines(string(data)) {
		// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid timeout inode
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
			continue
		case fields[0] == "sl":
			header = true
			continue
		case len(fields) < 10:
			return fmt.Errorf("row %q has %d fields, want at least 10", strings.TrimSpace(line), len(fields))
		}
		at := strings.LastIndexByte(fields[1], ':')
		port, err := strconv.ParseUint(fields[1][at+1:], 16, 16)
		if at < 0 || err != nil {
			return fmt.Errorf("row %q has no port in its local address %q", strings.TrimSpace(line), fields[1])
		}
		if fields[3] == "0A" && owned[fields[9]] {
			ports[int(port)] = true
		}
	}
	if !header {
		return fmt.Errorf("no header line in %d bytes", len(data))
	}
	return nil
}

// startupCadence is how often a start looks at its server again, and a failed transpile at a
// server whose sockets a look could not read.
const startupCadence = 50 * time.Millisecond

// child is the server's process as its start sees it; a *checker.Server is one.
type child interface {
	Pid() int
	Done() <-chan struct{}
	Exited() bool
	Exit() string
	Tail() string
	Stop() *time.Duration
}

// apalacheProcess is a started server: its process, the port its command asked for (0, the
// kernel's choice) and the port the process owns, which its start saw.
type apalacheProcess struct {
	child
	requested, port int
	proc            procReader
	dial            func(ctx context.Context, addr string) error
}

func (p *apalacheProcess) Port() int { return p.port }

func (p *apalacheProcess) String() string {
	return fmt.Sprintf("pid %d (started with --port=%d)", p.Pid(), p.requested)
}

// Observe looks once, within ctx, at whether p's process owns LISTEN sockets on exactly one port,
// on p.port once its start has seen that port, and accepts a dial there. It reads that the process
// has not exited before it reads its sockets, after, and again before it reports Ready.
func (p *apalacheProcess) Observe(ctx context.Context) Observation {
	if p.Exited() {
		return Observation{State: Exited}
	}
	if ctx.Err() != nil {
		return Observation{State: Ended}
	}
	ports, sockets, err := listening(p.proc, p.Pid())
	switch {
	case p.Exited():
		return Observation{State: Exited}
	case err != nil:
		return Observation{State: Unknown, Detail: err.Error()}
	case len(ports) == 0 && sockets == 0:
		return Observation{State: Unowned, Detail: "no socket"}
	case len(ports) == 0:
		return Observation{State: Unowned, Detail: fmt.Sprintf("%d sockets, none listening", sockets)}
	case len(ports) > 1:
		return Observation{State: Unowned, Detail: "listening on ports " + joinPorts(ports)}
	case p.port != 0 && ports[0] != p.port:
		return Observation{State: Unowned, Detail: fmt.Sprintf("listening on port %d, not on its port %d", ports[0], p.port)}
	}
	port := ports[0]
	if err := p.dial(ctx, net.JoinHostPort("localhost", strconv.Itoa(port))); err != nil {
		switch {
		case p.Exited():
			return Observation{State: Exited}
		case ctx.Err() != nil:
			return Observation{State: Ended}
		}
		return Observation{State: Refused, Detail: fmt.Sprintf("listening on port %d, where a dial failed: %v", port, err)}
	}
	if p.Exited() {
		return Observation{State: Exited}
	}
	return Observation{State: Ready, Port: port}
}

func joinPorts(ports []int) string {
	parts := make([]string, len(ports))
	for i, port := range ports {
		parts[i] = strconv.Itoa(port)
	}
	return strings.Join(parts, ", ")
}

// awaitPort waits until p's process owns LISTEN sockets on exactly one port and accepts a dial
// there, it exits, or ctx ends, looking again startupCadence after each look. Where ctx ends first
// it stops the process. An error names the process, the port its command asked for, and each
// distinct thing the looks saw, in the order first seen, with how often.
func awaitPort(ctx context.Context, p *apalacheProcess) (Server, error) {
	var seen observations
	var next *time.Timer // Made at the first wait, so a start that decides at its first look makes none.
	defer func() {
		if next != nil {
			next.Stop()
		}
	}()
look:
	for {
		o := p.Observe(ctx)
		switch o.State {
		case Ready:
			p.port = o.Port
			return p, nil
		case Exited:
			break look
		case Unknown, Unowned, Refused:
			seen.add(o.Detail)
		}
		if next == nil {
			next = time.NewTimer(startupCadence)
		} else {
			next.Reset(startupCadence)
		}
		select {
		case <-p.Done():
			break look
		case <-ctx.Done():
			p.Stop()
			return nil, fmt.Errorf("%s did not serve: %w; observed: %s", p, ctx.Err(), &seen)
		case <-next.C:
		}
	}
	return nil, fmt.Errorf("%s exited (%s) before it served; observed: %s; output: %s", p, p.Exit(), &seen, p.Tail())
}

// observations is each distinct thing a start's looks saw, in the order first seen, with how often.
type observations struct {
	order  []string
	counts map[string]int
}

func (o *observations) add(detail string) {
	if o.counts == nil {
		o.counts = map[string]int{}
	}
	if o.counts[detail] == 0 {
		o.order = append(o.order, detail)
	}
	o.counts[detail]++
}

func (o *observations) String() string {
	if len(o.order) == 0 {
		return "nothing"
	}
	parts := make([]string, 0, len(o.order))
	for _, detail := range o.order {
		if n := o.counts[detail]; n > 1 {
			detail = fmt.Sprintf("%s (%d times)", detail, n)
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, "; ")
}

// dialTCP connects to addr within ctx, and within a second, so a wait for a start still sees the
// process exit.
func dialTCP(ctx context.Context, addr string) error {
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	if err == nil {
		conn.Close()
	}
	return err
}
