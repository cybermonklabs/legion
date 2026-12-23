package pulumitest

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
)

// A provider's state holds the version its registration requests, as the engine records it, or
// the version ProviderVersions lists for its package, "" for none.
func TestMocksRecordAProvidersVersion(t *testing.T) {
	register := func(m *Mocks, typ, version string) resource.PropertyMap {
		t.Helper()
		_, state, err := m.NewResource(pulumi.MockResourceArgs{
			TypeToken: typ, Name: "p", Custom: true,
			RegisterRPC: &pulumirpc.RegisterResourceRequest{Type: typ, Name: "p", Version: version},
		})
		require.NoError(t, err)
		return state
	}
	require.Equal(t, resource.PropertyMap{"version": resource.NewProperty("7.50.0")},
		register(&Mocks{}, "pulumi:providers:aws", "7.50.0"))
	require.Equal(t, resource.PropertyMap{}, register(&Mocks{}, "pulumi:providers:aws", ""))
	require.Equal(t, resource.PropertyMap{}, register(&Mocks{}, "example:index:Thing", "1.0.0"),
		"only a provider's state holds a version")
	listed := &Mocks{ProviderVersions: map[string]string{"aws": "7.50.0-example.1", "random": ""}}
	require.Equal(t, resource.PropertyMap{"version": resource.NewProperty("7.50.0-example.1")},
		register(listed, "pulumi:providers:aws", "7.50.0"))
	require.Equal(t, resource.PropertyMap{}, register(listed, "pulumi:providers:random", "4.0.0"))
	require.Equal(t, resource.PropertyMap{"version": resource.NewProperty("6.0.0")},
		register(listed, "pulumi:providers:gcp", "6.0.0"))
}

// A Construct reads back the state of each provider reference it is given: ProviderVersions's
// version for a listed package, and the call's answer as before for any other.
func TestMocksAnswerAProviderReferenceRead(t *testing.T) {
	const awsURN = "urn:pulumi:s::p::pulumi:providers:aws::example-aws"
	const randomURN = "urn:pulumi:s::p::pulumi:providers:random::example-random"
	const gcpURN = "urn:pulumi:s::p::pulumi:providers:gcp::example-gcp"
	read := func(m *Mocks, urn string) resource.PropertyMap {
		t.Helper()
		result, err := m.Call(pulumi.MockCallArgs{Token: "pulumi:pulumi:getResource", Args: resource.PropertyMap{"urn": resource.NewProperty(urn)}})
		require.NoError(t, err)
		return result
	}
	m := &Mocks{ProviderVersions: map[string]string{"aws": "7.50.0-example.1", "random": ""}}
	require.Equal(t, resource.PropertyMap{
		"urn":   resource.NewProperty(awsURN),
		"state": resource.NewProperty(resource.PropertyMap{"version": resource.NewProperty("7.50.0-example.1")}),
	}, read(m, awsURN))
	require.Equal(t, resource.PropertyMap{
		"urn":   resource.NewProperty(randomURN),
		"state": resource.NewProperty(resource.PropertyMap{}),
	}, read(m, randomURN))
	require.Equal(t, resource.PropertyMap{"urn": resource.NewProperty(gcpURN)}, read(m, gcpURN))
	answered := &Mocks{CallResult: func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		return resource.PropertyMap{"answered": resource.NewProperty(true)}, nil
	}}
	require.Equal(t, resource.PropertyMap{"answered": resource.NewProperty(true)}, read(answered, awsURN))
}
func TestPlain(t *testing.T) {
	v, secret := Plain(resource.MakeSecret(resource.NewProperty("example-secret")))
	require.True(t, secret)
	require.Equal(t, resource.NewProperty("example-secret"), v)
	v, secret = Plain(resource.NewProperty("a"))
	require.False(t, secret)
	require.Equal(t, resource.NewProperty("a"), v)
}
