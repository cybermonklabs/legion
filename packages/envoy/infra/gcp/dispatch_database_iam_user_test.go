package gcp_test

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	exampleDatabaseIamUser  = "example-db@example-project.iam.gserviceaccount.com"
	exampleDatabaseIamLogin = "example-db@example-project.iam"
)

func databaseIamUserArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.DatabaseIamUser = exampleDatabaseIamUser
	return args
}

func requireDatabaseIamSignIn(t *testing.T, template map[string]any, owner, database string) {
	t.Helper()
	url, ok := containerEnv(t, podContainer(t, template, "envoy-dispatch"))["DATABASE_URL"].(string)
	require.True(t, ok, "DATABASE_URL is a plain variable")
	require.NotContains(t, url, "+", "libpq reads a plus sign in a URL's query as itself, not as a space")
	config, err := store.PoolConfig(url)
	require.NoError(t, err)
	c := config.ConnConfig
	require.Equal(t, databaseConnection{user: exampleDatabaseIamLogin, host: "127.0.0.1", port: 5432, database: database},
		databaseConnection{user: c.User, password: c.Password, host: c.Host, database: c.Database, port: c.Port, tls: c.TLSConfig != nil})
	require.Equal(t, "-c role="+owner+" -c statement_timeout="+store.RoleStatementTimeout.String(), c.RuntimeParams["options"],
		"each session starts as the tables' owner, with the statement timeout that the owner's own login has")

	args := proxyContainer(t, template)["args"].([]any)
	require.Contains(t, args, "--auto-iam-authn")
	require.Contains(t, args, "--impersonate-service-account="+exampleDatabaseIamUser)
}

func TestDispatchSignsInAsItsDatabaseIamUserAndActsAsTheOwner(t *testing.T) {
	t.Parallel()
	t.Run("the component's own instance", func(t *testing.T) {
		m, err := runDispatch(t, databaseIamUserArgs(), true)
		require.NoError(t, err)
		requireDatabaseIamSignIn(t, deploymentPodTemplate(t, m, "example-dispatch"), "dispatch", "dispatch")
		require.Equal(t, defaultDatabaseURL, databaseURL(t, m), "the Secret keeps the password's URL")
	})
	t.Run("an existing instance", func(t *testing.T) {
		args := databaseIamUserArgs()
		args.ExistingDatabaseInstance = pulumi.String(replicaConnectionName)
		args.DatabaseName, args.DatabaseUser = pulumi.StringRef(exampleDatabaseName), pulumi.StringRef(exampleDatabaseUser)
		m, err := runDispatch(t, args, true)
		require.NoError(t, err)
		requireDatabaseIamSignIn(t, deploymentPodTemplate(t, m, "example-dispatch"), exampleDatabaseUser, exampleDatabaseName)
		require.Equal(t, replicaConnectionName, proxyConnectionName(t, m))
	})
	t.Run("the migrate Job", func(t *testing.T) {
		m := runDispatchWithMigrateStep(t, func(a *gcp.DispatchArgs) { a.DatabaseIamUser = exampleDatabaseIamUser })
		requireDatabaseIamSignIn(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "dispatch", "dispatch")
	})
}

func databaseLogin(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return normalizedProperty(resource.NewProperty(m.Named(t, sqlUserType, "example-dispatch").Inputs)).(map[string]any)
}

