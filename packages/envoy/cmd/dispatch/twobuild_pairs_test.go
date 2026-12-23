//go:build twobuild

// The pairs of builds only this suite's rows start: newTwoBuilds and the rank-first pair on the
// lane's database, and the pair on a database the previous build alone migrated
// (newTwoBuildsOnThePreviousSchema). They carry the suite's tag, unlike the harness they
// start from (twobuild_harness_test.go), which the taskprogressroll rows start their pair from too:
// an untagged build of the package's tests then compiles none of them without a caller.

package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newTwoBuilds opens the previous build, the database and the NATS server, and starts nothing.
// newRankFirstBuilds is the same with the rank-first build as the earlier one.
func newTwoBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openPreviousBuild(t))
}

func newRankFirstBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openRankFirstBuild(t))
}

// newTwoBuildsOf's pair runs on the lane's database for build (laneDatabaseAfter, twoBuildsOn), and
// fails the test unless build booted on it before this tree's migrate step ran
// (requireEarlierBuildFirst).
func newTwoBuildsOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	current := twoBuildCurrentBeside(t, build)
	b := twoBuildsOn(t, build, current, laneDatabaseAfter(t, build, current))
	requireEarlierBuildFirst(t, b.database, build.commit)
	return b
}

// newTwoBuildsOnThePreviousSchema is newTwoBuilds on a database the previous build alone migrated
// (previousOnlyDatabase, twoBuildsOn), at the previous build's schema: this tree's migrate step
// (twoBuilds.migrateLane) runs this tree's migrations there, beside the previous build's process if
// one serves, as a rollout's step does on production's database, and only then does this tree's
// server start.
func newTwoBuildsOnThePreviousSchema(t *testing.T) *twoBuilds {
	t.Helper()
	build := openPreviousBuild(t)
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	requireEarlierBuildAlone(t, b.database, build.commit)
	return b
}

// twoBuildsOn is the pair of build and current, this tree's server, on database.
func twoBuildsOn(t *testing.T, build previousBuild, current twoBuildExecutable, database *store.Store) *twoBuilds {
	t.Helper()
	return &twoBuilds{
		dispatchPair: newPairOn(t, database),
		build:        build,
		executable:   current,
	}
}

// requireEarlierBuildAlone fails the test unless the lane recorded the earlier build's boot as its
// first step, and nothing else, on db (previousOnlyDatabase, soloDatabase): this tree's migrations
// have not run there yet.
func requireEarlierBuildAlone(t *testing.T, db *store.Store, earlierCommit string) {
	t.Helper()
	var steps []string
	if err := db.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(seq || ' ' || build_commit || ' ' || step order by seq), '{}')
		from twobuild_harness.lane_steps`).Scan(&steps); err != nil {
		t.Fatalf("read the two-build order witness: %v", err)
	}
	if want := []string{"1 " + earlierCommit + " boot"}; !slices.Equal(steps, want) {
		t.Fatalf("two-build order witness = %q; want %q alone, the earlier build's first boot", steps, want)
	}
}

// twoBuildCurrentBeside keeps the current server unstamped beside the same-source build.
// Otherwise the rolling index tick's AnotherBuild check sees the same registered commit and
// bypasses the paths that a rolling release needs. The unstamped server still records its
// current-build receipt and names the same-source control.
func twoBuildCurrentBeside(t *testing.T, build previousBuild) twoBuildExecutable {
	t.Helper()
	if _, commit := twoBuildCurrentSource(t); build.commit != commit {
		return currentTwoBuildExecutable(t)
	}
	current := unstampedTwoBuildExecutable(t, "same-source-pair")
	keepTwoBuildCurrentBuild(t, "envoy-dispatch", current.path, twoBuildServerBuilder("cmdtest.Build"), current.input.Directory, current.input.CheckoutCommit)
	return current
}

// previousOnlyDatabase is a database build alone migrated from empty, as the release before this
// tree migrated production's (soloDatabase, which boots build through migrateInOrder): it holds
// build's schema and none of this tree's migrations that build lacks, and no seeded row, so what
// build writes on it is what production holds when this tree's first process starts.
func previousOnlyDatabase(t *testing.T, build previousBuild) *store.Store {
	t.Helper()
	return soloDatabase(t, build.executable())
}
