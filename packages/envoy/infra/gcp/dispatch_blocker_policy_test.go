package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestTheBlockerMergeEndsWaitProjectsInputReachesTheAppAndMigrateJob(t *testing.T) {
	t.Parallel()
	const setting = "DISPATCH_BLOCKER_MERGE_ENDS_WAIT_PROJECTS"
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			args := mode.args()
			unset, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), setting)

			args = mode.args()
			args.BlockerMergeEndsWaitProjects = []string{"ACME", "BETA"}
			configured, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "ACME,BETA", appEnv(t, configured)[setting])

			args.BlockerMergeEndsWaitProjects = []string{"ACME", "beta"}
			_, err = gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, `blockerMergeEndsWaitProjects[1] "beta" is not a project key`)
			requireInputError(t, err, "blockerMergeEndsWaitProjects")
		})
	}
	m := runDispatchWithMigrateStep(t, func(a *gcp.DispatchArgs) {
		a.BlockerMergeEndsWaitProjects = []string{"BETA"}
	})
	require.Equal(t, "BETA", appEnv(t, m)[setting])
	job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
	require.Equal(t, "BETA", containerEnv(t, podContainer(t, job, "envoy-dispatch"))[setting])
}
