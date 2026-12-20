// Package cicase holds the cases a check.state_changed event may name in ci_case for a check a CI
// job runs: the cases where the job ended at the head with one outcome (a conclusion GitHub wrote,
// or job_recorded), and the cases where it has not ended there, its end could not be read, or its
// runs ended and give no one outcome (ambiguous). The event's schema closes ci_case to the lists
// of packages/contracts. Of the ended cases, Go generates job_recorded alone (internal/contracts)
// and reads the conclusions from cievidence's table (cievidence.Conclusion.Ended), so that table
// stays the one list of GitHub's conclusions in the module; a test of this package holds the two
// to the schema's list. The other cases are the list generated from packages/contracts.
//
// A module outside envoy reads the cases here, since Go's internal rule bars it from
// github.com/sjawhar/envoy/internal/contracts, and a package of the envoy module that asks which
// list a case is of reads them here too.
package cicase

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Ended says whether ciCase is a case of a job that ended at the head with one outcome: a
// conclusion GitHub wrote that cievidence's table holds as ended (success, the three that prove
// nothing, and the fails), or job_recorded.
func Ended(ciCase string) bool {
	return ciCase == contracts.CheckCICaseJobRecorded || cievidence.Conclusion(ciCase).Ended()
}

// NotEnded says whether ciCase is a case of a job that has not ended at the head, whose end could
// not be read, or whose runs ended and give no one outcome: its run has not concluded, no run of
// its name that can prove the check is on the head (a run of ci-ok's that started at or after
// 2026-12-19T02:00:00Z counts as none), no head is held to read at, GitHub did not answer, a
// result of the job named no repository that could be resolved, the read had not started when its
// batch's bound ended, or the runs of its name ended and give no one outcome (ambiguous): runs of
// two or more workflow files, runs one suite's recorded attempts cannot tell apart, or two suites
// of one workflow file that give two outcomes.
func NotEnded(ciCase string) bool {
	return slices.Contains(contracts.CheckCICasesNotEnded, ciCase)
}

// Known says whether ciCase is a case the event's schema accepts: "" for a check no CI job runs,
// or a case of either list. Any other is a case this module does not know.
func Known(ciCase string) bool {
	return ciCase == "" || Ended(ciCase) || NotEnded(ciCase)
}
