package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type CheckResultSupersessionInput struct {
	Actor                *model.Actor                         `json:"actor"`
	Supersedes           string                               `json:"supersedes" required:"true"`
	Reason               string                               `json:"reason" required:"true"`
	EarlierContext       displaymodel.CheckMeasurementContext `json:"earlier_context" required:"true"`
	LaterContext         displaymodel.CheckMeasurementContext `json:"later_context" required:"true"`
	AttestLegacyBranches bool                                 `json:"attest_legacy_branches" description:"Attest to missing run branches of measurements recorded before Dispatch captured run branches. Only a signed-in person can attest."`
}
