//go:build envoyharnessdrop

package main

import (
	"io"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/logging"
)

func setStoredDiscardEvery(t *testing.T, every uint64) {
	t.Helper()
	harnessStoredDiscards.mu.Lock()
	previousEvery, previousSeen, previousDecisions := harnessStoredDiscards.every, harnessStoredDiscards.seen, harnessStoredDiscards.decisions
	harnessStoredDiscards.every, harnessStoredDiscards.seen, harnessStoredDiscards.decisions = every, 0, nil
	harnessStoredDiscards.mu.Unlock()
	t.Cleanup(func() {
		harnessStoredDiscards.mu.Lock()
		defer harnessStoredDiscards.mu.Unlock()
		harnessStoredDiscards.every, harnessStoredDiscards.seen, harnessStoredDiscards.decisions = previousEvery, previousSeen, previousDecisions
	})
}

func TestStoredDeliveryDiscardRejectsInvalidBuildPeriods(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "0", "-1", "+1", "1.5", " 100", "abc", "18446744073709551616"} {
		t.Run(value, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("build period %q was accepted, want startup to fail", value)
				}
			}()
			parseHarnessDropEvery(value)
		})
	}
	for _, value := range []string{"1", "3", "100", "18446744073709551615"} {
		t.Run(value, func(t *testing.T) {
			if got := parseHarnessDropEvery(value); got == 0 {
				t.Fatalf("build period %q parsed to zero", value)
			}
		})
	}
}

//nolint:paralleltest // Every relay in the test process shares the fault's retained decisions and denominator.
func TestStoredDeliveryDiscardDropsEachHundredthOfTheWholeMix(t *testing.T) {
	const deliveries = 1800
	setStoredDiscardEvery(t, 100)
	relays := &sessionRelays{logger: logging.NewWithWriter("discard-mix", io.Discard)}
	const recipient = "load-session-00000001"
	kinds := [][]byte{[]byte("a frame that is no JSON"), []byte(`{"kind":"JSON that is no envelope"}`)}
	for _, item := range storedDiscardLoad(t, recipient, "load-role-0") {
		kinds = append(kinds, marshalListenerEnvelope(t, item))
	}
	control := marshalListenerEnvelope(t, contracts.AgentSendEnvelope(recipient, "control",
		contracts.Message{Source: "agent", Text: "load event 7 (" + harnessdrop.ControlMarker + "): post-move delivery"}))
	seq := uint64(0)
	take := func(sessionID string, data []byte) (bool, bus.SessionMessage) {
		seq++
		msg := bus.SessionMessage{Subject: contracts.LegacyAgentSubject(sessionID), Data: data, StreamSeq: seq, Delivered: 1, StoredAt: time.Now(), SessionAcker: nakAcker{}}
		return faultDropAfterStorage(relays, sessionID, "stream-a", msg), msg
	}
	var dropped []int
	chosen := make([]int, len(kinds))
	for i := range deliveries {
		if i%3 == 0 {
			if drop, _ := take(recipient, control); drop {
				t.Fatalf("the control message before load delivery %d was dropped", i)
			}
			if drop, _ := take("probe-a", kinds[2]); drop {
				t.Fatalf("the probe's delivery before load delivery %d was dropped", i)
			}
		}
		drop, msg := take(recipient, kinds[i%len(kinds)])
		if drop {
			dropped = append(dropped, i)
			chosen[i%len(kinds)]++
		}
		if i%7 == 0 {
			msg.Delivered++
			if again := faultDropAfterStorage(relays, recipient, "stream-a", msg); again != drop {
				t.Fatalf("load delivery %d was dropped: %t, and at its retry: %t", i, drop, again)
			}
		}
	}
	var want []int
	for i := 99; i < deliveries; i += 100 {
		want = append(want, i)
	}
	if !slices.Equal(dropped, want) {
		t.Fatalf("the process dropped load deliveries %v, want each hundredth: %v", dropped, want)
	}
	if slices.Contains(chosen, 0) {
		t.Errorf("the drops by kind of load are %v, want each of the %d kinds dropped", chosen, len(kinds))
	}
	for from := range 100 {
		for _, n := range []int{1, 99, 100, 101, 773, 1545} {
			drops := 0
			for _, i := range dropped {
				if i >= from && i < from+n {
					drops++
				}
			}
			if off := 100*drops - n; off <= -100 || off >= 100 {
				t.Fatalf("%d drops of the %d deliveries that follow the process's first %d, want 1%% within one", drops, n, from)
			}
		}
	}
}
