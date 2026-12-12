package bus

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/sjawhar/envoy/internal/testport"
)

// frozenWriteRelay acknowledges that the selected connection's client-to-server reader has
// stopped, before the target publish begins. Only teardown or the shared give-up releases that
// gate. Other accepted connections, including probes, relay normally.
// Small socket buffers stage backpressure; the exact socket's kernel account below proves it.
type frozenWriteRelay struct {
	listener net.Listener
	url      string
	target   string
	ctx      context.Context
	cancel   context.CancelFunc
	closing  sync.Once
	workers  sync.WaitGroup
	mu       sync.Mutex
	closed   bool
	links    []*frozenWriteLink
}

type frozenWriteLink struct {
	client net.Conn
	server net.Conn
	frozen bool // guarded by the relay's mu
	parked chan struct{}
}

func newFrozenWriteRelay(ctx context.Context, target string) (*frozenWriteRelay, error) {
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		return nil, fmt.Errorf("read the relay's NATS URL %q: %v", target, err)
	}
	config := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var set error
		if err := raw.Control(func(fd uintptr) {
			// Set before listen so accepted sockets inherit the small receive window.
			set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1)
		}); err != nil {
			return err
		}
		return set
	}}
	listener, err := config.Listen(ctx, "tcp4", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	if err != nil {
		return nil, err
	}
	relayed := *server
	relayed.Host = listener.Addr().String() // Keep credentials and every other URL component.
	life, cancel := context.WithCancel(ctx)
	r := &frozenWriteRelay{listener: listener, url: relayed.String(), target: server.Host, ctx: life, cancel: cancel}
	r.workers.Add(1)
	go r.serve()
	return r, nil
}

func (r *frozenWriteRelay) serve() {
	defer r.workers.Done()
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		link := &frozenWriteLink{client: client, parked: make(chan struct{})}
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			_ = client.Close()
			return
		}
		r.links = append(r.links, link)
		r.mu.Unlock()
		r.workers.Add(1)
		go r.relay(link)
	}
}

func (r *frozenWriteRelay) relay(link *frozenWriteLink) {
	defer r.workers.Done()
	defer link.client.Close()
	server, err := (&net.Dialer{}).DialContext(r.ctx, "tcp", r.target)
	if err != nil {
		return
	}
	defer server.Close()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	link.server = server
	r.mu.Unlock()
	var copies sync.WaitGroup
	copies.Add(1)
	go func() {
		defer copies.Done()
		_, _ = io.Copy(link.client, server)
		// Once frozen, even an upstream close cannot release the target's backpressure.
		// Leave the client socket open and its reader gated until teardown or the give-up.
		r.mu.Lock()
		frozen := link.frozen
		if !frozen {
			_ = link.client.Close()
			_ = server.Close()
		}
		r.mu.Unlock()
		if frozen {
			<-r.ctx.Done()
		}
	}()
	r.toServer(link)
	_ = link.client.Close()
	_ = server.Close()
	copies.Wait()
}

func (r *frozenWriteRelay) freeze(local string) (<-chan struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, link := range r.links {
		if link.client.RemoteAddr().String() == local && link.server != nil {
			link.frozen = true
			return link.parked, true
		}
	}
	return nil, false
}

func (r *frozenWriteRelay) toServer(link *frozenWriteLink) {
	reader := bufio.NewReaderSize(link.client, 4<<10)
	for {
		r.mu.Lock()
		frozen := link.frozen
		r.mu.Unlock()
		if frozen {
			close(link.parked)
			<-r.ctx.Done()
			return
		}
		// Forward whole operations, so freezing or closing this reader never strands a
		// shared-server reload behind half a PUB. The gate is checked before the next read.
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		frame := []byte(line)
		fields := strings.Fields(line)
		if len(fields) > 0 && (fields[0] == "PUB" || fields[0] == "HPUB") {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || size < 0 {
				return
			}
			payload := make([]byte, size+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			frame = append(frame, payload...)
		}
		if _, err := link.server.Write(frame); err != nil {
			return
		}
	}
}

func (r *frozenWriteRelay) close() {
	r.closing.Do(func() {
		_ = r.listener.Close()
		r.mu.Lock()
		r.closed = true
		for _, link := range r.links {
			_ = link.client.Close()
			if link.server != nil {
				_ = link.server.Close()
			}
		}
		r.mu.Unlock()
		r.cancel()
		r.workers.Wait()
	})
}

// frozenWriteSocketState is the native kernel's account of exactly the captured TCP tuple, not
// another socket to the relay. This is the certificate used by testnats.stalledForGood: tx_queue
// greater than zero and tr == 04 mean bytes remain to send, none are in flight, and the peer's
// receive window accepts none. With its reader already at the acknowledged gate before the
// target's first byte, no later read or stale window update can make this write complete.
type frozenWriteSocketState struct {
	found     bool
	sendQueue int64
	timer     string
	line      string
}

func frozenWriteSocketAccount(socket *net.TCPConn) (frozenWriteSocketState, error) {
	address := func(addr net.Addr) (string, error) {
		tcp, ok := addr.(*net.TCPAddr)
		if !ok || tcp.IP.To4() == nil {
			return "", fmt.Errorf("%s is not an IPv4 TCP address", addr)
		}
		return fmt.Sprintf("%08X:%04X", binary.NativeEndian.Uint32(tcp.IP.To4()), tcp.Port), nil
	}
	local, err := address(socket.LocalAddr())
	if err != nil {
		return frozenWriteSocketState{}, err
	}
	remote, err := address(socket.RemoteAddr())
	if err != nil {
		return frozenWriteSocketState{}, err
	}
	data, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return frozenWriteSocketState{}, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		// sl local_address rem_address st tx_queue:rx_queue tr:tm->when ...
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[1] != local || fields[2] != remote || fields[3] != "01" {
			continue
		}
		queue, _, _ := strings.Cut(fields[4], ":")
		sendQueue, err := strconv.ParseInt(queue, 16, 64)
		if err != nil {
			return frozenWriteSocketState{}, fmt.Errorf("read socket account %q: %w", line, err)
		}
		timer, _, _ := strings.Cut(fields[5], ":")
		return frozenWriteSocketState{found: true, sendQueue: sendQueue, timer: timer, line: line}, nil
	}
	return frozenWriteSocketState{}, nil
}
