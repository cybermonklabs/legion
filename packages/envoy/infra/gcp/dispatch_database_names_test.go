package gcp_test

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	// exampleDatabaseName and exampleDatabaseUser are the database and the login of a second
	// deployment on an instance another program owns, neither the name a component with both
	// inputs unset uses; exampleDatabasePassword is the password that program gave the login.
	exampleDatabaseName     = "example_database"
	exampleDatabaseUser     = "example_user"
	exampleDatabasePassword = "example-database-password"
	// generatedPassword is the result the mocks give RandomPassword example-dispatch-password, the
	// password DATABASE_URL carries without databasePassword.
	generatedPassword = "example-dispatch-password-result"
	// defaultDatabaseURL is DATABASE_URL with the three inputs unset: the login dispatch with the
	// generated password, and the database dispatch.
	defaultDatabaseURL = "postgres://dispatch:" + generatedPassword + "@127.0.0.1:5432/dispatch?sslmode=disable"
)

// databaseURL is the DATABASE_URL the Secret <hostname>-dispatch holds.
func databaseURL(t *testing.T, m *pulumitest.Mocks) string {
	t.Helper()
	value := unwrappedProperty(dispatchSecretData(t, m)["DATABASE_URL"])
	require.True(t, value.IsString(), "DATABASE_URL resolved to a %s", value.TypeString())
	return value.StringValue()
}

// sqlInput is input key of the Database or the User <hostname>, typ, unwrapped: a name, or the
// login's password, as the component registered it.
func sqlInput(t *testing.T, m *pulumitest.Mocks, typ, key string) string {
	t.Helper()
	value := unwrappedProperty(m.Named(t, typ, "example-dispatch").Inputs[resource.PropertyKey(key)])
	require.True(t, value.IsString(), "%s's %s resolved to a %s", typ, key, value.TypeString())
	return value.StringValue()
}

// With the three inputs unset DATABASE_URL names the login dispatch, with the generated password,
// and the database dispatch, and the component's own instance carries the Database and the User
// dispatch, as before the inputs existed. databaseName and databaseUser written out as dispatch
// are that same declaration, each resource a same step from a run with both unset
// (dispatchPlanBetween): under its name and parent, with its inputs, its provider, its options and
// its dependencies, the Secret holding DATABASE_URL among them. So a stack that writes the
// defaults out plans no change.
func TestDispatchDatabaseInputsDefaultToTodaysDatabaseAndLogin(t *testing.T) {
	t.Parallel()
	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	require.Equal(t, defaultDatabaseURL, databaseURL(t, defaults))
	require.Equal(t, "dispatch", sqlInput(t, defaults, sqlDatabaseType, "name"))
	require.Equal(t, "dispatch", sqlInput(t, defaults, sqlUserType, "name"))
	require.Equal(t, generatedPassword, sqlInput(t, defaults, sqlUserType, "password"))

	args := dispatchArgs()
	args.DatabaseName, args.DatabaseUser = pulumi.StringRef("dispatch"), pulumi.StringRef("dispatch")
	written, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, dispatchRegistrations(defaults), dispatchRegistrations(written))
	plan := dispatchPlanBetween(t, defaults, written)
	want := map[dispatchResourceName]string{}
	for key := range plan {
		if key.parent == dispatchURN {
			want[dispatchResourceName{key.typ, key.name}] = stepSame
		}
	}
	require.Contains(t, want, dispatchResourceName{"kubernetes:core/v1:Secret", "example-dispatch-dispatch"})
	requireDispatchPlan(t, plan, want)
}

