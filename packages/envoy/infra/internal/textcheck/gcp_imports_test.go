package textcheck

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The hub is a GCP component: it shares the cloud-neutral nats package with the AWS components and
// compiles none of theirs, so a GCP-only consumer's plugin build and SDK hold no AWS type. go list
// lists the gcp package's whole import graph, its tests' imports aside.
func TestTheHubCompilesNoAWSPackage(t *testing.T) {
	// Beside this package's other go lists, as TestCoreCompilesNoListenerConfigPackage says.
	t.Parallel()
	deps := moduleDeps(t, "./gcp")
	require.Contains(t, deps, "github.com/sjawhar/envoy/infra/nats", "the hub takes the shared rules type")
	for _, dep := range deps {
		require.False(t, dep == "github.com/sjawhar/envoy/infra/aws" || strings.HasPrefix(dep, "github.com/sjawhar/envoy/infra/aws/"),
			"the gcp package imports %s", dep)
	}
}

// The component checks indexUpkeepTables with the server's own reader of the setting, the leaf
// package namedtables, which imports the standard library alone. It never imports indexupkeep,
// whose imports would put the server's store, pgx, its leases (duty) and the database gauge in the
// plugin, and make every edit to them cut a plugin release.
func TestTheComponentImportsNoIndexUpkeepRuntime(t *testing.T) {
	// Beside this package's other go lists, as TestCoreCompilesNoListenerConfigPackage says.
	t.Parallel()
	deps := moduleDeps(t, "./gcp")
	require.Contains(t, deps, "github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables",
		"the component reads the tables with the server's reader")
	runtime := []string{
		"github.com/sjawhar/envoy/internal/dispatch/indexupkeep",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/dispatch/duty",
		"github.com/sjawhar/envoy/internal/dispatch/dbgauge",
	}
	for _, dep := range deps {
		require.NotContains(t, runtime, dep, "the gcp package imports %s", dep)
		require.False(t, strings.HasPrefix(dep, "github.com/jackc/pgx"), "the gcp package imports %s", dep)
	}
}
