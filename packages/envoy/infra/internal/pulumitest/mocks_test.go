package pulumitest

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
)

// Mocks records each registration as given and answers with the inputs as state, less any that is
// unknown, plus what Computed adds, and the id Computed returns or <name>-id.
func TestMocksRecordsAndAnswersAsTheProviderWould(t *testing.T) {
	const thing, other = "example:index:Thing", "example:index:Other"
	m := &Mocks{Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		if args.TypeToken != thing {
			return "", nil
		}
		return "arn:example:" + args.Name, resource.PropertyMap{"arn": resource.NewProperty("arn:example:" + args.Name)}
	}}
	inputs := resource.PropertyMap{
		"known":       resource.NewProperty("a"),
		"later":       resource.MakeComputed(resource.NewProperty("")),
		"secretLater": resource.MakeSecret(resource.MakeComputed(resource.NewProperty(""))),
		"secret":      resource.MakeSecret(resource.NewProperty("example-secret")),
	}

	id, state, err := m.NewResource(pulumi.MockResourceArgs{TypeToken: thing, Name: "a", Inputs: inputs})
	require.NoError(t, err)
	require.Equal(t, "arn:example:a", id)
	require.Equal(t, resource.PropertyMap{
		"known":  resource.NewProperty("a"),
		"secret": resource.MakeSecret(resource.NewProperty("example-secret")),
		"arn":    resource.NewProperty("arn:example:a"),
	}, state, "unknown inputs are left out: preview reads a missing output as unknown")

	id, state, err = m.NewResource(pulumi.MockResourceArgs{TypeToken: other, Name: "b", Inputs: resource.PropertyMap{"known": resource.NewProperty("b")}})
	require.NoError(t, err)
	require.Equal(t, "b-id", id)
	require.Equal(t, resource.PropertyMap{"known": resource.NewProperty("b")}, state)

	require.Equal(t, []string{thing, other}, m.Types())
	all := m.Registrations()
	require.Len(t, all, 2)
	require.Equal(t, []string{"a", "b"}, []string{all[0].Name, all[1].Name}, "every registration, in order")
	all[0].Name = "changed"
	require.Equal(t, "a", m.Registrations()[0].Name, "the list is a copy")
	a := m.One(t, thing)
	require.Equal(t, "a", a.Name)
	require.Equal(t, inputs, a.Inputs, "a registration's inputs are recorded as given, unknowns included")

	args := resource.PropertyMap{"x": resource.NewProperty("y")}
	result, err := m.Call(pulumi.MockCallArgs{Token: "example:index:fn", Args: args})
	require.NoError(t, err)
	require.Equal(t, args, result, "a call answers with its arguments")
}

// Without Computed, a resource's state is its known inputs and its id <name>-id.
func TestMocksWithoutComputed(t *testing.T) {
	m := &Mocks{}
	id, state, err := m.NewResource(pulumi.MockResourceArgs{TypeToken: "example:index:Thing", Name: "a", Inputs: resource.PropertyMap{"known": resource.NewProperty("a")}})
	require.NoError(t, err)
	require.Equal(t, "a-id", id)
	require.Equal(t, resource.PropertyMap{"known": resource.NewProperty("a")}, state)
}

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
