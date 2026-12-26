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

const (
	eventStoreURL          = "http://event-store.event-store.svc.cluster.local:8123"
	eventStoreUser         = "legion_schema"
	eventStorePassword     = "example-schema-password-not-a-secret"
	eventStoreReadUser     = "legion_dispatch"
	eventStoreReadPassword = "example-read-password-not-a-secret"
)

func setEventStore(a *gcp.DispatchArgs) {
	a.EventStore = &gcp.DispatchEventStoreArgs{
		Url: pulumi.String(eventStoreURL), SchemaUser: pulumi.String(eventStoreUser), SchemaPassword: pulumi.String(eventStorePassword),
		ReadUser: pulumi.String(eventStoreReadUser), ReadPassword: pulumi.String(eventStoreReadPassword),
	}
}

var dispatchSecretKeys = []string{
	"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY", "DISPATCH_SIGNIN_CLIENT_SECRET",
}

const dispatchEventStoreGolden = "dispatch-pod-with-event-store.golden"

func TestDispatchPodWithEventStoreMatchesGolden(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setEventStore(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	requirePodGolden(t, m, "example-dispatch", dispatchEventStoreGolden)
}

func TestDispatchEventStoreRendersItsFiveSettings(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setEventStore(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)

	env := appEnv(t, m)
	require.Equal(t, eventStoreURL, env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, eventStoreUser, env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"}, env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
	require.Equal(t, eventStoreReadUser, env["DISPATCH_CLICKHOUSE_READ_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_READ_PASSWORD"}, env["DISPATCH_CLICKHOUSE_READ_PASSWORD"])

	data := dispatchSecretData(t, m)
	require.ElementsMatch(t, append(slices.Clone(dispatchSecretKeys), "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_PASSWORD"), secretDataKeys(data))
	require.Equal(t, eventStorePassword, unwrappedProperty(data["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"]).StringValue())
	require.Equal(t, eventStoreReadPassword, unwrappedProperty(data["DISPATCH_CLICKHOUSE_READ_PASSWORD"]).StringValue())
	for _, r := range m.Registrations() {
		for _, s := range plainStrings(resource.NewProperty(r.Inputs)) {
			for _, password := range []string{eventStorePassword, eventStoreReadPassword} {
				require.NotContains(t, s, password, "%s %s holds a password outside a secret", r.Type, r.Name)
			}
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

func TestDispatchEventStoreSettingsFollowEachRoleEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		entries  []gcp.DispatchRoleArgs
		without  map[string][]string
		withRead map[string][]string
	}{
		{"split", dispatchRoleArgs().Roles,
			map[string][]string{
				roleDispatchName:   {},
				roleDispatchWorker: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
			},
			map[string][]string{
				roleDispatchName:   {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"},
				roleDispatchWorker: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"},
			}},
		{"combined", []gcp.DispatchRoleArgs{{Name: roleDispatchName, Roles: []string{"api", "rooms", "worker"}, Replicas: pulumi.IntRef(2)}},
			map[string][]string{
				roleDispatchName: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
			},
			map[string][]string{
				roleDispatchName: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"},
			}},
		{"all", []gcp.DispatchRoleArgs{{Name: roleDispatchName, Roles: []string{"all"}, Replicas: pulumi.IntRef(2)}},
			map[string][]string{
				roleDispatchName: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
			},
			map[string][]string{
				roleDispatchName: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"},
			}},
		{"unset", nil,
			map[string][]string{
				roleDispatchName: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
			},
			map[string][]string{
				roleDispatchName: {"DISPATCH_CLICKHOUSE_URL", "DISPATCH_CLICKHOUSE_SCHEMA_USER", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_USER", "DISPATCH_CLICKHOUSE_READ_PASSWORD"},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, readLogin := range []bool{false, true} {
				name := "without read login"
				if readLogin {
					name = "with read login"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					args := dispatchRoleArgs()
					args.Roles = row.entries
					args.MigrateStep = true
					setEventStore(args)
					if !readLogin {
						args.EventStore.ReadUser, args.EventStore.ReadPassword = nil, nil
					}
					m := renderDispatchRoles(t, args)
					values := map[string]any{
						"DISPATCH_CLICKHOUSE_URL":             eventStoreURL,
						"DISPATCH_CLICKHOUSE_SCHEMA_USER":     eventStoreUser,
						"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": map[string]any{"name": roleDispatchName + "-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"},
						"DISPATCH_CLICKHOUSE_READ_USER":       eventStoreReadUser,
						"DISPATCH_CLICKHOUSE_READ_PASSWORD":   map[string]any{"name": roleDispatchName + "-dispatch", "key": "DISPATCH_CLICKHOUSE_READ_PASSWORD"},
					}
					settingsByEntry := row.without
					if readLogin {
						settingsByEntry = row.withRead
					}
					for entry, settings := range settingsByEntry {
						want := map[string]any{}
						for _, setting := range settings {
							want[setting] = values[setting]
						}
						container := podContainer(t, deploymentPodTemplate(t, m, entry), "envoy-dispatch")
						env := containerEnv(t, container)
						got := map[string]any{}
						var names []string
						for _, value := range container["env"].([]any) {
							name := value.(map[string]any)["name"].(string)
							if strings.HasPrefix(name, "DISPATCH_CLICKHOUSE_") {
								names = append(names, name)
								got[name] = env[name]
							}
						}
						require.Equal(t, want, got, entry)
						require.True(t, slices.Equal(settings, names), "%s gets each setting once, in order: got %v, want %v", entry, names, settings)
					}
					job := podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch")
					api := podContainer(t, deploymentPodTemplate(t, m, roleDispatchName), "envoy-dispatch")
					require.Equal(t, api["env"], job["env"], "migrate keeps the API entry's settings")
				})
			}
		})
	}
}

func TestDispatchRendersNoEventStoreUnset(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	require.ElementsMatch(t, dispatchSecretKeys, secretDataKeys(dispatchSecretData(t, m)))
	for name := range appEnv(t, m) {
		require.NotContains(t, name, "CLICKHOUSE")
	}
}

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

func TestDispatchEventStoreReadLoginIsAPair(t *testing.T) {
	t.Parallel()
	const tail = ": Dispatch reads the store's views as eventStore.readUser with eventStore.readPassword; set both, or neither, and Dispatch reads none of them and says telemetry not configured"
	for _, row := range []struct {
		name, missing string
		edit          func(*gcp.DispatchEventStoreArgs)
		want          string
	}{
		{"the read user alone", "eventStore.readPassword", func(e *gcp.DispatchEventStoreArgs) { e.ReadPassword = nil },
			"eventStore.readPassword is required with eventStore.readUser" + tail},
		{"the read password alone", "eventStore.readUser", func(e *gcp.DispatchEventStoreArgs) { e.ReadUser = nil },
			"eventStore.readUser is required with eventStore.readPassword" + tail},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			setEventStore(args)
			row.edit(args.EventStore)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.missing)
			m, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"nothing registered beyond the test's providers")
		})
	}
	t.Run("neither", func(t *testing.T) {
		args := dispatchArgs()
		setEventStore(args)
		args.EventStore.ReadUser, args.EventStore.ReadPassword = nil, nil
		m, err := runDispatch(t, args, true)
		require.NoError(t, err, "an eventStore of url, schemaUser and schemaPassword alone, as envoy-infra v17.3.0 took, still applies")
		env := appEnv(t, m)
		require.Equal(t, eventStoreURL, env["DISPATCH_CLICKHOUSE_URL"])
		require.Equal(t, eventStoreUser, env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
		require.NotContains(t, env, "DISPATCH_CLICKHOUSE_READ_USER", "without a read user Dispatch says telemetry not configured")
		require.NotContains(t, env, "DISPATCH_CLICKHOUSE_READ_PASSWORD")
		require.ElementsMatch(t, append(slices.Clone(dispatchSecretKeys), "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"), secretDataKeys(dispatchSecretData(t, m)))
	})
	t.Run("both", func(t *testing.T) {
		args := dispatchArgs()
		setEventStore(args)
		m, err := runDispatch(t, args, true)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.Equal(t, eventStoreReadUser, env["DISPATCH_CLICKHOUSE_READ_USER"])
		require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_READ_PASSWORD"}, env["DISPATCH_CLICKHOUSE_READ_PASSWORD"])
		require.Equal(t, eventStoreReadPassword, unwrappedProperty(dispatchSecretData(t, m)["DISPATCH_CLICKHOUSE_READ_PASSWORD"]).StringValue())
	})
}

func TestDispatchRefusesAnEventStoreValueDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	lower := strings.ToLower(seed)
	const (
		notURL  = "eventStore.url must be an absolute http(s) URL, such as http://<name>.<namespace>.svc.cluster.local:8123, as Dispatch requires of DISPATCH_CLICKHOUSE_URL (not echoed)"
		credURL = "eventStore.url must carry no user, password, query or fragment: Dispatch refuses DISPATCH_CLICKHOUSE_URL holding one, and it renders as a plain environment variable (not echoed)"
		noUser  = "eventStore.schemaUser is blank: Dispatch requires DISPATCH_CLICKHOUSE_SCHEMA_USER beside DISPATCH_CLICKHOUSE_URL when its roles include worker, since the event schema's migrations run as that user"
		noRead  = "eventStore.readUser is blank: Dispatch reads none of the store's views with DISPATCH_CLICKHOUSE_READ_USER blank, and its board, Delivery and Pipeline say telemetry not configured"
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
		{"an empty read user", "eventStore.readUser", func(e *gcp.DispatchEventStoreArgs) { e.ReadUser = pulumi.String("") }, noRead},
		{"a whitespace read user", "eventStore.readUser", func(e *gcp.DispatchEventStoreArgs) { e.ReadUser = pulumi.String(" \t") }, noRead},
		{"a seed as the read user", "eventStore.readUser", func(e *gcp.DispatchEventStoreArgs) { e.ReadUser = pulumi.String(seed) },
			"eventStore.readUser holds an nkey seed (not echoed)"},
		{"a lowercase seed as the read password", "eventStore.readPassword", func(e *gcp.DispatchEventStoreArgs) { e.ReadPassword = pulumi.String(lower) },
			"eventStore.readPassword holds an nkey seed (not echoed)"},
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
			args.EventStore.ReadPassword = pulumi.String(row.value)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			data, env := dispatchSecretData(t, m), appEnv(t, m)
			for _, key := range []string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
				require.Equal(t, row.value, unwrappedProperty(data[resource.PropertyKey(key)]).StringValue(), key)
				require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": key}, env[key])
			}
		})
	}
}

