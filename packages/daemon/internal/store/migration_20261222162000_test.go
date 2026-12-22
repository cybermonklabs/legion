package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// githubRateInstallationsVersion is 20261222162000_github_rate_installations.up.sql, the table of
// the installations each token_command release named (internal/daemon's rateEvents).
const githubRateInstallationsVersion = 20261222162000

// The way back of 20261222162000_github_rate_installations (migrations.WayBack) goes up, back and
// up again: on a database migrated to just below it, the migration, its way back and the migration
// again leave the schema, the versions recorded, the triggers and every row as they stood before
// the first application and after it. The control is the way back without its drop of the table,
// which the comparison must report: the table stays.
func TestTheGithubRateInstallationsWayBackRestoresTheDatabaseBeforeIt(t *testing.T) {
	t.Parallel()
	block, err := migrations.WayBack(githubRateInstallationsVersion)
	if err != nil {
		t.Fatal(err)
	}
	store := emptyStore(t)
	migrateThrough(t, store, githubRateInstallationsVersion-1)
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, githubRateInstallationsVersion, block)
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
			githubRateInstallationsVersion, backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
			githubRateInstallationsVersion, againExtra, againMissing)
	}
	t.Run("control: a way back that leaves the table standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, githubRateInstallationsVersion, "the release that publishes the daemon's GitHub API use",
			"drop table if exists github_rate_installations;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.Contains(line, "github_rate_installations") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want github_rate_installations reported", extra)
		}
	})
}
