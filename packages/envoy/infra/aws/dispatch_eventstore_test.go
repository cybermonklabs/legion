package aws_test

import (
	"net/url"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
)

const exampleSchemaPasswordArn = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/event-store/schema-password-AbCdEf"

// exampleDispatchEventStore is an event store as aws:EventStore's outputs give it.
func exampleDispatchEventStore() *envoyaws.DispatchEventStoreArgs {
	return &envoyaws.DispatchEventStoreArgs{
		Url:                     pulumi.String("http://10.0.0.10:8123"),
		SchemaUser:              pulumi.String("legion_schema"),
		SchemaPasswordSecretArn: pulumi.String(exampleSchemaPasswordArn),
	}
}

// eventStoreOf is a's eventStore, the example's when a has none, for a seed row to set one field of.
func eventStoreOf(a *envoyaws.DispatchArgs) *envoyaws.DispatchEventStoreArgs {
	if a.EventStore == nil {
		a.EventStore = exampleDispatchEventStore()
	}
	return a.EventStore
}

// dispatchContainer is Dispatch's own container of its task: its environment and its secrets, each
// by name.
func dispatchContainer(t *testing.T, args *envoyaws.DispatchArgs) (env, secrets map[string]string) {
	t.Helper()
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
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

// With eventStore Dispatch's container reaches the store as its boot reads it: the URL and the
// schema user as values, and the password injected from its secret, which the execution role may
// read, or ECS cannot start the task.
func TestDispatchEventStoreReachesTheContainer(t *testing.T) {
	args := minimalDispatchArgs()
	args.EventStore = exampleDispatchEventStore()
	env, secrets := dispatchContainer(t, args)
	require.Equal(t, "http://10.0.0.10:8123", env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, "legion_schema", env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, exampleSchemaPasswordArn, secrets["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
	require.NotContains(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "the password is no plain value")

	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	require.Contains(t, inputsOf(t, children, "dispatch-execution-secrets-read")["policy"], `"`+exampleSchemaPasswordArn+`"`)
}

// Without eventStore Dispatch runs without the store, as before: none of its settings is rendered.
func TestDispatchWithoutAnEventStoreRendersNoneOfItsSettings(t *testing.T) {
	env, secrets := dispatchContainer(t, minimalDispatchArgs())
	for _, name := range []string{"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"} {
		require.NotContains(t, env, name)
		require.NotContains(t, secrets, name)
	}
}

// Each of eventStore's fields is required with it, refused before anything is registered.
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

// A URL or a schema user Dispatch's boot refuses is refused once it resolves, naming the input, so
// the update stops before the task definition rather than every task failing as it starts.
func TestDispatchEventStoreRefusesWhatDispatchsBootRefuses(t *testing.T) {
	for _, row := range []struct {
		name, input string
		mutate      func(*envoyaws.DispatchEventStoreArgs)
	}{
		{"a url with no scheme", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = pulumi.String("10.0.0.10:8123") }},
		{"a url of another scheme", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = pulumi.String("tcp://10.0.0.10:9000") }},
		// A password in the URL would sit in the task definition's plain environment.
		{"a url with a password", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) {
			withPassword := url.URL{Scheme: "http", User: url.UserPassword("legion_schema", "example"), Host: "10.0.0.10:8123"}
			e.Url = pulumi.String(withPassword.String())
		}},
		{"a url with a query", "eventStore.url", func(e *envoyaws.DispatchEventStoreArgs) { e.Url = pulumi.String("http://10.0.0.10:8123/?user=x") }},
		{"a blank schema user", "eventStore.schemaUser", func(e *envoyaws.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String(" ") }},
		{"a schema user with a space", "eventStore.schemaUser", func(e *envoyaws.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String("legion schema") }},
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