func eventStoreConstructInput(url, user, password, readUser, readPassword property.Value) property.Value {
	deps := []resource.URN{upstream}
	return property.New(property.NewMap(map[string]property.Value{
		"url":            url.WithDependencies(deps),
		"schemaUser":     user.WithDependencies(deps),
		"schemaPassword": password.WithSecret(true).WithDependencies(deps),
		"readUser":       readUser.WithDependencies(deps),
		"readPassword":   readPassword.WithSecret(true).WithDependencies(deps),
	}))
}

func exampleEventStoreConstructInput() property.Value {
	return eventStoreConstructInput(property.New(eventStoreURL), property.New(eventStoreUser), property.New(eventStorePassword),
		property.New(eventStoreReadUser), property.New(eventStoreReadPassword))
}

func TestConstructTakesTheEventStoreFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["eventStore"] = exampleEventStoreConstructInput()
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

func TestConstructTakesTheEventStoreReadLogin(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["eventStore"] = exampleEventStoreConstructInput()
	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)

	env := appEnv(t, m)
	require.Equal(t, eventStoreReadUser, env["DISPATCH_CLICKHOUSE_READ_USER"],
		"without the read user, Dispatch's Legion board says telemetry not configured")
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_READ_PASSWORD"}, env["DISPATCH_CLICKHOUSE_READ_PASSWORD"],
		"the read password reaches the container from the Secret alone")
	secret := m.Named(t, "kubernetes:core/v1:Secret", "example-dispatch-dispatch")
	require.Equal(t, eventStoreReadPassword, unwrappedProperty(dispatchSecretData(t, m)["DISPATCH_CLICKHOUSE_READ_PASSWORD"]).StringValue())
	require.Contains(t, secret.RPC.GetDependencies(), string(upstream), "the Secret holding the read password waits for the resource it came from")
	for _, r := range m.Registrations() {
		for _, s := range plainStrings(resource.NewProperty(r.Inputs)) {
			require.NotContains(t, s, eventStoreReadPassword, "%s %s holds the read password outside a secret", r.Type, r.Name)
		}
	}
	for _, s := range plainStrings(resource.NewProperty(resource.ToResourcePropertyMap(response.State))) {
		require.NotContains(t, s, eventStoreReadPassword, "an output holds the read password outside a secret")
	}
}