// On the Cloud SQL instance the component makes, the Database and the User take the two names, and
// DATABASE_URL carries them. Everything else registers as it does with both unset, and the
// instance is a same step, so naming a database replaces no instance.
func TestDispatchDatabaseNamesNameTheDatabaseAndLoginOnItsOwnInstance(t *testing.T) {
	t.Parallel()
	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)

	args := dispatchArgs()
	args.DatabaseName, args.DatabaseUser = pulumi.StringRef(exampleDatabaseName), pulumi.StringRef(exampleDatabaseUser)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, dispatchRegistrations(defaults), dispatchRegistrations(m))
	require.Equal(t, "postgres://"+exampleDatabaseUser+":"+generatedPassword+"@127.0.0.1:5432/"+exampleDatabaseName+"?sslmode=disable", databaseURL(t, m))

	require.Equal(t, exampleDatabaseName, sqlInput(t, m, sqlDatabaseType, "name"))
	require.Equal(t, exampleDatabaseUser, sqlInput(t, m, sqlUserType, "name"))
	require.Equal(t, generatedPassword, sqlInput(t, m, sqlUserType, "password"))
	requireDispatchPlan(t, dispatchPlanBetween(t, defaults, m), map[dispatchResourceName]string{
		{sqlInstanceType, "example-dispatch"}: stepSame,
	})
}

// One name alone is enough: the other keeps the name it has when unset, dispatch.
func TestDispatchDatabaseNameAloneLeavesTheLoginDispatch(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.DatabaseName = pulumi.StringRef(exampleDatabaseName)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, exampleDatabaseName, sqlInput(t, m, sqlDatabaseType, "name"))
	require.Equal(t, "dispatch", sqlInput(t, m, sqlUserType, "name"))
	require.Equal(t, "postgres://dispatch:"+generatedPassword+"@127.0.0.1:5432/"+exampleDatabaseName+"?sslmode=disable", databaseURL(t, m))
}

// Each name is a Postgres identifier, which DATABASE_URL carries as written: a value of any other
// shape is refused by the resolver, before anything registers, as a core.InputError naming the
// input. The shapes Postgres takes resolve, and with neither input set both names are dispatch.
func TestDispatchResolverRefusesADatabaseNameThatIsNoPostgresIdentifier(t *testing.T) {
	t.Parallel()
	const rule = " must be a Postgres identifier: a lowercase letter, then lowercase letters, digits and underscores, at most 63 characters"
	for _, row := range []struct{ name, value string }{
		{"an empty name", ""},
		{"a leading digit", "1dispatch"},
		{"a leading underscore", "_dispatch"},
		{"an upper-case letter", "Dispatch"},
		{"a hyphen", "example-database"},
		{"a dot", "example.database"},
		{"a space", "example database"},
		{"a quote", `example"database`},
		{"a colon, which would split the login from its password", "example:database"},
		{"an at sign, which would end the login", "example@database"},
		{"a slash, which would start the path", "example/database"},
		{"64 characters", "a" + strings.Repeat("b", 63)},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, input := range []string{"databaseName", "databaseUser"} {
				args := dispatchArgs()
				if input == "databaseName" {
					args.DatabaseName = pulumi.StringRef(row.value)
				} else {
					args.DatabaseUser = pulumi.StringRef(row.value)
				}
				_, err := gcp.ResolveDispatch(args)
				require.EqualError(t, err, input+" "+strconv.Quote(row.value)+rule)
				requireInputError(t, err, input)
			}
		})
	}
	for _, value := range []string{"dispatch", "a", exampleDatabaseName, "dispatch_2", "a" + strings.Repeat("b", 62)} {
		args := dispatchArgs()
		args.DatabaseName, args.DatabaseUser = pulumi.StringRef(value), pulumi.StringRef(value)
		settings, err := gcp.ResolveDispatch(args)
		require.NoError(t, err, value)
		require.Equal(t, value, settings.DatabaseName)
		require.Equal(t, value, settings.DatabaseUser)
	}
	settings, err := gcp.ResolveDispatch(dispatchArgs())
	require.NoError(t, err)
	require.Equal(t, "dispatch", settings.DatabaseName)
	require.Equal(t, "dispatch", settings.DatabaseUser)
}

