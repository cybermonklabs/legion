//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTesterAServerOutsideTheSettingIsToldOfOnce(t *testing.T) {
	s := newCutStand(t)
	s.start(t, []string{offersNative, "BROKER_NATS_SERVER_NAMES=m1,m2"}, []string{offersNative, "BROKER_NATS_SERVER_NAMES=n1,n2"})
	told := func(broker *brokerProcess, server string) int {
		return len(recordsWith(broker.Log(), cutUnnamed, map[string]any{"server": server, "severity": "WARNING"}))
	}
	want := []map[string]int{{"n1": 1, "n2": 1, "n3": 1}, {"n1": 0, "n2": 0, "n3": 1}}
	for i, broker := range s.brokers {
		for server, times := range want[i] {
			if times > 0 {
				testwait.WithinPolling(t, time.Minute, 50*time.Millisecond, "a broker to tell of "+server, func() bool { return told(broker, server) > 0 })
			}
		}
	}
	time.Sleep(20 * time.Second)
	for i, broker := range s.brokers {
		for server, times := range want[i] {
			got := told(broker, server)
			t.Logf("SEEN | broker %d told %d times of %s, signed in there %d times", i, got, server, len(recordsWith(broker.Log(), cutSignedIn, map[string]any{"server": server})))
			if got != times {
				t.Errorf("UNMET | broker %d told %d times of %s, want %d", i, got, server, times)
			}
		}
	}
}
