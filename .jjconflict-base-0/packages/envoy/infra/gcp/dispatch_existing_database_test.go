package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	replicaConnectionName      = "example-project:us-central1:example-replica"
	domainScopedConnectionName = "example.com:example-project:us-central1:example-replica"
	randomPasswordType         = "random:index/randomPassword:RandomPassword"
	databaseInstanceURNPart    = "$" + sqlInstanceType + "::"
)

func existingDatabaseInstanceArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.ExistingDatabaseInstance = pulumi.String(replicaConnectionName)
	return args
}

func proxyConnectionName(t *testing.T, m *pulumitest.Mocks) any {
	t.Helper()
	args := proxyContainer(t, deploymentPodTemplate(t, m, "example-dispatch"))["args"].([]any)
	require.NotEmpty(t, args, "the proxy takes arguments")
	return args[len(args)-1]
}

// If this test fails because it is brittle, delete it.
func TestDispatchExistingDatabaseInstanceRegistersNoInstanceOfItsOwn(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, existingDatabaseInstanceArgs(), true)
	require.NoError(t, err)
	require.Equal(t, dispatchGoldenWithout(t, []dispatchResourceName{
		{sqlInstanceType, "example-dispatch"},
		{sqlDatabaseType, "example-dispatch"},
		{sqlUserType, "example-dispatch"},
	}...), dispatchRegistrations(m))
}

// If this test fails because it is brittle, delete it.
func TestDispatchExistingDatabaseInstanceKeepsGeneratedCredentials(t *testing.T) {
	t.Parallel()
	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	m, err := runDispatch(t, existingDatabaseInstanceArgs(), true)
	require.NoError(t, err)
	same := map[dispatchResourceName]string{
		{randomPasswordType, "example-dispatch-password"}:         stepSame,
		{randomPasswordType, "example-dispatch-signing-key"}:      stepSame,
		{randomPasswordType, "example-dispatch-agent-token"}:      stepSame,
		{randomPasswordType, "example-dispatch-listener-token"}:   stepSame,
		{dispatchVAPIDKeyType, "example-dispatch-push-vapid-key"}: stepSame,
	}
	require.Equal(t, 4, countRegistrations(m, randomPasswordType), "the four passwords, and no other")
	requireDispatchPlan(t, dispatchPlanBetween(t, defaults, m), same)
}

func TestDispatchExistingDatabaseInstanceIsWhatTheProxyConnectsTo(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, existingDatabaseInstanceArgs(), true)
	require.NoError(t, err)
	require.Equal(t, replicaConnectionName, proxyConnectionName(t, m))

	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	waitsForAnInstance := func(dependencies []string) bool {
		return slices.ContainsFunc(dependencies, func(urn string) bool { return strings.Contains(urn, databaseInstanceURNPart) })
	}
	for _, frontDoor := range []dispatchResourceName{
		{"tailscale:index/service:Service", "example-dispatch"},
		{deploymentType, "example-dispatch-tailnet"},
	} {
		require.False(t, waitsForAnInstance(m.Named(t, frontDoor.typ, frontDoor.name).RPC.GetDependencies()),
			"%s %s waits for a DatabaseInstance beside existingDatabaseInstance", frontDoor.typ, frontDoor.name)
		require.True(t, waitsForAnInstance(defaults.Named(t, frontDoor.typ, frontDoor.name).RPC.GetDependencies()),
			"%s %s waits for the component's own instance in the default path", frontDoor.typ, frontDoor.name)
	}
}

func TestDispatchResolverRefusesADatabaseInputBesideAnExistingInstance(t *testing.T) {
	t.Parallel()
	const replaces = " configures the Cloud SQL instance the component makes, which existingDatabaseInstance replaces: unset it, or unset existingDatabaseInstance"
	for _, row := range []struct {
		name, input string
		set         func(*gcp.DispatchArgs)
	}{
		{"databaseVersion", "databaseVersion", func(a *gcp.DispatchArgs) { a.DatabaseVersion = pulumi.StringRef("POSTGRES_18") }},
		{"databaseTier", "databaseTier", func(a *gcp.DispatchArgs) { a.DatabaseTier = pulumi.StringRef("db-custom-4-15360") }},
		{"an empty databaseTier", "databaseTier", func(a *gcp.DispatchArgs) { a.DatabaseTier = pulumi.StringRef("") }},
		{"databaseAvailabilityType", "databaseAvailabilityType", func(a *gcp.DispatchArgs) { a.DatabaseAvailabilityType = pulumi.StringRef("REGIONAL") }},
		{"an availability type the resolver refuses on its own", "databaseAvailabilityType", func(a *gcp.DispatchArgs) {
			a.DatabaseAvailabilityType = pulumi.StringRef("MULTI_REGIONAL")
		}},
		{"databaseWaitsFor", "databaseWaitsFor", func(a *gcp.DispatchArgs) { a.DatabaseWaitsFor = pulumi.String("example-ordering-value") }},
		{"all four, databaseVersion first", "databaseVersion", func(a *gcp.DispatchArgs) {
			a.DatabaseWaitsFor = pulumi.String("example-ordering-value")
			a.DatabaseAvailabilityType = pulumi.StringRef("REGIONAL")
			a.DatabaseTier = pulumi.StringRef("db-custom-4-15360")
			a.DatabaseVersion = pulumi.StringRef("POSTGRES_18")
		}},
		{"the last three, databaseTier first", "databaseTier", func(a *gcp.DispatchArgs) {
			a.DatabaseWaitsFor = pulumi.String("example-ordering-value")
			a.DatabaseAvailabilityType = pulumi.StringRef("REGIONAL")
			a.DatabaseTier = pulumi.StringRef("db-custom-4-15360")
		}},
		{"the last two, databaseAvailabilityType first", "databaseAvailabilityType", func(a *gcp.DispatchArgs) {
			a.DatabaseWaitsFor = pulumi.String("example-ordering-value")
			a.DatabaseAvailabilityType = pulumi.StringRef("REGIONAL")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := existingDatabaseInstanceArgs()
			row.set(args)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.input+replaces)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.input, refused.Input)
		})
	}
	_, err := gcp.ResolveDispatch(existingDatabaseInstanceArgs())
	require.NoError(t, err)
}

func TestDispatchRefusesAnExistingDatabaseInstanceThatIsNoConnectionName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"two parts", "example-project:example-replica"},
		{"five parts", "example.com:example-project:us-central1:example-replica:example-extra"},
		{"an upper-case project", "Example-Project:us-central1:example-replica"},
		{"an underscore in the instance's name", "example-project:us-central1:example_replica"},
		{"an empty region", "example-project::example-replica"},
		{"an empty string", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.ExistingDatabaseInstance = pulumi.String(row.value)
			_, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: existingDatabaseInstance")
			requireInputError(t, err, "existingDatabaseInstance")
			if row.value != "" {
				require.NotContains(t, err.Error(), row.value, "the refusal quotes the value")
			}
		})
	}
	args := dispatchArgs()
	args.ExistingDatabaseInstance = pulumi.String(domainScopedConnectionName)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, domainScopedConnectionName, proxyConnectionName(t, m))
}
