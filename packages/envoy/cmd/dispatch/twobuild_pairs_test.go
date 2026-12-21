//go:build twobuild

// The pairs of builds only this suite's rows start: newTwoBuilds and the first-rollout and
// rank-first pairs on the lane's database, and the pair on a database the previous build alone
// migrated (newTwoBuildsOnThePreviousSchema). They carry the suite's tag, unlike the harness they
// start from (twobuild_harness_test.go), which the taskprogressroll rows start their pair from too:
// an untagged build of the package's tests then compiles none of them without a caller.

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// newTwoBuilds opens the previous build, the database and the NATS server, and starts nothing.
// newFirstRolloutBuilds is the same with the first-rollout build as the earlier one, and
// newRankFirstBuilds with the rank-first build.
func newTwoBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openPreviousBuild(t))
}

func newFirstRolloutBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openFirstRolloutBuild(t))
}

func newRankFirstBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openRankFirstBuild(t))
}

// newTwoBuildsOf's pair runs on the lane's database for build (laneDatabaseAfter, twoBuildsOn).
func newTwoBuildsOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	return twoBuildsOn(t, build, laneDatabaseAfter(t, build))
}

// newTwoBuildsOnThePreviousSchema is newTwoBuilds on a database the previous build alone migrated
// (previousOnlyDatabase, twoBuildsOn), at the previous build's schema: this tree's first process
// to start on it runs this tree's migrations there, beside the previous build's process if one
// serves, as the first process of a rollout does on production's database.
func newTwoBuildsOnThePreviousSchema(t *testing.T) *twoBuilds {
	t.Helper()
	build := openPreviousBuild(t)
	return twoBuildsOn(t, build, previousOnlyDatabase(t, build))
}

// twoBuildsOn is the pair of build and this tree's server on database, and fails the test unless
// build booted on database first (requireEarlierBuildFirst). This tree's server carries the
// commit of this tree's current side (twoBuildCurrentSource: the checkout's, or the one the Bazel
// target declares) unless build is that commit, as in dispatch_twobuild_same_test: stamped, both
// servers would register one commit, each would count the other as its own build (docs'
// tick.AnotherBuild compares those commits), and the pair would run none of the paths only a roll
// reaches. There it is the unstamped same-source control, whose empty commit keeps the two servers
// two builds; its binary keeps its current-build receipt, and its records name the control.
func twoBuildsOn(t *testing.T, build previousBuild, database *store.Store) *twoBuilds {
	t.Helper()
	var current twoBuildExecutable
	if _, commit := twoBuildCurrentSource(t); build.commit != commit {
		current = currentTwoBuildExecutable(t)
	} else {
		current = unstampedTwoBuildExecutable(t, "same-source-pair")
		keepTwoBuildCurrentBuild(t, "envoy-dispatch", current.path, twoBuildServerBuilder("cmdtest.Build"), current.input.Directory, current.input.CheckoutCommit)
	}
	b := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: current}
	requireEarlierBuildFirst(t, b)
	return b
}

// previousOnlyDatabase is a database build alone migrated from empty, as the release before this
// tree migrated production's (soloDatabase, which boots build through migrateInOrder): it holds
// build's schema and none of this tree's migrations that build lacks, and no seeded row, so what
// build writes on it is what production holds when this tree's first process starts.
func previousOnlyDatabase(t *testing.T, build previousBuild) *store.Store {
	t.Helper()
	return soloDatabase(t, "the previous build alone after "+build.dir, build.executable())
}
