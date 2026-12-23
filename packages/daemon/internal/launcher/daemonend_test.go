package launcher

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type daemonEnd struct {
	listener net.Listener
	t        *testing.T
	opens    func(shimwire.Frame) bool
	arrivals chan arrival
	mu       sync.Mutex
	done     bool
	pending  map[net.Conn]bool
}

type arrival struct {
	conn      net.Conn
	reader    *bufio.Reader
	frame     shimwire.Frame
	misopened bool
	returned  bool
	err       error
}

const waitingArrivals = 64

func ownToken(name string) string {
	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix)
	return name + "-" + hex.EncodeToString(suffix)
}

func listenForLauncher(t *testing.T, tokens ...string) *daemonEnd {
	t.Helper()
	return listenFor(t, func(frame shimwire.Frame) bool {
		hello, ok := frame.(shimwire.LauncherHello)
		return ok && slices.Contains(tokens, hello.Token)
	})
}

func listenFor(t *testing.T, opens func(shimwire.Frame) bool) *daemonEnd {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	end := &daemonEnd{listener: listener, t: t, opens: opens, arrivals: make(chan arrival, waitingArrivals), pending: map[net.Conn]bool{}}
	t.Cleanup(end.stop)
	go end.accept()
	return end
}

// Addr is the address the code under test dials.
func (end *daemonEnd) Addr() net.Addr { return end.listener.Addr() }

func (end *daemonEnd) accept() {
	for {
		conn, err := end.listener.Accept()
		if err != nil {
			return
		}
		end.mu.Lock()
		if end.done {
			end.mu.Unlock()
			_ = conn.Close()
			continue
		}
		end.pending[conn] = true
		end.mu.Unlock()
		go end.read(conn)
	}
}

func (end *daemonEnd) read(conn net.Conn) {
	reader := bufio.NewReader(conn)
	line, readErr := reader.ReadBytes('\n')
	var frame shimwire.Frame
	ours := false
	if readErr == nil {
		if decoded, err := shimwire.Decode(line); err == nil {
			frame, ours = decoded, end.opens(decoded)
		}
	}
	end.mu.Lock()
	defer end.mu.Unlock()
	delete(end.pending, conn)
	switch {
	case end.done:
		_ = conn.Close()
	case ours:
		end.deliver(arrival{conn: conn, reader: reader, frame: frame})
	default:
		_ = conn.Close()
		switch frame.(type) {
		case nil, shimwire.Raw, shimwire.Hello, shimwire.Hello2, shimwire.LauncherHello:
			end.t.Logf("the daemon end closed a connection from %s that opened with no opening of the code under test (%.200q, %v)",
				conn.RemoteAddr(), line, readErr)
		default:
			end.t.Errorf("a connection from %s opened with a %T, a modelled frame that no launcher or shim sends first (%.200q)", conn.RemoteAddr(), frame, line)
			end.deliver(arrival{frame: frame, misopened: true})
		}
	}
}

func (end *daemonEnd) codeReturned(err error) {
	end.mu.Lock()
	defer end.mu.Unlock()
	if !end.done {
		end.deliver(arrival{returned: true, err: err})
	}
}

func (end *daemonEnd) deliver(a arrival) {
	select {
	case end.arrivals <- a:
	default:
		if a.conn != nil {
			_ = a.conn.Close()
		}
		end.t.Errorf("the code under test opened more than %d connections that no case took", waitingArrivals)
	}
}

func (end *daemonEnd) stop() {
	_ = end.listener.Close()
	end.mu.Lock()
	defer end.mu.Unlock()
	end.done = true
	for conn := range end.pending {
		_ = conn.Close()
		end.t.Logf("the daemon end closed a connection from %s that sent nothing by the end of the case", conn.RemoteAddr())
	}
	for {
		select {
		case untaken := <-end.arrivals:
			if untaken.conn != nil {
				_ = untaken.conn.Close()
			}
		default:
			return
		}
	}
}

func (end *daemonEnd) next(t *testing.T, what string) arrival {
	t.Helper()
	got := testwait.Receive(t, "a connection to "+end.Addr().String()+" that opens with "+what, end.arrivals)
	switch {
	case got.returned:
		t.Fatalf("the code under test returned (%v) before it opened the connection this case waits for", got.err)
	case got.misopened:
		t.Fatalf("the code under test opened a connection with a %T, a modelled frame that is no opening, while this case waited for a connection that opens with %s",
			got.frame, what)
	}
	t.Cleanup(func() { _ = got.conn.Close() })
	return got
}

func acceptRole(t *testing.T, end *daemonEnd) *roleConn {
	t.Helper()
	got := end.next(t, "the hello of the launcher under test")
	hello := got.frame.(shimwire.LauncherHello)
	if hello.Role == "" || hello.LauncherID == "" {
		t.Fatalf("hello = %#v", hello)
	}
	return &roleConn{t: t, conn: got.conn, reader: got.reader, writer: shimwire.NewWriter(got.conn), hello: hello}
}
