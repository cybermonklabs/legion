package storetest

import (
	"context"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The template's helpers, whose only change is testdbcost's measurement (makeTemplate, with
// makeBuild, and migrateTemplate), do the same database work with the recorder set and unset
// (packages/envoy/testdbcost/setunset): the same values and errors, and the same statements in the
// same order. Each copy of the binary makes a login of its own on the DatabaseURLEnv server
// (newLogin), so no template of that login is there and makeTemplate builds one: it takes the
// template lock, sweeps the login's unfinished builds, makes the build, migrates it
// (migrateTemplate) and renames it. The scenario then asks makeTemplate again, which finds the
// template, copies the template as the login (databaseOn, through testdb.DatabaseOn) and reads the
// copy's migrations, and asks migrateTemplate to migrate a build that is not there. It prints what
// each gave: whether the login preserves the server URL's non-secret properties, the template's
// name, the copy's migrations and search path, and the failure's text.
// The copy is dropped by its own cleanup (dropDatabase), and the template and the login by
// newLogin's.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{DatabaseURLEnv},
		Spans: []string{
			"create cipher.storetest.template",
			"migrate cipher.storetest.migrateTemplate",
			"rename cipher.storetest.rename",
			"drop cipher.storetest.dropDatabase",
			"create testdb.DatabaseOn",
			"drop testdb.DatabaseOn",
		},
		Run: templateScenario,
	})
}

// templateScenario is TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset's scenario,
// run in each copy of the binary.
func templateScenario(t *testing.T) {
	ctx := context.Background()
	server, err := url.Parse(os.Getenv(DatabaseURLEnv))
	if err != nil {
		t.Fatal("the server's URL does not parse")
	}
	login := newLogin(t, *server, "broker_setunset")
	// Compare URL properties without printing any endpoint or credential text.
	setunset.Value(t, "newLogin preserves the server URL: scheme %t, host %t, path %t, RawQuery %t",
		login.url.Scheme == server.Scheme, login.url.Host == server.Host,
		login.url.Path == server.Path, login.url.RawQuery == server.RawQuery)

	name, err := makeTemplate(login.url.String())
	setunset.Value(t, "makeTemplate of a login with no template: %s, %v", setunset.Normalize(name), err)
	again, err := makeTemplate(login.url.String())
	setunset.Value(t, "makeTemplate again: the same template %t, %v", again == name, err)

	copied := login.databaseOn(t, name, "broker_setunset_copy", "search_path="+testSchema)
	conn, err := pgx.Connect(ctx, copied)
	if err != nil {
		t.Fatalf("connect to the template's copy: %v", err)
	}
	var migrations int
	var searchPath string
	if err := conn.QueryRow(ctx, "select (select count(*) from broker_schema_migrations), current_setting('search_path')").Scan(&migrations, &searchPath); err != nil {
		t.Fatalf("read the copy's migrations: %v", err)
	}
	conn.Close(ctx)
	setunset.Value(t, "the template's copy: %d migrations, search path %s", migrations, searchPath)

	setunset.Value(t, "migrateTemplate of no build: %s", setunset.Normalize(errorText(migrateTemplate(ctx, &login.url, "broker_setunset_no_build"))))
}

// errorText is err's text, or <nil>.
func errorText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}
