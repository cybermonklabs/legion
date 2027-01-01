package main_test

import (
	"bytes"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var routeName = regexp.MustCompile(`"server_name":"(n[0-9])"`)

// namedRelay listens on ip and passes each connection on to address once pass(name of the dialling server) returns.
type namedRelay struct {
	listener net.Listener
	address  string
	pass     func(name string)
	mu       sync.Mutex
	away     bool
	open     []net.Conn
}

func startNamedRelay(t *testing.T, ip, address string, pass func(string)) *namedRelay {
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	r := &namedRelay{listener: listener, address: address, pass: pass}
	t.Cleanup(func() { r.takeAway() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go r.serve(conn)
		}
	}()
	return r
}

func (r *namedRelay) keep(conn net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.away {
		_ = conn.Close()
		return false
	}
	r.open = append(r.open, conn)
	return true
}

func (r *namedRelay) takeAway() {
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.away = true
	for _, conn := range r.open {
		_ = conn.Close()
	}
}

func (r *namedRelay) serve(client net.Conn) {
	defer client.Close()
	upstream, err := net.Dial("tcp", r.address)
	if err != nil || !r.keep(client) || !r.keep(upstream) {
		return
	}
	defer upstream.Close()
	go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
	var said bytes.Buffer
	chunk := make([]byte, 64<<10)
	for routeName.FindSubmatch(said.Bytes()) == nil {
		n, err := client.Read(chunk)
		if err != nil {
			return
		}
		said.Write(chunk[:n])
	}
	r.pass(string(routeName.FindSubmatch(said.Bytes())[1]))
	if _, err := upstream.Write(said.Bytes()); err != nil {
		return
	}
	_, _ = io.Copy(upstream, client)
}

func TestScratchNoRouteGoesPastTheRelay(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	firstToThird, firstToSecond := make(chan struct{}), make(chan struct{})
	var once2, once3 sync.Once
	var third *namedRelay
	hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(server, address string) string {
		host, _, _ := net.SplitHostPort(address)
		switch server {
		case "n2":
			return startNamedRelay(t, host, address, func(name string) {
				if name == "n1" {
					<-firstToThird
					time.Sleep(500 * time.Millisecond)
					once2.Do(func() { close(firstToSecond) })
				}
			}).listener.Addr().String()
		case "n3":
			third = startNamedRelay(t, "127.0.0.1", address, func(name string) {
				switch name {
				case "n1":
					once3.Do(func() { close(firstToThird) })
				case "n2":
					<-firstToSecond
					time.Sleep(1500 * time.Millisecond)
				}
			})
			return third.listener.Addr().String()
		}
		return address
	})
	before := hubs[2].RoutedTo(t)
	third.takeAway()
	time.Sleep(3 * time.Second)
	left := hubs[2].RoutedTo(t)
	for _, line := range strings.Split(hubs[2].Log(), "\n") {
		if strings.Contains(line, "Trying to connect to route") {
			t.Log(line)
		}
	}
	t.Logf("n3 had routes to %v, and 3 s after its relay went to %v", before, left)
	if len(left) != 0 {
		t.Fatalf("n3 still has a route to %v past its relay", left)
	}
}
