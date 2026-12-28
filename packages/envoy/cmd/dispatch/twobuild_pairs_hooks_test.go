//go:build twobuild && testhooks

package main

import (
	"testing"
)

func newRankFirstBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	return newTwoBuildsOf(t, openRankFirstBuild(t))
}