// On an instance existingDatabaseInstance names, the program that owns it makes the database and
// the login and holds the login's password: the three inputs shape DATABASE_URL alone, and the
// component registers no Database and no User there, so it registers exactly what it registers
// with existingDatabaseInstance alone. The proxy still connects to the named instance.
func TestDispatchDatabaseInputsBesideAnExistingInstanceShapeTheURLAlone(t *testing.T) {
	t.Parallel()
	args := existingDatabaseInstanceArgs()
	args.DatabaseName, args.DatabaseUser = pulumi.StringRef(exampleDatabaseName), pulumi.StringRef(exampleDatabaseUser)
	args.DatabasePassword = pulumi.String(exampleDatabasePassword)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, dispatchGoldenWithout(t, []dispatchResourceName{
		{sqlInstanceType, "example-dispatch"},
		{sqlDatabaseType, "example-dispatch"},
		{sqlUserType, "example-dispatch"},
	}...), dispatchRegistrations(m))
	require.Equal(t, "postgres://"+exampleDatabaseUser+":"+exampleDatabasePassword+"@127.0.0.1:5432/"+exampleDatabaseName+"?sslmode=disable", databaseURL(t, m))
	require.Equal(t, replicaConnectionName, proxyConnectionName(t, m))

	// existingDatabaseInstance alone keeps the contract it always had: the login dispatch with the
	// generated password, on the database dispatch.
	alone, err := runDispatch(t, existingDatabaseInstanceArgs(), true)
	require.NoError(t, err)
	require.Equal(t, defaultDatabaseURL, databaseURL(t, alone))
}

// A password another program made can hold any character, so DATABASE_URL carries it escaped as
// a URL's userinfo: the login and the password a URL parser reads back, as pgx reads them, are the
// ones given, and the host, the database and the query are still the proxy's, the database's and
// sslmode's.
func TestDispatchDatabasePasswordIsEscapedInTheURL(t *testing.T) {
	t.Parallel()
	const password = `p@ss:w/rd?#%[] +&='"`
	args := existingDatabaseInstanceArgs()
	args.DatabaseUser = pulumi.StringRef(exampleDatabaseUser)
	args.DatabasePassword = pulumi.String(password)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	parsed, err := url.Parse(databaseURL(t, m))
	require.NoError(t, err)
	given, ok := parsed.User.Password()
	require.True(t, ok, "DATABASE_URL carries a password")
	require.Equal(t, password, given)
	require.Equal(t, exampleDatabaseUser, parsed.User.Username())
	require.Equal(t, "127.0.0.1:5432", parsed.Host)
	require.Equal(t, "/dispatch", parsed.Path)
	require.Equal(t, "sslmode=disable", parsed.RawQuery)
}

// The login on the component's own instance holds the generated password, so databasePassword is
// taken only beside existingDatabaseInstance and refused without it, by the resolver, before
// anything registers.
func TestDispatchResolverRefusesADatabasePasswordWithoutAnExistingInstance(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.DatabasePassword = pulumi.String(exampleDatabasePassword)
	_, err := gcp.ResolveDispatch(args)
	require.EqualError(t, err, "databasePassword is the password of the login on the instance existingDatabaseInstance names, and the login on the instance the component makes holds the component's generated password: set existingDatabaseInstance, or unset databasePassword")
	requireInputError(t, err, "databasePassword")

	_, err = gcp.ResolveDispatch(existingDatabaseInstanceArgs())
	require.NoError(t, err)
}

// databasePassword is a secret Input, read once it resolves: a blank value, which no login takes,
// and one holding an nkey seed are refused then, naming the input and never the value, so no child
// is registered with it.
func TestDispatchRefusesABlankOrSeededDatabasePasswordOnceItResolves(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, value, want string }{
		{"blank", " \n\t", "databasePassword is blank, which no credential is"},
		{"a seed", strings.ToLower(seed), "databasePassword holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := existingDatabaseInstanceArgs()
			args.DatabasePassword = pulumi.String(row.value)
			_, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			requireInputError(t, err, "databasePassword")
		})
	}
}
