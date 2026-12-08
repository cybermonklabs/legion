package storetest

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The template's helpers, whose only change is testdbcost's measurement (makeTemplate, with its
// keyed drop and makeBuild, and migrateTemplate), do the same database work with the recorder set
// and unset (packages/envoy/testdbcost/setunset): the same values and errors, and the same
// statements in the same order. Each copy of the binary makes a login of its own on the
// DatabaseURLEnv server (newLogin), so no template of that login is there, and an unfinished build
// of that login's, as a process that stopped during its build leaves one (databaseOn); makeTemplate
// then builds the template: it takes the template lock, drops any invalid template of its name,
// drops the login's unfinished build, makes the build, migrates it (migrateTemplate) and renames
// it. The scenario then asks makeTemplate again, which finds the template, copies the template as
// the login (databaseOn, through testdb.DatabaseOn) and reads the copy's migrations, and asks
// migrateTemplate to migrate a build that is not there. It prints what each gave: whether the login
// preserves the server URL's non-secret properties, the template's name, whether the unfinished
// build is gone, the copy's migrations and search path, and the failure's text.
// The copy and the unfinished build are dropped by their own cleanups (dropDatabase), and the
// template and the login by newLogin's.
//
// The build's runner runs with its lock watch left out (makeTemplateOn), on a clocktest.Fake that
// nothing moves, in both modes: whether the watch dials a connection of its own, and what it reads
// on it, depends on timing, which the recorder moves (store.SetLockingClockForTest says how).
// pgmigrate's own tests cover the watch instead: TestACancelAfterTheLockWaitEndedIsNoLockTimeout,
// TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout,
// TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish,
// TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout and
// TestObserveNamesOnlyAHolderTheLatestReadingsSupport.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{DatabaseURLEnv},
		Spans: []string{
			"create cipher.storetest.template",
			"migrate cipher.storetest.migrateTemplate",
			"rename cipher.storetest.rename",
			"drop cipher.storetest.invalid",
			"drop cipher.storetest.leftover",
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

	leftover := databaseName(t, login.databaseOn(t, "", "broker_template_build_"+loginKey(login.role())))
	unmoved := clocktest.New(time.Unix(0, 0).UTC())
	name, err := makeTemplateOn(login.url.String(), unmoved)
	setunset.Value(t, "makeTemplate of a login with no template: %s, %v", setunset.Normalize(name), err)
	owner, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, testdb.DatabaseURL(login.url, lockDatabase)))
	if err != nil {
		t.Fatalf("connect as the login: %v", err)
	}
	var gone bool
	err = owner.QueryRow(ctx, "select not exists (select from pg_database where datname = $1)", leftover).Scan(&gone)
	owner.Close(ctx)
	setunset.Value(t, "the login's unfinished build is dropped: %t, %v", gone, err)
	again, err := makeTemplateOn(login.url.String(), unmoved)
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

	setunset.Value(t, "migrateTemplate of no build: %s", setunset.Normalize(errorText(migrateTemplate(ctx, &login.url, "broker_setunset_no_build", unmoved))))
}

