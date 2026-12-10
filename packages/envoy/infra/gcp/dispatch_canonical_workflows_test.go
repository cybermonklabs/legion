package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// canonicalWorkflowsEnabled true renders DISPATCH_CANONICAL_WORKFLOWS_ENABLED=true on the app's
// container, right after DISPATCH_SERVER_URL, in each mode that runs Dispatch, and unset renders
// the pod it always had (requireSwitchInputRenders). The value is true, not the on of the other
// two switches, since Dispatch refuses to start on any value but true, false or unset. With
// parentStatusRule and legionStatusScope set too, it comes right after
// DISPATCH_LEGION_STATUS_SCOPE, in each mode.
func TestTheCanonicalWorkflowsInputRendersTheSetting(t *testing.T) {
	t.Parallel()
	requireSwitchInputRenders(t, "DISPATCH_CANONICAL_WORKFLOWS_ENABLED", "true", func(a *gcp.DispatchArgs) { a.CanonicalWorkflowsEnabled = true })
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name+" beside parentStatusRule and legionStatusScope", func(t *testing.T) {
			all := mode.args()
			all.ParentStatusRule, all.LegionStatusScope, all.CanonicalWorkflowsEnabled = true, true, true
			m, err := runDispatch(t, all, true)
			require.NoError(t, err)
			requireRightAfter(t, m, "DISPATCH_LEGION_STATUS_SCOPE", "DISPATCH_CANONICAL_WORKFLOWS_ENABLED")
		})
	}
}
