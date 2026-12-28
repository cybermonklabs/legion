package cicase

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func Ended(ciCase string) bool {
	return ciCase == contracts.CheckCICaseJobRecorded || cievidence.Conclusion(ciCase).Ended()
}

// NotEnded includes ambiguous runs: those that cannot establish one outcome.
func NotEnded(ciCase string) bool {
	return slices.Contains(contracts.CheckCICasesNotEnded, ciCase)
}

func Known(ciCase string) bool {
	return ciCase == "" || Ended(ciCase) || NotEnded(ciCase)
}
