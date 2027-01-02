package checks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

type ChecksDepsInput struct {
	CIStamps core.CIStamps
	// CIEvidence is the reader of Dispatch's CI record; see Deps.CIEvidence.
	CIEvidence cievents.HeadsReader
	// DispatchChecks is the check runs Dispatch writes itself; see Deps.DispatchChecks.
	DispatchChecks cievents.DispatchChecks
	// ForwardMergeManualResults is DISPATCH_FORWARD_MERGE_MANUAL_RESULTS; see Deps.ForwardMergeManualResults.
	ForwardMergeManualResults bool
}
