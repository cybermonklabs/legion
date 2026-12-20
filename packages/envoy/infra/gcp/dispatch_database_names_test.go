package gcp_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// databaseConnection is what Dispatch connects with, read off DATABASE_URL the way envoy-dispatch
// reads it: store.PoolConfig, pgx's own parse, which cuts the user info at the first "@" before
// the first "/", splits it at the first ":" and decodes each part, and reads sslmode off the
// query.
type databaseConnection struct {
	user, password, host, database string
	port                           uint16
	tls                            bool
}

// dispatchDatabaseConfig is databaseConnection for the DATABASE_URL the Secret <hostname>-dispatch
// holds.
func dispatchDatabaseConfig(t *testing.T, m *pulumitest.Mocks) databaseConnection {
	t.Helper()
	config, err := store.PoolConfig(databaseURL(t, m))
	require.NoError(t, err)
	c := config.ConnConfig
	return databaseConnection{user: c.User, password: c.Password, host: c.Host, database: c.Database, port: c.Port, tls: c.TLSConfig != nil}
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
// dispatch, as before the inputs existed. Beside existingDatabaseInstance, databaseName and
// databaseUser written out as dispatch are that same declaration, each resource a same step from a
// run with both unset (dispatchPlanBetween): under its name and parent, with its inputs, its
// provider, its options and its dependencies, the Secret holding DATABASE_URL among them.
func TestDispatchDatabaseInputsDefaultToTodaysDatabaseAndLogin(t *testing.T) {
	t.Parallel()
	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	require.Equal(t, defaultDatabaseURL, databaseURL(t, defaults))
	require.Equal(t, "dispatch", sqlInput(t, defaults, sqlDatabaseType, "name"))
	require.Equal(t, "dispatch", sqlInput(t, defaults, sqlUserType, "name"))
	require.Equal(t, generatedPassword, sqlInput(t, defaults, sqlUserType, "password"))

	unset, err := runDispatch(t, existingDatabaseInstanceArgs(), true)
	require.NoError(t, err)
	args := existingDatabaseInstanceArgs()
	args.DatabaseName, args.DatabaseUser = pulumi.StringRef("dispatch"), pulumi.StringRef("dispatch")
	written, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, dispatchRegistrations(unset), dispatchRegistrations(written))
	plan := dispatchPlanBetween(t, unset, written)
	want := map[dispatchResourceName]string{}
	for key := range plan {
		if key.parent == dispatchURN {
			want[dispatchResourceName{key.typ, key.name}] = stepSame
		}
	}
	require.Contains(t, want, dispatchResourceName{"kubernetes:core/v1:Secret", "example-dispatch-dispatch"})
	requireDispatchPlan(t, plan, want)
}

// The component's own instance holds Dispatch's tables in the database dispatch, owned by the
// login dispatch. A new databaseName there would replace the Database with an empty one and a new
// databaseUser the User with one that owns no table, while DATABASE_URL moved the pods onto it in
// the same update; and the login holds the generated password. So without existingDatabaseInstance
// each of the three is refused, set at all, the name dispatch included: by the resolver, before
// anything registers, as a core.InputError naming it.
func TestDispatchRefusesADatabaseNameLoginOrPasswordOnItsOwnInstance(t *testing.T) {
	t.Parallel()
	const (
		name     = "databaseName names the database on the instance existingDatabaseInstance names; the instance the component makes holds Dispatch's tables in the database dispatch, which another name would replace with an empty database: set existingDatabaseInstance, or unset databaseName"
		user     = "databaseUser names the login on the instance existingDatabaseInstance names; the instance the component makes holds the login dispatch, which owns Dispatch's tables and which another name would replace with a login that owns none: set existingDatabaseInstance, or unset databaseUser"
		password = "databasePassword is the password of the login on the instance existingDatabaseInstance names, and the login on the instance the component makes holds the component's generated password: set existingDatabaseInstance, or unset databasePassword"
	)
	for _, row := range []struct {
		name, input, want string
		set               func(*gcp.DispatchArgs)
	}{
		{"another database", "databaseName", name, func(a *gcp.DispatchArgs) { a.DatabaseName = pulumi.StringRef(exampleDatabaseName) }},
		{"the database dispatch written out", "databaseName", name, func(a *gcp.DispatchArgs) { a.DatabaseName = pulumi.StringRef("dispatch") }},
		{"another login", "databaseUser", user, func(a *gcp.DispatchArgs) { a.DatabaseUser = pulumi.StringRef(exampleDatabaseUser) }},
		{"the login dispatch written out", "databaseUser", user, func(a *gcp.DispatchArgs) { a.DatabaseUser = pulumi.StringRef("dispatch") }},
		{"a password", "databasePassword", password, func(a *gcp.DispatchArgs) { a.DatabasePassword = pulumi.String(exampleDatabasePassword) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			row.set(args)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
			m, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"the program's own three providers registered and nothing of the component's")
		})
	}
	_, err := gcp.ResolveDispatch(dispatchArgs())
	require.NoError(t, err)
}

// One name alone is enough: the other keeps the name it has when unset, dispatch.
func TestDispatchDatabaseNameAloneLeavesTheLoginDispatch(t *testing.T) {
	t.Parallel()
	args := existingDatabaseInstanceArgs()
	args.DatabaseName = pulumi.StringRef(exampleDatabaseName)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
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
				args := existingDatabaseInstanceArgs()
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
		args := existingDatabaseInstanceArgs()
		args.DatabaseName, args.DatabaseUser = pulumi.StringRef(value), pulumi.StringRef(value)
		settings, err := gcp.ResolveDispatch(args)
		require.NoError(t, err, value)
		require.Equal(t, value, settings.DatabaseName)
		require.Equal(t, value, settings.DatabaseUser)
	}
	for _, args := range []*gcp.DispatchArgs{dispatchArgs(), existingDatabaseInstanceArgs()} {
		settings, err := gcp.ResolveDispatch(args)
		require.NoError(t, err)
		require.Equal(t, "dispatch", settings.DatabaseName)
		require.Equal(t, "dispatch", settings.DatabaseUser)
	}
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
// a URL's userinfo. envoy-dispatch reads DATABASE_URL with store.PoolConfig, pgx's own parse, and
// that parse gives back the login and the password given, the proxy's address on loopback, the
// database dispatch and no TLS, which sslmode=disable asks for since the proxy encrypts. The
// password holds each character a URL reserves or pgx's parse treats apart: "@", ":", "/", "?",
// "#", "%", "[", "]", a space, "+", "&", "=" and quotes.
func TestDispatchDatabasePasswordIsEscapedInTheURL(t *testing.T) {
	t.Parallel()
	const password = `p@ss:w/rd?#%[] +&='"`
	args := existingDatabaseInstanceArgs()
	args.DatabaseUser = pulumi.StringRef(exampleDatabaseUser)
	args.DatabasePassword = pulumi.String(password)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, databaseConnection{
		user: exampleDatabaseUser, password: password, host: "127.0.0.1", port: 5432, database: "dispatch",
	}, dispatchDatabaseConfig(t, m))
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
