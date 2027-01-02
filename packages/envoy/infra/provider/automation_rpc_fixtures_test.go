package provider_test

import (
	"testing"

	"github.com/blang/semver"
	"github.com/pulumi/pulumi-go-provider/integration"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/provider"
)

const censusGateURN resource.URN = "urn:pulumi:test::census-contract::envoy-infra:index:CensusGate::drop-members"

func censusServer(t *testing.T) integration.Server {
	t.Helper()
	prov, err := provider.New()
	require.NoError(t, err)
	server, err := integration.NewServer(t.Context(), "envoy-infra", semver.MustParse("0.0.1"), integration.WithProvider(prov))
	require.NoError(t, err)
	return server
}

func censusStrings(values ...string) property.Value {
	items := make([]property.Value, len(values))
	for index, value := range values {
		items[index] = property.New(value)
	}
	return property.New(property.NewArray(items))
}

func censusOutputInputs(output string) property.Map {
	return property.NewMap(map[string]property.Value{
		"source": property.New("output"), "dropKinds": censusStrings("daemon"), "dropUsers": censusStrings("members", "dispatch"),
		"censusOutput": property.New(output), "runId": property.New("9007199254740993"),
		"attempt": property.New("2"), "commit": property.New(censusCommit),
	})
}

func censusState(inputs property.Map) property.Map {
	return inputs.Delete("censusOutput")
}

func assertCensusState(t *testing.T, state property.Map) {
	t.Helper()
	for _, key := range []string{"reading", "censusOutput", "token", "idToken", "accessToken"} {
		_, found := state.GetOk(key)
		require.False(t, found, "output contains %s", key)
	}
	if live := state.Get("live"); live.IsMap() {
		require.True(t, live.Secret() || live.AsMap().Get("kubeconfig").Secret(), "kubeconfig lost secret marking")
	}
}
