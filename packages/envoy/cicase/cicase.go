package cicase

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Ended says whether the case tells an end at the head: a conclusion GitHub writes that is no
// pending one, a job's own result beside its run, or the answer of CI's test report of a check that
// a test declares.
func Ended(ciCase string) bool {
	return ciCase == contracts.CheckCICaseJobRecorded || slices.Contains(contracts.CheckCICasesTestReportEnded, ciCase) ||
		cievidence.Conclusion(ciCase).Ended()
}

// NotEnded includes ambiguous runs: those that cannot establish one outcome.
func NotEnded(ciCase string) bool {
	return slices.Contains(contracts.CheckCICasesNotEnded, ciCase)
}

func Known(ciCase string) bool {
	return ciCase == "" || Ended(ciCase) || NotEnded(ciCase)
}
