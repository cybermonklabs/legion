//go:build linux

package holddriver

import "testing"

// admittedBy is one operator connect of an unenforcing-replica attempt, as the attempt's
// connectHook records it: the auth replica whose service admitted the operator.
func admittedBy(attempt int, replica string) connectObservation {
	deltas := map[string]map[string]uint64{"broker-0": {}, "broker-1": {}}
	deltas[replica]["kind=service,outcome=admitted,reason="] = 1
	return connectObservation{Attempt: attempt, Deltas: deltas}
}

// An unenforcing-replica attempt proves the case only when the hold itself refused. broker-1 does
// not read the hold row, so an operator connect it decides gets the released grant: the command then
// stops on that grant, and the hold never detects the unaware replica. Such an attempt runs again,
// whichever of the operator's connects broker-1 decided. A change to protected data fails the case
// whatever the connects were.
func TestUnenforcingReplicaRetriesAnAttemptTheUnawareReplicaDecided(t *testing.T) {
	t.Parallel()
	b0, b1 := "broker-0", "broker-1"
	for _, row := range []struct {
		name             string
		protectedChanged bool
		connects         []connectObservation
		phase            string
		exit             int
		want             string
		notPass          bool
	}{
		{
			// buckets restore stopped with "UNKNOWN preflight: STREAM.INFO of KV_legion_agents:
			// ... context deadline exceeded" under broker-1's released grant.
			name:     "broker-1 decided the second connect, before held",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b1)},
			phase:    "prepare", exit: 2, want: "RETRY",
		},
		{
			name:     "broker-1 decided the first connect, before held",
			connects: []connectObservation{admittedBy(1, b1)},
			phase:    "prepare", exit: 1, want: "RETRY",
		},
		{
			name:     "broker-1 decided the callback's connect",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0), admittedBy(3, b1)},
			phase:    "held", exit: 1, want: "RETRY",
		},
		{
			// buckets restore stopped with "probe: the hub admitted the hold's probe under a held
			// row: the auth service does not refuse clients during the hold".
			name:     "broker-0 decided every connect and the hold refused",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0), admittedBy(3, b0)},
			phase:    "held", exit: 1, want: statusPass,
		},
		{
			name:     "an UNKNOWN exit under hold-aware connects proves no detection",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0)},
			phase:    "prepare", exit: 2, notPass: true,
		},
		{
			name:     "exit 0 under hold-aware connects",
			connects: []connectObservation{admittedBy(1, b0), admittedBy(2, b0), admittedBy(3, b0)},
			phase:    "held", exit: 0, want: statusFail,
		},
		{
			name:             "changed protected data fails before any retry",
			protectedChanged: true,
			connects:         []connectObservation{admittedBy(1, b0), admittedBy(2, b1)},
			phase:            "prepare", exit: 2, want: statusFail,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := unenforcingReplicaOutcome(row.protectedChanged, row.connects, row.phase, row.exit)
			if row.notPass {
				if got == statusPass {
					t.Fatalf("unenforcingReplicaOutcome = %s, want any outcome but %s", got, statusPass)
				}
				return
			}
			if got != row.want {
				t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, row.want)
			}
		})
	}
}
