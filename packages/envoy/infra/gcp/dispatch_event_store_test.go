package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The event store as gcp:EventStore's outputs give it: its ClickHouse's HTTP interface in its own
// namespace, the schema login and that login's password.
const (
	eventStoreURL      = "http://event-store.event-store.svc.cluster.local:8123"
	eventStoreUser     = "legion_schema"
	eventStorePassword = "example-schema-password-not-a-secret"
)

// setEventStore sets eventStore to the store above.
func setEventStore(a *gcp.DispatchArgs) {
	a.EventStore = &gcp.DispatchEventStoreArgs{
		Url: pulumi.String(eventStoreURL), SchemaUser: pulumi.String(eventStoreUser), SchemaPassword: pulumi.String(eventStorePassword),
	}
}

// dispatchSecretKeys are the keys the Secret <hostname>-dispatch holds for dispatchArgs.
var dispatchSecretKeys = []string{
	"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY", "DISPATCH_SIGNIN_CLIENT_SECRET",
}

// dispatchEventStoreGolden is the app's pod with eventStore set (setEventStore).
const dispatchEventStoreGolden = "dispatch-pod-with-event-store.golden"

// The app's pod gains exactly the three settings Dispatch reads the store by, after every variable
// it renders without them: the URL and the user as values, and the password from the key of that
// name of <hostname>-dispatch.
func TestDispatchPodWithEventStoreMatchesGolden(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setEventStore(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	requirePodGolden(t, m, "example-dispatch", dispatchEventStoreGolden)
}

// With eventStore the Secret <hostname>-dispatch holds the schema password beside its other keys,
// as a secret; the app's container reads it from there and takes the URL and the user as values;
// no other workload reads any of the three; and the component registers no resource it does not
// register without the input, since the store is the deployment's own.
func TestDispatchEventStoreRendersItsThreeSettings(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setEventStore(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)

	env := appEnv(t, m)
	require.Equal(t, eventStoreURL, env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, eventStoreUser, env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"}, env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])

	data := dispatchSecretData(t, m)
	require.ElementsMatch(t, append(slices.Clone(dispatchSecretKeys), "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"), secretDataKeys(data))
	require.Equal(t, eventStorePassword, unwrappedProperty(data["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"]).StringValue())
	for _, r := range m.Registrations() {
		for _, s := range plainStrings(resource.NewProperty(r.Inputs)) {
			require.NotContains(t, s, eventStorePassword, "%s %s holds the password outside a secret", r.Type, r.Name)
		}
	}
	for _, deployment := range registrationsOf(m, deploymentType) {
		if deployment.Name == "example-dispatch" {
			continue
		}
		for _, s := range allStrings(resource.NewProperty(deployment.Inputs)) {
			require.NotContains(t, s, "CLICKHOUSE", "%s reads a setting of the store", deployment.Name)
		}
	}
	require.Equal(t, readGolden(t, "dispatch-registrations.golden"), dispatchRegistrations(m))
}

// With roles, only an entry whose roles include worker, which runs the job that applies the schema,
// reads the store: its container gets the three settings, and an entry without worker gets none,
// the schema password least of all.
func TestOnlyARolesEntryThatRunsWorkerReadsTheEventStore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entries []gcp.DispatchRoleArgs
		readers []string
	}{
		{"api and worker apart", dispatchRoleArgs().Roles, []string{roleDispatchWorker}},
		{"one entry runs all three", []gcp.DispatchRoleArgs{{Name: roleDispatchName, Roles: []string{"api", "rooms", "worker"}, Replicas: pulumi.IntRef(2)}}, []string{roleDispatchName}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchRoleArgs()
			args.Roles = row.entries
			setEventStore(args)
			m := renderDispatchRoles(t, args)
			for _, entry := range row.entries {
				env := dispatchRoleEnv(t, m, entry.Name)
				if slices.Contains(row.readers, entry.Name) {
					require.Equal(t, eventStoreURL, env["DISPATCH_CLICKHOUSE_URL"], entry.Name)
					require.Equal(t, eventStoreUser, env["DISPATCH_CLICKHOUSE_SCHEMA_USER"], entry.Name)
					require.Equal(t, map[string]any{"name": roleDispatchName + "-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"}, env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"], entry.Name)
					continue
				}
				for name := range env {
					require.NotContains(t, name, "CLICKHOUSE", "%s (roles %v) reads a setting of the store", entry.Name, entry.Roles)
				}
			}
		})
	}
}

