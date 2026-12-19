package holdnative

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// TCPSocket is an IPv4 TCP socket found in a live child's fd table.
// FD and Inode identify the descriptor checked around the TCP read.
type TCPSocket struct {
	Local, Remote netip.AddrPort
	Inode         uint64
	FD            int
	State         string
}

// TCPReading brackets a socket read with the actual owned generation's identity.
// An error means that even an empty Sockets list supplies no absence evidence.
type TCPReading struct {
	Before, After Identity
	Sockets       []TCPSocket
}

// ReadTCP reads sockets to remote for exactly the generation the caller started.
// It never dials, adopts a PID, or substitutes a newer generation. Like Reach's
// LISTEN check, it reads the PID's own TCP sockets (ownedTCP) and checks parent
// PID and starttime before and after. The verdict must require state 01 for an
// established connection. Other states also forbid an aware-owner match.
func (p *Process) ReadTCP(ctx context.Context, expected Identity, remote netip.AddrPort) (TCPReading, error) {
	var reading TCPReading
	if !remote.IsValid() || !remote.Addr().Is4() || !remote.Addr().IsLoopback() || remote.Port() == 0 {
		return reading, errors.New("TCP ownership needs an IPv4 loopback peer and nonzero port")
	}
	if err := p.run.lock(ctx); err != nil {
		return reading, err
	}
	defer p.run.unlock()
	g := p.current()
	if err := live(g); err != nil {
		return reading, err
	}
	reading.Before = g.id
	if expected != g.id {
		return reading, fmt.Errorf("TCP ownership generation differs from the child the caller started: %s", g.id)
	}
	base := fmt.Sprintf("/proc/%d/", g.id.PID)
	sockets, err := ownedTCP(ctx, base)
	if err != nil {
		return reading, err
	}
	for _, socket := range sockets {
		if socket.Remote == remote {
			reading.Sockets = append(reading.Sockets, socket)
		}
	}
	for _, socket := range reading.Sockets {
		target, err := os.Readlink(base + "fd/" + strconv.Itoa(socket.FD))
		if err != nil || target != fmt.Sprintf("socket:[%d]", socket.Inode) {
			return reading, errors.New("an owned TCP descriptor changed during its read")
		}
	}
	if err := ctx.Err(); err != nil {
		return reading, err
	}
	if err := live(g); err != nil {
		return reading, err
	}
	reading.After = g.id
	return reading, nil
}

// socketDescriptors maps each socket inode in base's fd table to its fd. A concurrently closed
// unrelated descriptor may disappear; every other unreadable fd is an error.
func socketDescriptors(base string) (map[string]string, error) {
	fds, err := os.ReadDir(base + "fd")
	if err != nil {
		return nil, err
	}
	sockets := make(map[string]string)
	for _, fd := range fds {
		target, err := os.Readlink(base + "fd/" + fd.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if inode, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(inode, "]") {
			sockets[strings.TrimSuffix(inode, "]")] = fd.Name()
		}
	}
	return sockets, nil
}

// ownedTCP is each row of the IPv4 TCP table under base (/proc/<pid>/net/tcp) whose socket inode
// is one of that process's own socket fds (socketDescriptors), read before the table: net/tcp is
// the network namespace's table, not the process's. A table with no header, an incomplete row or
// an owned row that does not parse is an error.
func ownedTCP(ctx context.Context, base string) ([]TCPSocket, error) {
	fds, err := socketDescriptors(base)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(base + "net/tcp")
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	scan := bufio.NewScanner(file)
	if !scan.Scan() || !strings.Contains(scan.Text(), "local_address") {
		return nil, errors.New("the child's TCP table has no header")
	}
	var owned []TCPSocket
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fields := strings.Fields(scan.Text())
		if len(fields) < 10 {
			return nil, errors.New("the child's TCP table has an incomplete row")
		}
		fd := fds[fields[9]]
		if fd == "" {
			continue
		}
		local, err := procTCPAddress(fields[1])
		if err != nil {
			return nil, err
		}
		remote, err := procTCPAddress(fields[2])
		if err != nil {
			return nil, err
		}
		inode, err := strconv.ParseUint(fields[9], 10, 64)
		if err != nil || inode == 0 {
			return nil, errors.New("an owned TCP row has no socket inode")
		}
		number, err := strconv.Atoi(fd)
		if err != nil {
			return nil, err
		}
		owned = append(owned, TCPSocket{Local: local, Remote: remote, Inode: inode, FD: number, State: fields[3]})
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	return owned, nil
}

func procTCPAddress(text string) (netip.AddrPort, error) {
	ip, port, ok := strings.Cut(text, ":")
	if !ok || len(ip) != 8 || len(port) != 4 {
		return netip.AddrPort{}, errors.New("the child's TCP table has an invalid IPv4 endpoint")
	}
	address, err := strconv.ParseUint(ip, 16, 32)
	if err != nil {
		return netip.AddrPort{}, err
	}
	number, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}, err
	}
	// /proc writes the IPv4 address as a native-endian u32.
	var bytes [4]byte
	binary.NativeEndian.PutUint32(bytes[:], uint32(address))
	addr := netip.AddrFrom4(bytes)
	return netip.AddrPortFrom(addr, uint16(number)), nil
}
