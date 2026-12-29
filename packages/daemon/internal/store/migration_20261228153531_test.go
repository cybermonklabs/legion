package store

import (
	"slices"
	"strings"
	"testing"
)

const lingerSparedVersion = 20261228153531

const lingerSparedRelease = "the release that keeps a lingering tree's spared members running"

func TestTheLingerSparedMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerSparedVersion-1)
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, lingerSparedVersion, wayBackOf(t, lingerSparedVersion, lingerSparedRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
}

func TestABrokenWayBackOfTheLingerSparedMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, lingerSparedVersion, lingerSparedRelease, "drop table if exists linger_spared;")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.Contains(line, "linger_spared") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the linger_spared table reported", extra)
	}
}
