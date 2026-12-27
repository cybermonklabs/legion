//go:build storeaudit

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/siterecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const drainCutSubject = "$JS.API.STREAM.INFO.DRAIN_CUT"

func sendUnansweredRequest(t *testing.T, conn *nats.Conn) {
	t.Helper()
	defer siterecord.Enter("drain-cut-request")()
	sent := siterecord.Raw(testwait.Context(t), conn, drainCutSubject)
	func() {
		defer siterecord.NativePublication(conn, drainCutSubject, "PublishRequest")()
		if err := conn.PublishRequest(drainCutSubject, conn.NewInbox(), nil); err != nil {
			t.Fatalf("publish the request: %v", err)
		}
	}()
	sent.Published()
}

func requestEnd(t *testing.T, sites string) string {
	t.Helper()
	return testwait.Until(t, "the recorder to end the request", func() (string, bool) {
		data, err := os.ReadFile(sites)
		if err != nil {
			t.Fatalf("read the recorder's file: %v", err)
		}
		var id uint64
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var event struct {
				ID      uint64 `json:"id"`
				Event   string `json:"event"`
				Subject string `json:"subject"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatalf("decode the recorder's line %q: %v", line, err)
			}
			if event.Subject == drainCutSubject {
				id = event.ID
			} else if id != 0 && event.ID == id && event.Event != "evidence" {
				return event.Event, true
			}
		}
		return "", false
	})
}

// TestADrainConfirmsTheRequestItsCloseCutsOff: a request that waits for its reply when a drain
// closes the connection is confirmed by the drain's fence, whether the deliveries end in their share
// of the drain's time or outlast it. It fails where an exit of Drain closes the connection unfenced.
func TestADrainConfirmsTheRequestItsCloseCutsOff(t *testing.T) {
	for _, row := range []struct {
		name  string
		holds bool
		want  error
	}{
		{"the deliveries end", false, nil},
		{"a delivery outlasts its share", true, context.DeadlineExceeded},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, err := Connect([]string{testnats.URL(t)})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			timeout := 10 * time.Second
			if row.holds {
				timeout = 200 * time.Millisecond
				started, held := make(chan struct{}), make(chan struct{})
				t.Cleanup(func() { close(held) })
				if _, err := client.SubscribeCore("drain.cut", func(*nats.Msg) {
					close(started)
					<-held
				}); err != nil {
					t.Fatalf("subscribe: %v", err)
				}
				if err := client.Conn.Publish("drain.cut", nil); err != nil {
					t.Fatalf("publish: %v", err)
				}
				testwait.Receive(t, "the delivery to reach its handler", started)
			}
			sites := filepath.Join(t.TempDir(), "sites.jsonl")
			t.Setenv("ENVOY_STOREAUDIT_SITES", sites)
			sendUnansweredRequest(t, client.Conn)
			if err := client.Drain(timeout); !errors.Is(err, row.want) {
				t.Fatalf("Drain returned %v, want %v", err, row.want)
			}
			if got := requestEnd(t, sites); got != "confirmed" {
				t.Fatalf("the request the drain's close cut off ended %s, want confirmed", got)
			}
		})
	}
}

// TestADrainOfALostConnectionWaitsForNoFence: no PONG can come on a connection that is down, so a
// drain that finds it reconnecting returns at once and leaves its open request to the close, which
// drops it. It fails where the fence waits its whole time for the PONG.
func TestADrainOfALostConnectionWaitsForNoFence(t *testing.T) {
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	sites := filepath.Join(t.TempDir(), "sites.jsonl")
	t.Setenv("ENVOY_STOREAUDIT_SITES", sites)
	sendUnansweredRequest(t, client.Conn)
	proxy.Cut()
	testwait.Until(t, "the client to start reconnecting", func() (bool, bool) {
		reconnecting := client.Conn.IsReconnecting()
		return reconnecting, reconnecting
	})
	began := time.Now()
	if err := client.Drain(10 * time.Second); !errors.Is(err, nats.ErrConnectionReconnecting) {
		t.Fatalf("Drain returned %v, want %v", err, nats.ErrConnectionReconnecting)
	}
	if took := time.Since(began); took >= connectTimeout {
		t.Fatalf("Drain returned after %s, the fence's whole time, want at once", took)
	}
	if got := requestEnd(t, sites); got != "dropped" {
		t.Fatalf("the request on the lost connection ended %s, want dropped", got)
	}
}

func snapshotDialer(t *testing.T) (*severableDialer, func() siterecord.Source) {
	t.Helper()
	dialer := newSeverableDialer(func(context.Context, string, string) (net.Conn, error) {
		socket, peer := net.Pipe()
		t.Cleanup(func() { _ = peer.Close() })
		return socket, nil
	})
	t.Cleanup(dialer.sever)
	return dialer, recorderTransport(&nats.Conn{Opts: nats.Options{CustomDialer: dialer}}).Snapshot
}

func dialSnapshotSocket(t *testing.T, dialer *severableDialer) *severableConn {
	t.Helper()
	conn, err := dialer.Dial("tcp", "hub")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return conn.(*severableConn)
}

func waitsForMutexIn(id uint64, function string) bool {
	trace, _ := goroutinetest.Trace(id)
	return strings.Contains(trace, "[sync.Mutex.Lock") && strings.Contains(trace, function)
}

func TestASnapshotReadsTheNewestSocketTogetherWithItsClose(t *testing.T) {
	t.Parallel()
	dialer, snapshot := snapshotDialer(t)
	replaced := dialSnapshotSocket(t, dialer)
	replaced.mu.Lock()
	release := sync.OnceFunc(replaced.mu.Unlock)
	defer release()
	ids := make(chan uint64, 1)
	snapshots := make(chan siterecord.Source, 1)
	go func() {
		ids <- goroutinetest.ID()
		snapshots <- snapshot()
	}()
	reading := testwait.Receive(t, "the snapshot to start", ids)
	testwait.Until(t, "the snapshot to wait for the first socket's state", func() (bool, bool) {
		waiting := waitsForMutexIn(reading, "recorderTransport.")
		return waiting, waiting
	})
	installed := make(chan net.Conn, 1)
	go func() {
		ids <- goroutinetest.ID()
		conn, err := dialer.Dial("tcp", "hub")
		if err != nil {
			t.Errorf("dial the replacement: %v", err)
		}
		installed <- conn
	}()
	dialing := testwait.Receive(t, "the replacement's dial to start", ids)
	var newest net.Conn
	testwait.Until(t, "the replacement's dial to end, or to wait for the snapshot", func() (bool, bool) {
		select {
		case newest = <-installed:
			return true, true
		default:
			return false, waitsForMutexIn(dialing, "(*severableDialer).Dial(")
		}
	})
	replaced.closed = true
	release()
	if got := testwait.Receive(t, "the snapshot", snapshots); newest != nil && got.Closed {
		t.Fatal("the snapshot read the replaced socket's close after its replacement was dialed")
	}
	if newest == nil {
		newest = testwait.Receive(t, "the replacement's dial", installed)
	}
	if got := snapshot(); got.Socket != newest || got.Closed {
		t.Fatalf("the snapshot is %+v, want the open replacement", got)
	}
}

func TestASnapshotReportsOnlyTheNewestSocketsClose(t *testing.T) {
	t.Parallel()
	dialer, snapshot := snapshotDialer(t)
	want := func(after string, newest *severableConn, closed bool) {
		t.Helper()
		if got := snapshot(); got.Socket != newest || got.Closed != closed {
			t.Fatalf("after %s the snapshot is %+v, want its newest socket with closed %t", after, got, closed)
		}
	}
	first := dialSnapshotSocket(t, dialer)
	want("the first dial", first, false)
	_ = first.Close()
	want("the first socket's close", first, true)
	second := dialSnapshotSocket(t, dialer)
	want("the replacement's dial", second, false)
	_ = second.Close()
	want("the replacement's close", second, true)
	third := dialSnapshotSocket(t, dialer)
	want("the third dial", third, false)
	dialer.sever()
	want("the sever", third, true)
}