func TestConstructTakesAnEventStoreWithoutTheReadLogin(t *testing.T) {
	t.Parallel()
	deps := []resource.URN{upstream}
	inputs := dispatchConstructBaseInputs()
	inputs["eventStore"] = property.New(property.NewMap(map[string]property.Value{
		"url":            property.New(eventStoreURL).WithDependencies(deps),
		"schemaUser":     property.New(eventStoreUser).WithDependencies(deps),
		"schemaPassword": property.New(eventStorePassword).WithSecret(true).WithDependencies(deps),
	}))
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err, "envoy-infra v17.3.0 documented this eventStore, so an upgrade takes it unchanged")
	env := appEnv(t, m)
	require.Equal(t, eventStoreURL, env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, eventStoreUser, env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.NotContains(t, env, "DISPATCH_CLICKHOUSE_READ_USER", "without a read user Dispatch says telemetry not configured")
	require.NotContains(t, env, "DISPATCH_CLICKHOUSE_READ_PASSWORD")
	require.NotContains(t, secretDataKeys(dispatchSecretData(t, m)), "DISPATCH_CLICKHOUSE_READ_PASSWORD")
}

func TestConstructTakesAnEmptyEventStorePassword(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"an empty password", ""},
		{"a whitespace password", " \t\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["eventStore"] = eventStoreConstructInput(property.New(eventStoreURL), property.New(eventStoreUser), property.New(row.value),
				property.New(eventStoreReadUser), property.New(row.value))
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			data, env := dispatchSecretData(t, m), appEnv(t, m)
			for _, key := range []string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", "DISPATCH_CLICKHOUSE_READ_PASSWORD"} {
				require.Equal(t, row.value, unwrappedProperty(data[resource.PropertyKey(key)]).StringValue(), key)
				require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": key}, env[key])
			}
			require.Contains(t, m.Named(t, "kubernetes:core/v1:Secret", "example-dispatch-dispatch").RPC.GetDependencies(), string(upstream),
				"the Secret holding the passwords waits for the resource they came from")
		})
	}
}

func TestConstructAcceptsAnUnknownEventStoreUnderPreview(t *testing.T) {
	t.Parallel()
	preview := newMocks()
	preview.Preview = true
	inputs := dispatchConstructBaseInputs()
	unknown := property.New(property.Computed)
	inputs["eventStore"] = eventStoreConstructInput(unknown, unknown, unknown, unknown, unknown)
	_, err := constructDispatchOnMocks(t, preview, inputs)
	require.NoError(t, err)
	env := appEnv(t, preview)
	require.Equal(t, "<unknown>", env["DISPATCH_CLICKHOUSE_URL"])
	require.Equal(t, "<unknown>", env["DISPATCH_CLICKHOUSE_SCHEMA_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"}, env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"])
	require.Equal(t, "<unknown>", env["DISPATCH_CLICKHOUSE_READ_USER"])
	require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": "DISPATCH_CLICKHOUSE_READ_PASSWORD"}, env["DISPATCH_CLICKHOUSE_READ_PASSWORD"])
}

func TestConstructRefusesASeedInTheEventStore(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	lower := strings.ToLower(seed)
	url, user, password := property.New(eventStoreURL), property.New(eventStoreUser), property.New(eventStorePassword)
	readUser, readPassword := property.New(eventStoreReadUser), property.New(eventStoreReadPassword)
	for _, row := range []struct {
		input string
		value property.Value
	}{
		{"eventStore.url", eventStoreConstructInput(property.New("http://"+lower+".event-store.svc.cluster.local:8123"), user, password, readUser, readPassword)},
		{"eventStore.schemaUser", eventStoreConstructInput(url, property.New(seed), password, readUser, readPassword)},
		{"eventStore.schemaPassword", eventStoreConstructInput(url, user, property.New(lower), readUser, readPassword)},
		{"eventStore.readUser", eventStoreConstructInput(url, user, password, property.New(seed), readPassword)},
		{"eventStore.readPassword", eventStoreConstructInput(url, user, password, readUser, property.New(lower))},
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
