package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEachProcessOfDispatchRunsAsTheMachineOfItsHostname(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			m, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			require.Equal(t, "example-dispatch", appEnv(t, m)["ENVOY_MACHINE_ID"])
		})
	}
	t.Run("each role entry and the migrate Job", func(t *testing.T) {
		args := dispatchRoleArgs()
		args.MigrateStep = true
		m := renderDispatchRoles(t, args)
		require.Equal(t, roleDispatchName, dispatchRoleEnv(t, m, roleDispatchName)["ENVOY_MACHINE_ID"])
		require.Equal(t, roleDispatchName, dispatchRoleEnv(t, m, roleDispatchWorker)["ENVOY_MACHINE_ID"])
		job := podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch")
		require.Equal(t, roleDispatchName, containerEnv(t, job)["ENVOY_MACHINE_ID"])
	})
}
