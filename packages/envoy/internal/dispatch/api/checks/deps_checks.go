package checks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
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
	// RepositorySettings are DISPATCH_REPOSITORY_SETTINGS; see Deps.RepositorySettings.
	RepositorySettings reposettings.Settings
	// ForwardMergeManualResults is DISPATCH_FORWARD_MERGE_MANUAL_RESULTS; see Deps.ForwardMergeManualResults.
	ForwardMergeManualResults bool
}
