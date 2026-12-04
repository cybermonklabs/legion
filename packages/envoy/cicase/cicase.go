// Package cicase holds the cases a check.state_changed event may name in ci_case for a check a CI
// job runs, for a caller outside this module: the cases where the job ended at the head (a
// conclusion GitHub wrote, or job_recorded), and the cases where it has not ended there, or its
// end could not be read. Each list is the one generated from packages/contracts
// (internal/contracts), the list the event's schema closes ci_case to.
//
// It exists because Go's internal rule bars a module outside envoy from
// github.com/sjawhar/envoy/internal/contracts, where the lists are generated. No package of the
// envoy module imports this one: an envoy package that needs a case reads internal/contracts
// directly.
package cicase

import (
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Ended says whether ciCase is a case of a job that ended at the head: a conclusion GitHub wrote
// (success, the three that prove nothing, and the fails), or job_recorded.
func Ended(ciCase string) bool {
	return slices.Contains(contracts.CheckCICasesEnded, ciCase)
}

// NotEnded says whether ciCase is a case of a job that has not ended at the head, or whose end
// could not be read: its run has not concluded, no run of its name is on the head, no head is held
// to read at, GitHub did not answer, a result of the job named no repository that could be
// resolved, or the read had not started when its batch's bound ended.
func NotEnded(ciCase string) bool {
	return slices.Contains(contracts.CheckCICasesNotEnded, ciCase)
}

// Known says whether ciCase is a case the event's schema accepts: "" for a check no CI job runs,
// or a case of either list. Any other is a case this module does not know.
func Known(ciCase string) bool {
	return ciCase == "" || Ended(ciCase) || NotEnded(ciCase)
}