// A leftover build is planted as the invalid-template test plants its replacement template, and
// marked IS_TEMPLATE upstream so the first real DROP refuses it with SQLSTATE 42809 in both modes.
// The held session and every error, statement and connection comparison stay in the scenario.
// This no longer covers Drop's 55006 retry-and-give-up path. Each copy records the helper's full
// error and the leftover, releases the session, clears the mark and records a successful rebuild.
// A cleanup also clears the mark and drops the leftover if any earlier step fails.
// No later setup consumes either returned template name: a changed return is a value difference,
// not a fatal error while preparing another database. The normal copy-and-read scenario above
// still checks the rebuilt template's contents. Its runner's lock watch stays off as above.
func TestTheTemplateDropReturnsTheSameFailureAndLeavesTheSameBuildWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{DatabaseURLEnv},
		// The first drop always records this span, including a return-value defect that stops
		// makeTemplate before it reaches the leftover. The happy scenario requires all its spans.
		Spans: []string{"drop cipher.storetest.invalid"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			server, err := url.Parse(os.Getenv(DatabaseURLEnv))
			if err != nil {
				t.Fatal("the server's URL does not parse")
			}
			login := newLogin(t, *server, "broker_drop_setunset")
			leftover := databaseName(t, login.databaseOn(t, "", "broker_template_build_"+loginKey(login.role())))
			upstream, err := url.Parse(setunset.Upstream(t, DatabaseURLEnv))
			if err != nil {
				t.Fatal("the upstream server's URL does not parse")
			}
			observer, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, testdb.DatabaseURL(*upstream, lockDatabase)))
			if err != nil {
				t.Fatalf("connect to observe the leftover: %v", err)
			}
			t.Cleanup(func() { observer.Close(ctx) })
			quoted := pgx.Identifier{leftover}.Sanitize()
			t.Cleanup(func() {
				var exists bool
				if err := observer.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", leftover).Scan(&exists); err != nil {
					t.Errorf("look for the leftover during cleanup: %v", err)
				} else if !exists {
					return
				}
				if _, err := observer.Exec(ctx, "alter database "+quoted+" is_template false"); err != nil {
					t.Errorf("clear the leftover's template mark during cleanup: %v", err)
				}
				dropDatabase(t, observer, leftover)
			})
			holder, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, testdb.DatabaseURL(*upstream, leftover)))
			if err != nil {
				t.Fatalf("hold the leftover as the server's login: %v", err)
			}
			defer holder.Close(ctx)
			pid := holder.PgConn().PID()
			if _, err := observer.Exec(ctx, "alter database "+quoted+" is_template true"); err != nil {
				t.Fatalf("mark the leftover as a template: %v", err)
			}
			describe := func(what, name string, failure error) bool {
				var exists bool
				if err := observer.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", leftover).Scan(&exists); err != nil {
					t.Fatalf("look for the leftover: %v", err)
				}
				setunset.Value(t, "%s: template %q, error %s, leftover exists %t",
					what, setunset.Normalize(name), setunset.Normalize(errorText(failure)), exists)
				return exists
			}
			unmoved := clocktest.New(time.Unix(0, 0).UTC())
			name, failure := makeTemplateOn(login.url.String(), unmoved)
			exists := describe("invalid template drop error", name, failure)
			var postgres *pgconn.PgError
			if !errors.As(failure, &postgres) || postgres.Code != "42809" {
				t.Fatalf("the first leftover Drop attempt = %v, want SQLSTATE 42809: a database marked IS_TEMPLATE cannot be dropped", failure)
			}
			if !exists {
				t.Fatal("the refused drop removed the leftover build, want it to remain")
			}
			holder.Close(ctx)
			// This is scenario setup, not helper work: wait outside the proxy until the backend
			// ends so the next drop meets no session in either mode.
			testwait.Until(t, "the leftover's held session to end", func() (bool, bool) {
				var exists bool
				if err := observer.QueryRow(ctx, "select exists (select from pg_stat_activity where pid = $1)", pid).Scan(&exists); err != nil {
					t.Fatalf("look for the held session: %v", err)
				}
				return exists, !exists
			})
			if _, err := observer.Exec(ctx, "alter database "+quoted+" is_template false"); err != nil {
				t.Fatalf("clear the leftover's template mark: %v", err)
			}
			name, failure = makeTemplateOn(login.url.String(), unmoved)
			exists = describe("makeTemplate after the unfinished build's session ends", name, failure)
			if failure != nil || exists {
				t.Fatalf("rebuild after clearing the template mark: %v, leftover exists %t; want a successful rebuild with the leftover dropped", failure, exists)
			}
		},
	})
}

// errorText is err's text, or <nil>.
func errorText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}
