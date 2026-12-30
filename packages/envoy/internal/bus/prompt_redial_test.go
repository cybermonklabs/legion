package bus

import (
	"io"
	"log/slog"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPromptRedialWaitsDoubleFromAQuarterSecondToTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		pass     int
		low, top time.Duration
	}{
		{1, 0, 50 * time.Millisecond},
		{2, 125 * time.Millisecond, 250 * time.Millisecond},
		{3, 250 * time.Millisecond, 500 * time.Millisecond},
		{4, 500 * time.Millisecond, time.Second},
		{5, time.Second, 2 * time.Second},
		{6, time.Second, 2 * time.Second},
		{7, time.Second, 2 * time.Second},
		{64, time.Second, 2 * time.Second},
		{math.MaxInt, time.Second, 2 * time.Second},
	} {
		var width int64
		lowest := promptRedialWait(row.pass, func(n int64) int64 { width = n; return 0 })
		highest := promptRedialWait(row.pass, func(n int64) int64 { return n - 1 })
		if lowest != row.low || highest != row.top-1 || time.Duration(width) != row.top-row.low {
			t.Errorf("pass %d waits [%s, %s] drawn over %s, want [%s, %s) drawn over %s",
				row.pass, lowest, highest, time.Duration(width), row.low, row.top, row.top-row.low)
		}
	}
}

func TestPromptReconnectSetsTheConnectionsRedialWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		prompt bool
	}{{"prompt", true}, {"default", false}} {
		t.Run(row.name, func(t *testing.T) {
			opts := appliedRedialSettings(t, connectOpts{promptReconnect: row.prompt}, row.prompt)
			if !row.prompt {
				return
			}
			for pass := 1; pass <= 12; pass++ {
				requireDrawnRedialWait(t, pass, opts.CustomReconnectDelayCB(pass))
			}
		})
	}

	const replacement = 7 * time.Hour
	var calls, drawnPass int
	var drawnWait time.Duration
	take := func(pass int, wait time.Duration) time.Duration {
		calls++
		drawnPass, drawnWait = pass, wait
		return replacement
	}
	for _, row := range []struct {
		name    string
		dial    []DialOption
		prompt  bool
		replace bool
	}{
		{"replace the wait", []DialOption{WithPromptReconnect(), WithRedialWait(take)}, true, true},
		{"replace the wait with the options reversed", []DialOption{WithRedialWait(take), WithPromptReconnect()}, true, true},
		{"keep the drawn wait", []DialOption{WithPromptReconnect(), WithRedialWait(nil)}, true, false},
		{"ignore the option without prompt reconnect", []DialOption{WithRedialWait(take)}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := appliedRedialSettings(t, parseConnectOptions(row.dial), row.prompt)
			if !row.prompt {
				return
			}
			for pass := 1; pass <= 12; pass++ {
				before := calls
				wait := opts.CustomReconnectDelayCB(pass)
				if row.replace {
					if wait != replacement || calls != before+1 || drawnPass != pass {
						t.Fatalf("pass %d: wait %s, take called %d times with last pass %d; want %s and one call for this pass",
							pass, wait, calls-before, drawnPass, replacement)
					}
					wait = drawnWait
				}
				requireDrawnRedialWait(t, pass, wait)
			}
		})
	}
}

func appliedRedialSettings(t *testing.T, settings connectOpts, prompt bool) nats.Options {
	t.Helper()
	const name = "prompt-redial-test"
	opts := options(newCallbackLines(slog.Default(), name), name, []string{"nats://127.0.0.1:4222"}, connectCallbacks{}, nil)
	if err := settings.connectionSettings(nats.Name(name))(&opts); err != nil {
		t.Fatalf("apply the settings: %v", err)
	}
	if !prompt {
		if opts.CustomReconnectDelayCB != nil || opts.ReconnectWait != time.Second {
			t.Fatalf("a connection without WithPromptReconnect waits %s with a custom delay set %t, want 1s and none",
				opts.ReconnectWait, opts.CustomReconnectDelayCB != nil)
		}
	} else if opts.CustomReconnectDelayCB == nil {
		t.Fatal("WithPromptReconnect set no redial waits")
	}
	return opts
}