func TestDispatchAbandonsThePasswordLoginOneUpdateBeforeItLeaves(t *testing.T) {
	t.Parallel()
	login := dispatchResourceName{sqlUserType, "example-dispatch"}
	password := dispatchResourceName{randomPasswordType, "example-dispatch-password"}
	database := dispatchResourceName{sqlDatabaseType, "example-dispatch"}
	instance := dispatchResourceName{sqlInstanceType, "example-dispatch"}

	before := runDispatchForPlan(t, dispatchArgs())
	switched := runDispatchForPlan(t, databaseIamUserArgs())
	require.NotContains(t, databaseLogin(t, before), "deletionPolicy")
	require.Equal(t, "ABANDON", databaseLogin(t, switched)["deletionPolicy"])
	first := dispatchPlanBetween(t, before, switched)
	requireDispatchPlan(t, first, map[dispatchResourceName]string{
		login: stepChanged, password: stepSame, database: stepSame, instance: stepSame,
		{"kubernetes:core/v1:Secret", "example-dispatch-dispatch"}: stepSame,
		dispatchAppDeployment: stepChanged,
	})
	require.Equal(t, []string{"inputs.deletionPolicy", "propertyDependencies.deletionPolicy", "protect"}, first[dispatchPlanKey{login.typ, login.name, dispatchURN}].differ,
		"the first update changes the login's deletion policy and its protection, and nothing else of it")

	args := databaseIamUserArgs()
	args.PasswordLogin = pulumi.BoolRef(false)
	left := runDispatchForPlan(t, args)
	requireDispatchPlan(t, dispatchPlanBetween(t, switched, left), map[dispatchResourceName]string{
		login: stepDelete, password: stepDelete, database: stepSame, instance: stepSame,
		{"kubernetes:core/v1:Secret", "example-dispatch-dispatch"}: stepChanged,
	})
	require.NotContains(t, secretDataKeys(dispatchSecretData(t, left)), "DATABASE_URL")
	requireDatabaseIamSignIn(t, deploymentPodTemplate(t, left, "example-dispatch"), "dispatch", "dispatch")

	require.Equal(t, []string{sqlUserType + " example-dispatch"}, protectedDeletes(t, before, left),
		"without the first update, Pulumi refuses the second one: it would delete the login that owns the tables")
	require.Empty(t, protectedDeletes(t, switched, left), "after the first update, nothing refuses the second one")
}

func protectedDeletes(t *testing.T, before, after *pulumitest.Mocks) []string {
	t.Helper()
	var refused []string
	registered := dispatchPlanRequests(t, before)
	for key, step := range dispatchPlanBetween(t, before, after) {
		if step.op == stepDelete && registered[key].GetProtect() {
			refused = append(refused, key.typ+" "+key.name)
		}
	}
	slices.Sort(refused)
	return refused
}

func TestDispatchPasswordLoginTrueRendersTheDefault(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.PasswordLogin = pulumi.BoolRef(true)
	plan := deriveDispatchPlan(t, dispatchArgs(), args)
	require.NotEmpty(t, plan)
	for key, step := range plan {
		require.Equal(t, stepSame, step.op, "%s %s differs in %v", key.typ, key.name, step.differ)
	}
}

func TestConstructTakesADatabaseIamUserWithoutThePassword(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New(replicaConnectionName)
	inputs["databaseIamUser"] = property.New(exampleDatabaseIamUser)
	inputs["passwordLogin"] = property.New(false)
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	requireDatabaseIamSignIn(t, deploymentPodTemplate(t, m, "example-dispatch"), "dispatch", "dispatch")
	require.NotContains(t, registrationNames(registrationsOf(m, randomPasswordType)), "example-dispatch-password")
	require.NotContains(t, secretDataKeys(dispatchSecretData(t, m)), "DATABASE_URL")
}

func TestDispatchRefusesADatabaseSignInThatCannotWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input string
		edit        func(*gcp.DispatchArgs)
		want        string
	}{
		{"the login's name in place of the account", "databaseIamUser", func(a *gcp.DispatchArgs) { a.DatabaseIamUser = exampleDatabaseIamLogin },
			"databaseIamUser must be <account>@<project>.iam.gserviceaccount.com"},
		{"no way in", "passwordLogin", func(a *gcp.DispatchArgs) { a.PasswordLogin = pulumi.BoolRef(false) },
			"passwordLogin false leaves Dispatch no way to sign in to its database: set databaseIamUser, or unset passwordLogin"},
		{"a password that is left out", "databasePassword", func(a *gcp.DispatchArgs) {
			a.ExistingDatabaseInstance = pulumi.String(replicaConnectionName)
			a.DatabasePassword = pulumi.String(exampleDatabasePassword)
			a.DatabaseIamUser, a.PasswordLogin = exampleDatabaseIamUser, pulumi.BoolRef(false)
		}, "databasePassword is the password that passwordLogin false leaves out: unset it, or unset passwordLogin"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
}
