//go:build testhooks

package main

import (
	"testing"
)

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
