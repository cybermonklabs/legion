package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestTheLegionStatusScopeInputRendersTheSetting(t *testing.T) {
	requireSwitchInputRendersOn(t, "DISPATCH_LEGION_STATUS_SCOPE", func(a *gcp.DispatchArgs) { a.LegionStatusScope = true })
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name+" beside parentStatusRule", func(t *testing.T) {
			both := mode.args()
			both.ParentStatusRule, both.LegionStatusScope = true, true
			m, err := runDispatch(t, both, true)
			require.NoError(t, err)
			requireRightAfter(t, m, "DISPATCH_PARENT_STATUS_RULE", "DISPATCH_LEGION_STATUS_SCOPE")
		})
	}
}
