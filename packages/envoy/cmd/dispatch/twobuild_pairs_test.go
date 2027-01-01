//go:build twobuild

package main

import (
	"testing"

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

func openReleaseBeforeBuild(t *testing.T) previousBuild {
	t.Helper()
	build := openPreviousBuild(t)
	if _, current := twoBuildCurrentSource(t); build.commit == current {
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
	if _, commit := twoBuildCurrentSource(t); build.commit != commit {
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