// Unset, nothing of the store renders: the Secret keeps the keys it always held, and the app's
// container reads no ClickHouse setting (TestDispatchPodMatchesGolden pins the pod whole).
func TestDispatchRendersNoEventStoreUnset(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	require.ElementsMatch(t, dispatchSecretKeys, secretDataKeys(dispatchSecretData(t, m)))
	for name := range appEnv(t, m) {
		require.NotContains(t, name, "CLICKHOUSE")
	}
}

// eventStore set takes all three of its inputs: the resolver refuses it with any missing, naming
// that one, before anything registers.
func TestDispatchRefusesAnEventStoreMissingAnInput(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input string
		edit  func(*gcp.DispatchEventStoreArgs)
		want  string
	}{
		{"eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = nil },
			"eventStore.url is required when eventStore is set: it is the HTTP interface of the ClickHouse Dispatch applies the event schema to"},
		{"eventStore.schemaUser", func(e *gcp.DispatchEventStoreArgs) { e.SchemaUser = nil },
			"eventStore.schemaUser is required when eventStore is set: it is the ClickHouse user the event schema's migrations run as"},
		{"eventStore.schemaPassword", func(e *gcp.DispatchEventStoreArgs) { e.SchemaPassword = nil },
			"eventStore.schemaPassword is required when eventStore is set: it is the password of eventStore.schemaUser, the empty string for a user with none"},
	} {
		t.Run(row.input, func(t *testing.T) {
			args := dispatchArgs()
			setEventStore(args)
			row.edit(args.EventStore)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
			m, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"nothing registered beyond the test's providers")
		})
	}
}

