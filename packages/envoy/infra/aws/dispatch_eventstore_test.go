package aws_test

import (
	"net/url"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

const (
	exampleSchemaPasswordArn = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/event-store/schema-password-AbCdEf"
	exampleReadPasswordArn   = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/event-store/dispatch-password-AbCdEf"
)

func exampleDispatchEventStore() *envoyaws.DispatchEventStoreArgs {
	return &envoyaws.DispatchEventStoreArgs{
		Url:                     pulumi.String("http://10.0.0.10:8123"),
		SchemaUser:              pulumi.String("legion_schema"),
		SchemaPasswordSecretArn: pulumi.String(exampleSchemaPasswordArn),
		ReadUser:                pulumi.String("legion_dispatch"),
		ReadPasswordSecretArn:   pulumi.String(exampleReadPasswordArn),
	}
}

func eventStoreOf(a *envoyaws.DispatchArgs) *envoyaws.DispatchEventStoreArgs {
	if a.EventStore == nil {
		a.EventStore = exampleDispatchEventStore()
	}
	return a.EventStore
}

func dispatchContainer(t *testing.T, args *envoyaws.DispatchArgs) (env, secrets map[string]string) {
	t.Helper()
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	return dispatchContainerOf(t, children)
}

func dispatchContainerOf(t *testing.T, children map[string]pulumitest.Registration) (env, secrets map[string]string) {
	t.Helper()
	env, secrets = map[string]string{}, map[string]string{}
	for _, c := range containerDefinitions(t, children, "dispatch-task") {
		if c["name"] != "dispatch" {
			continue
		}
		for _, e := range c["environment"].([]any) {
			e := e.(map[string]any)
			env[e["name"].(string)] = e["value"].(string)
		}
		for _, s := range c["secrets"].([]any) {
			s := s.(map[string]any)
			secrets[s["name"].(string)] = s["valueFrom"].(string)
		}
	}
	return env, secrets
}

func constructDispatchFrom(t *testing.T, name string, in map[string]property.Value) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := defaultDispatchMocks(t)
	resp, err := pulumitest.Construct(t, m, dispatchType, name, in, false,
		map[tokens.Package]p.ProviderReference{
			"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
			"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
			"random":  {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
		})
	return m, resp, err
}

func TestConstructGivesDispatchTheEventStoreReadLogin(t *testing.T) {
	in := inputs(t, *seedDispatchArgs(), fromUpstream)
	in["eventStore"] = property.New(property.NewMap(map[string]property.Value{
		"url":                     fromUpstream("http://10.0.0.10:8123"),
		"schemaUser":              fromUpstream("legion_schema"),
		"schemaPasswordSecretArn": fromUpstream(exampleSchemaPasswordArn),
		"readUser":                fromUpstream("legion_dispatch"),
		"readPasswordSecretArn":   fromUpstream(exampleReadPasswordArn),
	}))
	m, _, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	env, secrets := dispatchContainerOf(t, children)
	require.Equal(t, "legion_dispatch", env["DISPATCH_CLICKHOUSE_READ_USER"],
		"without the read user, Dispatch's Legion board says telemetry not configured")
	require.Equal(t, exampleReadPasswordArn, secrets["DISPATCH_CLICKHOUSE_READ_PASSWORD"], "ECS injects the read password from its secret")
	require.NotContains(t, env, "DISPATCH_CLICKHOUSE_READ_PASSWORD", "the read password is no plain value")
	require.Contains(t, inputsOf(t, children, "dispatch-execution-secrets-read")["policy"], `"`+exampleReadPasswordArn+`"`,
		"the execution role reads the read password's secret, which ECS needs to start the task")
}

func TestConstructTakesAnEventStoreWithoutTheReadLogin(t *testing.T) {
	in := inputs(t, *seedDispatchArgs(), fromUpstream)
	in["eventStore"] = property.New(property.NewMap(map[string]property.Value{
		"url":                     fromUpstream("http://10.0.0.10:8123"),
		"schemaUser":              fromUpstream("legion_schema"),
		"schemaPasswordSecretArn": fromUpstream(exampleSchemaPasswordArn),
	}))
	m, _, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err, "envoy-infra v17.3.0 documented this eventStore, so an upgrade takes it unchanged")
	env, secrets := dispatchContainerOf(t, childrenOf(t, m))
	require.Equal(t, "legion_schema", env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, exampleSchemaPasswordArn, secrets["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
	for _, name := range []string{"DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
		require.NotContains(t, env, name, "without a read user Dispatch says telemetry not configured")
		require.NotContains(t, secrets, name)
	}
}

func TestDispatchEventStoreReachesTheContainer(t *testing.T) {
	args := minimalDispatchArgs()
	args.EventStore = exampleDispatchEventStore()
	env, secrets := dispatchContainer(t, args)
	require.Equal(t, "http://10.0.0.10:8123", env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, "legion_schema", env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, exampleSchemaPasswordArn, secrets["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
	require.Equal(t, "legion_dispatch", env["DISPATCH_CLICKHOUSE_READ_USER"])
	require.Equal(t, exampleReadPasswordArn, secrets["DISPATCH_CLICKHOUSE_READ_PASSWORD"])
	for _, password := range []string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
		require.NotContains(t, env, password, "the password is no plain value")
	}

	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	for _, arn := range []string{exampleSchemaPasswordArn, exampleReadPasswordArn} {
		require.Contains(t, inputsOf(t, children, "dispatch-execution-secrets-read")["policy"], `"`+arn+`"`)
	}
}

func TestDispatchWithoutAnEventStoreRendersNoneOfItsSettings(t *testing.T) {
	env, secrets := dispatchContainer(t, minimalDispatchArgs())
	for _, name := range []string{"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
		require.NotContains(t, env, name)
		require.NotContains(t, secrets, name)
	}
}

func TestDispatchEventStoreRefusesAMissingField(t *testing.T) {
	for _, row := range []struct {
		input  string
		mutate func(*envoyaws.DispatchEventStoreArgs)
	}{
		{"eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = nil }},
		{"eventStore.schemaUser", func(e *envoyaws.DispatchEventStoreArgs) { e.SchemaUser = nil }},
		{"eventStore.schemaPasswordSecretArn", func(e *envoyaws.DispatchEventStoreArgs) { e.SchemaPasswordSecretArn = nil }},
	} {
		t.Run(row.input, func(t *testing.T) {
			args := minimalDispatchArgs()
			args.EventStore = exampleDispatchEventStore()
			row.mutate(args.EventStore)
			_, err := runDefaultDispatch(t, args)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.input, refused.Input)
		})
	}
}

func TestDispatchEventStoreReadLoginIsAPair(t *testing.T) {
	const tail = ": Dispatch reads the store's views as eventStore.readUser with the password in eventStore.readPasswordSecretArn; set both, or neither, and Dispatch reads none of them and says telemetry not configured"
	for _, row := range []struct {
		name, missing string
		mutate        func(*envoyaws.DispatchEventStoreArgs)
		want          string
	}{
		{"the read user alone", "eventStore.readPasswordSecretArn", func(e *envoyaws.DispatchEventStoreArgs) { e.ReadPasswordSecretArn = nil },
			"eventStore.readPasswordSecretArn is required with eventStore.readUser" + tail},
		{"the read password secret alone", "eventStore.readUser", func(e *envoyaws.DispatchEventStoreArgs) { e.ReadUser = nil },
			"eventStore.readUser is required with eventStore.readPasswordSecretArn" + tail},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			args.EventStore = exampleDispatchEventStore()
			row.mutate(args.EventStore)
			_, err := runDefaultDispatch(t, args)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.missing, refused.Input)
			require.ErrorContains(t, err, row.want)
		})
	}
	t.Run("neither", func(t *testing.T) {
		args := minimalDispatchArgs()
		args.EventStore = exampleDispatchEventStore()
		args.EventStore.ReadUser, args.EventStore.ReadPasswordSecretArn = nil, nil
		children, err := runDefaultDispatch(t, args)
		require.NoError(t, err, "an eventStore of url, schemaUser and schemaPasswordSecretArn alone, as envoy-infra v17.3.0 took, still applies")
		env, secrets := dispatchContainerOf(t, children)
		require.Equal(t, "legion_schema", env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
		require.Equal(t, exampleSchemaPasswordArn, secrets["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
		for _, name := range []string{"DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
			require.NotContains(t, env, name, "without a read user Dispatch says telemetry not configured")
			require.NotContains(t, secrets, name)
		}
		policy := inputsOf(t, children, "dispatch-execution-secrets-read")["policy"]
		require.Contains(t, policy, `"`+exampleSchemaPasswordArn+`"`)
		require.NotContains(t, policy, exampleReadPasswordArn)
	})
	t.Run("both", func(t *testing.T) {
		args := minimalDispatchArgs()
		args.EventStore = exampleDispatchEventStore()
		env, secrets := dispatchContainer(t, args)
		require.Equal(t, "legion_dispatch", env["DISPATCH_CLICKHOUSE_READ_USER"])
		require.Equal(t, exampleReadPasswordArn, secrets["DISPATCH_CLICKHOUSE_READ_PASSWORD"])
	})
}

func TestDispatchEventStoreRefusesWhatDispatchsBootRefuses(t *testing.T) {
	for _, row := range []struct {
		name, input string
		mutate      func(*envoyaws.DispatchEventStoreArgs)
	}{
		{"a url with no scheme", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = pulumi.String("10.0.0.10:8123") }},
		{"a url of another scheme", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = pulumi.String("tcp://10.0.0.10:9000") }},
		{"a url with a password", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) {
			withPassword := url.URL{Scheme: "http", User: url.UserPassword("legion_schema", "example"), Host: "10.0.0.10:8123"}
			e.Url = pulumi.String(withPassword.String())
		}},
		{"a url with a query", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = pulumi.String("http://10.0.0.10:8123/?user=x") }},
		{"a blank schema user", "eventStore.schemaUser", func(e *envoyaws.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String(" ") }},
		{"a schema user with a space", "eventStore.schemaUser", func(e *envoyaws.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String("legion schema") }},
		{"a blank read user", "eventStore.readUser", func(e *envoyaws.DispatchEventStoreArgs) { e.ReadUser = pulumi.String(" ") }},
		{"a read user with a control character", "eventStore.readUser", func(e *envoyaws.DispatchEventStoreArgs) { e.ReadUser = pulumi.String("legion\x00dispatch") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			args.EventStore = exampleDispatchEventStore()
			row.mutate(args.EventStore)
			_, err := runDefaultDispatch(t, args)
			require.ErrorContains(t, err, "envoy-infra:aws:Dispatch dispatch: "+row.input+" ")
			require.NotContains(t, err.Error(), "example@", "the URL is never quoted")
		})
	}
}
