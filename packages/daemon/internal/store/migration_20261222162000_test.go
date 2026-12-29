package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const githubRateInstallationsVersion = 20261222162000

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
