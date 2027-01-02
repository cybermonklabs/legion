package topology

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// owedEnv carries the key owed of the record that check --owed-report names. The check's pod gets it by
// an optional reference, so an absent record or key leaves it unset.
const owedEnv = "ENVOY_TOPOLOGY_OWED"

// owedReport is what the last apply that ended left owed.
type owedReport []owedEntry

func readOwedReport(value string) (owedReport, error) {
	if value == "" {
		return nil, errors.New(owedEnv + " is unset or empty")
	}
	var report owedReport
	if err := json.Unmarshal([]byte(value), &report); err != nil {
		return nil, fmt.Errorf("%s: %w", owedEnv, err)
	}
	if report == nil {
		return nil, errors.New(owedEnv + " is null")
	}
	return report, nil
}

// passes reports whether a check lets d pass. A first limit that is owed does not: the row's limit is too
// small for what the hub holds.
func passes(d reconcile.Difference) bool { return d.Owed != "" && d.Owing != reconcile.OwedFirstLimit }

// passes reports whether a check with the report lets d pass. A store or a reader that is missing passes
// only where the report names it as owed, whatever the check itself finds it to wait for: one that the last
// apply saw standing is lost. A hold leaves settings alone, so it owes no missing store.
func (r owedReport) passes(d reconcile.Difference) bool {
	if d.Lane != "" {
		return false
	}
	if d.Field == "" {
		return slices.ContainsFunc(r, func(entry owedEntry) bool {
			return entry.Store == d.Stream && entry.Field == "" && entry.Reason != owedHold && (entry.Consumer == "" || entry.Consumer == d.Consumer)
		})
	}
	return passes(d) || slices.ContainsFunc(r, func(entry owedEntry) bool { return entry.Store == d.Stream && entry.Reason == owedHold })
}
