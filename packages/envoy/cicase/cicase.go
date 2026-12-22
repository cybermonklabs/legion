// Package cicase holds the CI cases a check.state_changed event may name. GitHub
// conclusions come from cievidence; Dispatch's own cases come from packages/contracts.
// This package exposes the combined set to modules that cannot import internal/contracts.
package cicase

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Ended says whether the evidence comes from a concluded job or an accepted test report.
func Ended(ciCase string) bool {
	return ciCase == contracts.CheckCICaseJobRecorded || cievidence.Conclusion(ciCase).Ended() ||
		slices.Contains(contracts.CheckCICasesTestReport, ciCase)
}

// NotEnded says whether ciCase is a case of a job that has not ended at the head, or whose end
// could not be read: its run has not concluded, no run of its name that can prove the check is on
// the head (a run of ci-ok's that started at or after 2026-12-19T02:00:00Z counts as none), no
// head is held to read at, GitHub did not answer, a result of the job named no repository that
// could be resolved, or the read had not started when its batch's bound ended.
func NotEnded(ciCase string) bool {
	return slices.Contains(contracts.CheckCICasesNotEnded, ciCase)
}

// Known says whether ciCase is a case the event's schema accepts.
func Known(ciCase string) bool {
	return ciCase == "" || Ended(ciCase) || NotEnded(ciCase)
}
