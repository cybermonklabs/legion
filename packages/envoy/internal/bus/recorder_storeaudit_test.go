//go:build storeaudit

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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