// Each value is judged once it resolves, as Dispatch's boot judges its setting, so a value
// Dispatch would refuse at start fails the update instead, naming the input. A URL refusal never
// quotes the URL, which could carry a password, and a password refusal never quotes the password.
func TestDispatchRefusesAnEventStoreValueDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	lower := strings.ToLower(seed)
	const (
		notURL  = "eventStore.url must be an absolute http(s) URL, such as http://<name>.<namespace>.svc.cluster.local:8123, as Dispatch requires of DISPATCH_CLICKHOUSE_URL (not echoed)"
		credURL = "eventStore.url must carry no user, password, query or fragment: Dispatch refuses DISPATCH_CLICKHOUSE_URL holding one, and it renders as a plain environment variable (not echoed)"
		noUser  = "eventStore.schemaUser is blank: Dispatch refuses DISPATCH_CLICKHOUSE_SCHEMA_USER blank beside DISPATCH_CLICKHOUSE_URL, since the event schema's migrations run as that user"
	)
	for _, row := range []struct {
		name, input string
		edit        func(*gcp.DispatchEventStoreArgs)
		want        string
	}{
		{"a blank URL", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = pulumi.String(" ") }, notURL},
		{"a URL with no scheme", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String("event-store.event-store.svc.cluster.local:8123")
		}, notURL},
		{"a URL of the native protocol", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String("tcp://event-store.event-store.svc.cluster.local:9000")
		}, notURL},
		{"a URL with no host", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = pulumi.String("http:///events") }, notURL},
		{"a URL that does not parse", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = pulumi.String("http://event store:8123") }, notURL},
		{"a URL with a user and password", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String("http://legion_schema:example-pass-not-a-secret@event-store.event-store.svc.cluster.local:8123")
		}, credURL},
		{"a URL with a user alone", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String("http://legion_schema@event-store.event-store.svc.cluster.local:8123")
		}, credURL},
		{"a URL whose credential holds a slash", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String("http://legion/schema:example-pass@event-store.event-store.svc.cluster.local:8123")
		}, credURL},
		{"a URL with a query", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String(eventStoreURL + "/?password=example-pass")
		}, credURL},
		{"a URL with an empty query", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = pulumi.String(eventStoreURL + "?") }, credURL},
		{"a URL with a fragment", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = pulumi.String(eventStoreURL + "#example-pass") }, credURL},
		{"a URL with an empty fragment", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) { e.Url = pulumi.String(eventStoreURL + "#") }, credURL},
		{"a seed inside the URL", "eventStore.url", func(e *gcp.DispatchEventStoreArgs) {
			e.Url = pulumi.String("http://" + lower + ".event-store.svc.cluster.local:8123")
		}, "eventStore.url holds an nkey seed (not echoed)"},
		{"an empty user", "eventStore.schemaUser", func(e *gcp.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String("") }, noUser},
		{"a whitespace user", "eventStore.schemaUser", func(e *gcp.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String(" \t") }, noUser},
		{"a seed as the user", "eventStore.schemaUser", func(e *gcp.DispatchEventStoreArgs) { e.SchemaUser = pulumi.String(seed) },
			"eventStore.schemaUser holds an nkey seed (not echoed)"},
		{"a lowercase seed as the password", "eventStore.schemaPassword", func(e *gcp.DispatchEventStoreArgs) { e.SchemaPassword = pulumi.String(lower) },
			"eventStore.schemaPassword holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			setEventStore(args)
			row.edit(args.EventStore)
			_, err := gcp.ResolveDispatch(args)
			require.NoError(t, err, "the resolver judges no value of an Input")
			m, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			requireInputError(t, err, row.input)
			require.NotContains(t, err.Error(), "example-pass")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			for _, r := range m.Registrations() {
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, s, "example-pass", "%s %s holds the refused value", r.Type, r.Name)
					require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
				}
			}
		})
	}
}

// What Dispatch's boot takes, the component takes as given: an https URL, a path under the
// server, a trailing slash and surrounding space, which Dispatch trims.
func TestDispatchTakesEveryEventStoreURLDispatchTakes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"an https URL", "https://event-store.example.com"},
		{"a URL with a path", "http://event-store.event-store.svc.cluster.local:8123/clickhouse"},
		{"a URL with a trailing slash", eventStoreURL + "/"},
		{"a URL in surrounding space", " " + eventStoreURL + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			value := row.value
			args := dispatchArgs()
			setEventStore(args)
			args.EventStore.Url = pulumi.String(value)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, value, appEnv(t, m)["DISPATCH_CLICKHOUSE_URL"])
		})
	}
}

// Dispatch's boot reads DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD trimmed and takes an empty one as a
// schema user with no password, so the component takes an empty or blank schemaPassword too: the
// Secret holds it as given, and the app reads it from there.
func TestDispatchTakesEveryEventStorePasswordDispatchTakes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"an empty password", ""},
		{"a whitespace password", " \n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			setEventStore(args)
			args.EventStore.SchemaPassword = pulumi.String(row.value)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, row.value, unwrappedProperty(dispatchSecretData(t, m)["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"]).StringValue())
			require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
				appEnv(t, m)["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
		})
	}
}

// eventStoreConstructInput is eventStore as a consumer's program sends it, each field the output of
// the store it declares (upstream), the password a secret.
func eventStoreConstructInput(url, user, password property.Value) property.Value {
	deps := []resource.URN{upstream}
	return property.New(property.NewMap(map[string]property.Value{
		"url":            url.WithDependencies(deps),
		"schemaUser":     user.WithDependencies(deps),
		"schemaPassword": password.WithSecret(true).WithDependencies(deps),
	}))
}