func requireDrawnRedialWait(t *testing.T, pass int, wait time.Duration) {
	t.Helper()
	low := promptRedialWait(pass, func(int64) int64 { return 0 })
	top := promptRedialWait(pass, func(n int64) int64 { return n - 1 })
	if wait < low || wait > top {
		t.Errorf("pass %d drew %s, outside [%s, %s]", pass, wait, low, top)
	}
}

// hubDoor relays each connection to a hub while it is open. While it is shut, it hangs up on each try
// and reports when the try came.
type hubDoor struct {
	hub   string
	tries chan time.Time

	mu      sync.Mutex
	shut    bool
	through []net.Conn
}

func startHubDoor(t *testing.T, hub string) (door *hubDoor, url string) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the hub's door: %v", err)
	}
	door = &hubDoor{hub: strings.TrimPrefix(hub, "nats://"), tries: make(chan time.Time, 64)}
	t.Cleanup(func() {
		_ = listener.Close()
		door.set(true)
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			door.take(client)
		}
	}()
	return door, "nats://" + listener.Addr().String()
}

func (d *hubDoor) take(client net.Conn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.shut {
		d.tries <- time.Now()
		_ = client.Close()
		return
	}
	hub, err := net.Dial("tcp", d.hub)
	if err != nil {
		_ = client.Close()
		return
	}
	d.through = append(d.through, client, hub)
	go func() { _, _ = io.Copy(hub, client) }()
	go func() { _, _ = io.Copy(client, hub) }()
}

func (d *hubDoor) set(shut bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shut = shut
	if shut {
		for _, conn := range d.through {
			_ = conn.Close()
		}
		d.through = nil
	}
}

func TestALaterTryAfterAPromptOneWaitsAsNATSDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		servers []string
		top     time.Duration
	}{
		{"without TLS", []string{"nats://127.0.0.1:4222"}, nats.DefaultReconnectJitter},
		{"with a tls server", []string{"nats://127.0.0.1:4222", "tls://127.0.0.1:4223"}, nats.DefaultReconnectJitterTLS},
		{"with a wss server", []string{"wss://127.0.0.1:4222"}, nats.DefaultReconnectJitterTLS},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := options(newCallbackLines(slog.Default(), row.name), row.name, row.servers, connectCallbacks{}, nil)
			if err := parseConnectOptions([]DialOption{WithPromptFirstReconnect()}).connectionSettings(nats.Name(row.name))(&opts); err != nil {
				t.Fatalf("apply the settings: %v", err)
			}
			var longest time.Duration
			for pass := 2; pass <= 200; pass++ {
				wait := opts.CustomReconnectDelayCB(pass)
				if wait < time.Second || wait >= time.Second+row.top {
					t.Fatalf("pass %d waits %s, want from 1s to %s", pass, wait, time.Second+row.top)
				}
				longest = max(longest, wait)
			}
			if longest <= time.Second+row.top/2 {
				t.Fatalf("the longest of 199 waits is %s, want them drawn up to %s", longest, time.Second+row.top)
			}
		})
	}
}

func TestOnlyTheFirstTryAfterALostConnectionIsPrompt(t *testing.T) {
	t.Parallel()
	_, hub := testnats.Start(t)
	door, url := startHubDoor(t, hub)
	conn, err := Dial("prompt-first-test", []string{url}, func(string) (string, bool) { return "", false }, WithPromptFirstReconnect())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)

	lost := time.Now()
	door.set(true)
	last := testwait.Receive(t, "the first try", door.tries)
	if wait := last.Sub(lost); wait >= time.Second {
		t.Fatalf("the first try came %s after the loss, want it before the second that a later try waits", wait)
	}
	for try := 2; try <= 4; try++ {
		at := testwait.Receive(t, "a later try", door.tries)
		if wait := at.Sub(last); wait < time.Second {
			t.Fatalf("try %d came %s after the one before it while the hub was gone, want at least 1s", try, wait)
		}
		last = at
	}
	door.set(false)
	testwait.Eventually(t, "the client to come back with the hub", conn.IsConnected)
}
