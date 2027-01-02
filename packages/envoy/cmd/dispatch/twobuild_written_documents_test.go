//go:build twobuild

package main

import "testing"

// A pool shard takes its tests by their place in the binary's list, so a test added among the
// two-build files moves the later ones to other shards. This file sorts after them all.

//nolint:paralleltest // it passes the whole corpus between its two builds, which takes every CPU of its target, so the other direction beside it would slow both past the limit of a test.
func TestThePreviousBuildReadsAndEditsThisBuildsDocuments(t *testing.T) {
	requireDocumentsCrossBuilds(t, func(previous, current documentSide) (writer, reader documentSide) { return current, previous })
}