// The three fields are Inputs a consumer takes from the store's outputs (gcp:EventStore's httpUrl,
// schemaUser and schemaPassword): Construct takes them from another resource, the app's container
// carries the URL and the user, the Secret holds the password as a secret, and the Secret and the
// app's Deployment wait for the resource the values came from. No child and no output holds the
// password outside a secret.
func TestConstructTakesTheEventStoreFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["eventStore"] = eventStoreConstructInput(property.New(eventStoreURL), property.New(eventStoreUser), property.New(eventStorePassword))
	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)

	env := appEnv(t, m)
	require.Equal(t, eventStoreURL, env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, eventStoreUser, env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"}, env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
	secret := m.Named(t, "kubernetes:core/v1:Secret", "example-dispatch-dispatch")
	require.Equal(t, eventStorePassword, unwrappedProperty(dispatchSecretData(t, m)["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"]).StringValue())
	require.Contains(t, secret.RPC.GetDependencies(), string(upstream), "the Secret holding the password waits for the resource it came from")
	require.Contains(t, m.Named(t, deploymentType, "example-dispatch").RPC.GetDependencies(), string(upstream),
		"the app's Deployment, whose container carries the URL and the user, waits for the resource they came from")
	for _, r := range m.Registrations() {
		for _, s := range plainStrings(resource.NewProperty(r.Inputs)) {
			require.NotContains(t, s, eventStorePassword, "%s %s holds the password outside a secret", r.Type, r.Name)
		}
	}
	for _, s := range plainStrings(resource.NewProperty(resource.ToResourcePropertyMap(response.State))) {
		require.NotContains(t, s, eventStorePassword, "an output holds the password outside a secret")
	}
}

// An empty or blank schemaPassword, as the store's secret output for a schema user with no
// password, passes Construct as it passes Dispatch's boot: the Secret holds it as given and waits
// for the resource it came from.
func TestConstructTakesAnEmptyEventStorePassword(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"an empty password", ""},
		{"a whitespace password", " \t\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["eventStore"] = eventStoreConstructInput(property.New(eventStoreURL), property.New(eventStoreUser), property.New(row.value))
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			require.Equal(t, row.value, unwrappedProperty(dispatchSecretData(t, m)["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"]).StringValue())
			require.Contains(t, m.Named(t, "kubernetes:core/v1:Secret", "example-dispatch-dispatch").RPC.GetDependencies(), string(upstream),
				"the Secret holding the password waits for the resource it came from")
			require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
				appEnv(t, m)["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
		})
	}
}

// In a preview the store's outputs are unknown while the store is made in the same update: the
// resolver judges eventStore by its fields being set, so the component previews, the URL and the
// user rendered unknown, and judges their values at the update.
func TestConstructAcceptsAnUnknownEventStoreUnderPreview(t *testing.T) {
	t.Parallel()
	preview := newMocks()
	preview.Preview = true
	inputs := dispatchConstructBaseInputs()
	unknown := property.New(property.Computed)
	inputs["eventStore"] = eventStoreConstructInput(unknown, unknown, unknown)
	_, err := constructDispatchOnMocks(t, preview, inputs)
	require.NoError(t, err)
	env := appEnv(t, preview)
	require.Equal(t, "<unknown>", env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, "<unknown>", env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"}, env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
}

// A seed in any field, as the store's output, is refused once it resolves, naming the field's path
// and never the value, and no child holds it, plainly or as a secret.
func TestConstructRefusesASeedInTheEventStore(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	lower := strings.ToLower(seed)
	url, user, password := property.New(eventStoreURL), property.New(eventStoreUser), property.New(eventStorePassword)
	for _, row := range []struct {
		input string
		value property.Value
	}{
		{"eventStore.url", eventStoreConstructInput(property.New("http://"+lower+".event-store.svc.cluster.local:8123"), user, password)},
		{"eventStore.schemaUser", eventStoreConstructInput(url, property.New(seed), password)},
		{"eventStore.schemaPassword", eventStoreConstructInput(url, user, property.New(lower))},
	} {
		t.Run(row.input, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["eventStore"] = row.value
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.input+" holds an nkey seed (not echoed)")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			for _, r := range m.Registrations() {
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
				}
			}
		})
	}
}
