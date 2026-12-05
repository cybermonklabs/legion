package gcp_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// appEnvNames is the names of the app's envoy-dispatch container's environment, in the order the
// pod template lists them.
func appEnvNames(t *testing.T, m *pulumitest.Mocks) []string {
	t.Helper()
	var names []string
	for _, item := range podContainer(t, deploymentPodTemplate(t, m, "example-dispatch"), "envoy-dispatch")["env"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	return names
}

// requireRightAfter holds name to the variable right after after in the app's environment.
func requireRightAfter(t *testing.T, m *pulumitest.Mocks, after, name string) {
	t.Helper()
	names := appEnvNames(t, m)
	at := slices.Index(names, after)
	require.GreaterOrEqual(t, at, 0, "the app carries %s", after)
	require.Less(t, at+1, len(names), "%s is not the last variable", after)
	require.Equal(t, name, names[at+1], "%s comes right after %s", name, after)
}

// dispatchArgsWith is the default fixture with set applied to it.
func dispatchArgsWith(set func(*gcp.DispatchArgs)) func() *gcp.DispatchArgs {
	return func() *gcp.DispatchArgs {
		args := dispatchArgs()
		set(args)
		return args
	}
}
