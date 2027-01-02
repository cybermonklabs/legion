//go:build twobuild

package main

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newTwoBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openPreviousBuild(t))
}

func newTwoBuildsOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	current := twoBuildCurrentBeside(t, build)
	b := twoBuildsOn(t, build, current, laneDatabaseAfter(t, build, current))
	requireEarlierBuildFirst(t, b.database, build.commit)
	return b
}

func (b *twoBuilds) beginTableCopy(t *testing.T, table string) {
	t.Helper()
	migrateSQL(t, b.database, `with copied as materialized (select set_config('dispatch.copy_mirrors', 'on', true)) delete from `+pgx.Identifier{table}.Sanitize()+` using copied`)
	migrateSQL(t, b.database, `delete from table_copy_open where copy = $1`, table)
	migrateSQL(t, b.database, `delete from table_copies where copy = $1`, table)
	migrateSQL(t, b.database, `insert into table_copies (copy) values ($1)`, table)
}

func openReleaseBeforeBuild(t *testing.T) previousBuild {
	t.Helper()
	build := openPreviousBuild(t)
	if !build.earlier {
		t.Skip("this lane uses the head as both builds; the case needs the release before")
	}
	return build
}

func newTwoBuildsOnThePreviousSchema(t *testing.T) *twoBuilds {
	t.Helper()
	build := openPreviousBuild(t)
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	requireEarlierBuildAlone(t, b.database, build.commit)
	return b
}

func twoBuildsOn(t *testing.T, build previousBuild, current twoBuildExecutable, database *store.Store) *twoBuilds {
	t.Helper()
	return &twoBuilds{
		dispatchPair: newPairOn(t, database),
		build:        build,
		executable:   current,
	}
}

func twoBuildCurrentBeside(t *testing.T, build previousBuild) twoBuildExecutable {
	t.Helper()
	if build.earlier {
		return currentTwoBuildExecutable(t)
	}
	current := unstampedTwoBuildExecutable(t, "same-source-pair")
	keepTwoBuildCurrentBuild(t, "envoy-dispatch", current.path, twoBuildServerBuilder("cmdtest.Build"), current.input.Directory, current.input.CheckoutCommit)
	return current
}

func previousOnlyDatabase(t *testing.T, build previousBuild) *store.Store {
	t.Helper()
	return soloDatabase(t, build.executable())
}
