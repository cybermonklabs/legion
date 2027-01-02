package checks

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/cievents"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
)

type ChecksDepsInput struct {
	CIStamps core.CIStamps
	// CIEvidence is the reader of Dispatch's CI record; see Deps.CIEvidence.
	CIEvidence cievents.HeadsReader
	StagedCI   bool
	// CIRecords is the reader of the listener's CI record; see Deps.CIRecords.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself; see Deps.DispatchChecks.
	DispatchChecks cievents.DispatchChecks
	// ForwardMergeManualResults is DISPATCH_FORWARD_MERGE_MANUAL_RESULTS; see Deps.ForwardMergeManualResults.
	ForwardMergeManualResults bool
}
