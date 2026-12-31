//go:build unix

package main

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

type scratchDialer struct {
	pauses map[int]time.Duration
	note   func(string, ...any)
}

type scratchConn struct {
	net.Conn
	d      scratchDialer
	writes int
}

func (d scratchDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &scratchConn{Conn: conn, d: d}, nil
}

func (c *scratchConn) Write(p []byte) (int, error) {
	c.writes++
	testwait.Pause(c.d.pauses[c.writes])
	n, err := c.Conn.Write(p)
	c.d.note("%s   write %d of %d bytes: %v", clockOf(time.Now()), c.writes, len(p), err)
	return n, err
}

func scratchSays(hub *testnats.HubProcess, err error) []string {
	var op *net.OpError
	if !errors.As(err, &op) || op.Source == nil {
		return nil
	}
	var said []string
	for line := range strings.Lines(hub.Log()) {
		if strings.Contains(line, " "+op.Source.String()+" - ") {
			said = append(said, strings.TrimSpace(line))
		}
	}
	return said
}

func TestScratchSlowClient(t *testing.T) {
	s := newCutStand(t)
	hub := s.hubs[1]
	timedOut := testnats.CalloutAuthTimeout*time.Second + time.Second
	each := map[int]time.Duration{}
	for write := 2; write < 9; write++ {
		each[write] = 200 * time.Millisecond
	}
	for _, c := range []struct {
		name, url string
		pauses    map[int]time.Duration
	}{
		{"tcp/at-once", hub.URL(), nil},
		{"tcp/slow", hub.URL(), each},
		{"websocket/at-once", hub.WebSocketURL(), nil},
		{"websocket/slow", hub.WebSocketURL(), each},
		{"websocket/login-times-out", hub.WebSocketURL(), map[int]time.Duration{3: timedOut, 4: 200 * time.Millisecond, 5: 200 * time.Millisecond}},
	} {
		for round := range 3 {
			t.Logf("SCRATCH %s %d", c.name, round)
			_, err := nats.Connect(c.url, nats.UserInfo(natscred.ServiceUser, "no-token"), nats.NoReconnect(), nats.Timeout(30*time.Second), nats.SetCustomDialer(scratchDialer{c.pauses, t.Logf}))
			testwait.Pause(300 * time.Millisecond)
			t.Logf("SCRATCH %s %d ended with %v; refusal %t, reset %t, broken pipe %t", c.name, round, err, errors.Is(err, nats.ErrAuthorization), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE))
			for _, line := range scratchSays(hub, err) {
				t.Logf("SCRATCH %s %d hub: %s", c.name, round, line)
			}
		}
	}
}

func TestScratchNatural(t *testing.T) {
	s := newCutStand(t)
	var mu sync.Mutex
	counts := map[string]int{}
	examples := map[string]string{}
	var all sync.WaitGroup
	until := time.Now().Add(60 * time.Second)
	for i := range 48 {
		all.Go(func() {
			hub := s.hubs[i%3]
			kind, url := "tcp", hub.URL()
			if i%4 != 0 {
				kind, url = "websocket", hub.WebSocketURL()
			}
			for time.Now().Before(until) {
				_, err := serviceAt(url, "no-token")
				what := kind + " refusal"
				if !errors.Is(err, nats.ErrAuthorization) {
					testwait.Pause(200 * time.Millisecond)
					said := scratchSays(hub, err)
					refused := slices.ContainsFunc(said, func(line string) bool { return strings.Contains(line, " - authentication error") })
					what = fmt.Sprintf("%s reset=%t pipe=%t hub-says-refused=%t", kind, errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), refused)
					mu.Lock()
					examples[what] = fmt.Sprintf("%v | %s", err, strings.Join(said, " | "))
					mu.Unlock()
				}
				mu.Lock()
				counts[what]++
				mu.Unlock()
			}
		})
	}
	all.Wait()
	for what, count := range counts {
		t.Logf("SCRATCH natural %d %s: %s", count, what, examples[what])
	}
}
