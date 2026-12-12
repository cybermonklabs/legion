//go:build envoyharnessrefusal

package main

// The load harness's interest_plan_conflict fault (fault_refusal.go): a registration that names
// interest_plan_conflict is refused as one whose interest row another writer stored under each of
// its plans, a race of writers the harness cannot time from outside the listener.

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/store"
)

func init() {
	faultRefusalInterestPlanConflict = func(r *http.Request) error {
		if !faultRefusalNamed(r, refusedInterestPlanConflict) {
			return nil
		}
		return fmt.Errorf("the load harness's fault build planted it: %w", store.ErrInterestPlanConflict)
	}
}
