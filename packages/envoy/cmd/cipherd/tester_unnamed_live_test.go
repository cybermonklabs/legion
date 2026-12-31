//go:build unix

package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTesterAServerOutsideTheSettingIsToldOfOnce(t *testing.T) {
	s := newCutStand(t)
	lacksOne := []string{offersNative, "BROKER_NATS_SERVER_NAMES=n1,n2"}
	s.start(t, []string{offersNative, "BROKER_NATS_SERVER_NAMES=m1,m2"}, lacksOne, lacksOne, lacksOne)
	told := func(i int, server string) int {
		return len(recordsWith(s.brokers[i].Log(), cutUnnamed, map[string]any{"server": server, "severity": "WARNING"}))
	}
	for _, server := range []string{"n1", "n2", "n3"} {
		testwait.WithinPolling(t, time.Minute, 50*time.Millisecond, "the broker with wrong names alone to tell of "+server, func() bool { return told(0, server) > 0 })
	}
	s.end(t, map[string]any{"pod_uid": uuid.NewString()})
	const overdue = "broker: the NATS connections of ended rights are not known to be gone 8 seconds after the find"
	for i, broker := range s.brokers {
		reason, unnamed := "server_unnamed", any([]any{"n3"})
		if i == 0 {
			reason, unnamed = "server_silent", nil
		}
		testwait.WithinPolling(t, time.Minute, 50*time.Millisecond, "a broker to tell of the overdue end", func() bool {
			return len(recordsWith(broker.Log(), overdue, map[string]any{"reason": reason})) > 0
		})
		line := recordsWith(broker.Log(), overdue, map[string]any{"reason": reason})[0]
		t.Logf("SEEN | broker %d: overdue for %s, unnamed %v, without_a_connection %v", i, reason, line["unnamed"], line["without_a_connection"])
		if !reflect.DeepEqual(line["unnamed"], unnamed) {
			t.Errorf("UNMET | broker %d names %v as unnamed, want %v", i, line["unnamed"], unnamed)
		}
	}
	time.Sleep(20 * time.Second)
	for i, broker := range s.brokers {
		for _, server := range []string{"n1", "n2", "n3"} {
			got := told(i, server)
			t.Logf("SEEN | broker %d told %d times of %s, signed in there %d times", i, got, server, len(recordsWith(broker.Log(), cutSignedIn, map[string]any{"server": server})))
			if i == 0 && got != 1 || i > 0 && (server == "n3" && got > 1 || server != "n3" && got != 0) {
				t.Errorf("UNMET | broker %d told %d times of %s", i, got, server)
			}
		}
	}
}
