//go:build unix

package testnats

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

type clientSocket struct {
	local           string
	sendQueue       int64
	zeroWindowProbe bool
}

func clientSockets(server *net.TCPAddr) ([]clientSocket, error) {
	ip := server.IP.To4()
	if ip == nil {
		return nil, fmt.Errorf("the address %s is not IPv4, and /proc/net/tcp lists only IPv4 sockets", server)
	}
	remote := fmt.Sprintf("%08X:%04X", binary.NativeEndian.Uint32(ip), server.Port)
	data, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return nil, err
	}
	var sockets []clientSocket
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[2] != remote || fields[3] != "01" {
			continue
		}
		local, err := procAddress(fields[1])
		if err != nil {
			return nil, fmt.Errorf("read /proc/net/tcp's line %q: %w", line, err)
		}
		queue, _, _ := strings.Cut(fields[4], ":")
		sendQueue, err := strconv.ParseInt(queue, 16, 64)
		if err != nil {
			return nil, fmt.Errorf("read /proc/net/tcp's line %q: %w", line, err)
		}
		timer, _, _ := strings.Cut(fields[5], ":")
		sockets = append(sockets, clientSocket{local: local, sendQueue: sendQueue, zeroWindowProbe: timer == "04"})
	}
	return sockets, nil
}

func procAddress(field string) (string, error) {
	host, port, ok := strings.Cut(field, ":")
	if !ok {
		return "", fmt.Errorf("the address %q has no port", field)
	}
	addr, err := strconv.ParseUint(host, 16, 32)
	if err != nil {
		return "", err
	}
	number, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return "", err
	}
	ip := make(net.IP, 4)
	binary.NativeEndian.PutUint32(ip, uint32(addr))
	return net.JoinHostPort(ip.String(), strconv.FormatUint(number, 10)), nil
}
