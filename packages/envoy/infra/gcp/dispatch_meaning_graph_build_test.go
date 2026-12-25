package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
)

// Unset, the meaning graph build's three inputs leave existing pods unchanged, and the server
// takes its own defaults. Set, each reaches the app alone, in every mode that runs Dispatch.
func TestTheMeaningGraphBuildInputsRenderTheirSettings(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			unsetEnv := appEnv(t, unset)
			for _, name := range []string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY", "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS"} {
				require.NotContains(t, unsetEnv, name)
			}

			args := mode.args()
			args.MeaningGraphBuildMemory = pulumi.StringRef("52GB")
			args.MeaningGraphBuildCpus = pulumi.IntRef(4)
			args.MeaningGraphBuildWorkers = pulumi.IntRef(0)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, "52GB", env["DISPATCH_MEANING_GRAPH_BUILD_MEMORY"])
			require.Equal(t, "4", env["DISPATCH_MEANING_GRAPH_BUILD_CPUS"])
			require.Equal(t, "0", env["DISPATCH_MEANING_GRAPH_BUILD_WORKERS"])
			requireOnlyTheAppEnvDiffers(t, unset, m,
				"DISPATCH_MEANING_GRAPH_BUILD_MEMORY", "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS")
		})
	}
}
