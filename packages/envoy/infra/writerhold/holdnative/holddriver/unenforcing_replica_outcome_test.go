//go:build linux

package main

import "testing"

func TestUnenforcingReplicaOutcomeKeepsInconclusiveEvidenceUnknown(t *testing.T) {
	t.Parallel()
	aware := []connectObservation{admittedBy(1, "broker-0"), admittedBy(2, "broker-0"), admittedBy(3, "broker-0")}
	for _, row := range []struct {
		name     string
		connects []connectObservation
		phase    string
		exit     int
	}{
		{
			name: "no operator observations", phase: "held", exit: 1,
		},
		{
			name: "only two aware connects", connects: aware[:2], phase: "held", exit: 1,
		},
		{
			name:     "a missing observation cannot be renumbered away",
			connects: []connectObservation{aware[0], admittedBy(3, "broker-0"), admittedBy(4, "broker-0")},
			phase:    "held", exit: 1,
		},
		{
			name:     "unattributed operator connect",
			connects: []connectObservation{aware[0], {Attempt: 2}, aware[2]},
			phase:    "held", exit: 1,
		},
		{
			name: "one replica was not observed",
			connects: []connectObservation{aware[0], {
				Attempt: 2,
				Deltas: map[string]map[string]uint64{
					"broker-0": {"kind=service,outcome=admitted,reason=": 1},
				},
			}, aware[2]},
			phase: "held", exit: 1,
		},
		{
			name: "multiple admissions cannot identify the operator",
			connects: []connectObservation{aware[0], {
				Attempt: 2,
				Deltas: map[string]map[string]uint64{
					"broker-0": {"kind=service,outcome=admitted,reason=": 2},
					"broker-1": {},
				},
			}, aware[2]},
			phase: "held", exit: 1,
		},
		{
			name:     "an extra aware connect passed the intended refusal point",
			connects: []connectObservation{aware[0], aware[1], aware[2], admittedBy(4, "broker-0")},
			phase:    "held", exit: 1,
		},
		{
			name: "prepare is not held", connects: aware, phase: "prepare", exit: 1,
		},
		{
			name: "phase was not read", connects: aware, exit: 1,
		},
		{
			name: "UNKNOWN before held is not retried", connects: aware[:2], phase: "prepare", exit: 2,
		},
		{
			name: "UNKNOWN after held is not a refusal or retry", connects: aware, phase: "held", exit: 2,
		},
		{
			name: "an unexpected exit is not a refusal", connects: aware, phase: "held", exit: -1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := unenforcingReplicaOutcome(false, row.connects, row.phase, row.exit); got != statusUnknown {
				t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, statusUnknown)
			}
		})
	}
}

func TestUnenforcingReplicaOutcomeFailsBeforeRetryingSuccess(t *testing.T) {
	t.Parallel()
	connects := []connectObservation{admittedBy(1, "broker-1")}
	if got := unenforcingReplicaOutcome(false, connects, "prepare", 0); got != statusFail {
		t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, statusFail)
	}
}

func TestUnenforcingReplicaOutcomeRetriesAnUnawareConnectAfterSet(t *testing.T) {
	t.Parallel()
	connects := []connectObservation{
		admittedBy(1, "broker-0"), admittedBy(2, "broker-0"), admittedBy(3, "broker-0"), admittedBy(4, "broker-1"),
	}
	if got := unenforcingReplicaOutcome(false, connects, "held", 2); got != "RETRY" {
		t.Fatalf("unenforcingReplicaOutcome = %s, want RETRY", got)
	}
}
