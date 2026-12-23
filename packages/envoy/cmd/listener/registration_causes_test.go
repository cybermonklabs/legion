package main

// The rows of TestEveryCauseOfAFullRegistrationTakesTheFullPath: each cause of a full registration
// (registrationCauses) planted where it arises, on the listener that answers the session and holds
// its machine's durable binding, and, for a cause another listener can meet, on a second listener
// of the same server.

import "testing"

// TestEveryCauseOfAFullRegistrationTakesTheFullPath runs one row for each member of
// registrationCauses, named by the cause, and fails for a member with no planting row in causeRows
// and for a row whose cause the list no longer holds. Each row registers a session in full on a
// listener that holds its machine's durable binding (rig A), sends an unchanged heartbeat so the
// session is kept, plants its cause where it arises, and then requires the next registration to
// take the full path and the one after it the unchanged path. A cause another listener can meet
// is planted there too, on a second listener of the same server (rig B), which does not hold the
// binding, while rig A answers the session's heartbeats.
//
// Two oracles read each registration's path, and they must agree: the delta of
// envoy_listener_registrations_total{path="full"} and {path="unchanged"} on rig A's own
// productionCheckCounters, and the wire, where an account-wide $JS.API.> subscription counts the
// CONSUMER.INFO requests of the session's consumer the registration sent, which the full path's
// consumer call makes and an unchanged heartbeat never does. A registration the full path refuses
// before its consumer call reads nothing, so there the second oracle is the refusal itself, whose
// reason only the full path's consumer call answers. Before each heartbeat that must take the
// unchanged path, a row waits for any relay restart the step before it started, so no restart's
// consumer read is counted as the heartbeat's.
// If this test fails because it is brittle, delete it.
func TestEveryCauseOfAFullRegistrationTakesTheFullPath(t *testing.T) {
	t.Parallel()
	listed := make(map[registrationCause]bool, len(registrationCauses))
	for _, entry := range registrationCauses {
		listed[entry.cause] = true
		row, ok := causeRows[entry.cause]
		if !ok {
			t.Errorf("registrationCauses member %d (%s) has no planting row in causeRows", entry.cause, entry.what)
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.plant(t)
		})
	}
	for cause, row := range causeRows {
		if !listed[cause] {
			t.Errorf("planting row %s plants cause %d, which registrationCauses does not list", row.name, cause)
		}
	}
}
