//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func FirstStartedAgo(t *testing.T, database *store.Store, build string, ago time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update dashboard_builds set first_started_at = now() - make_interval(secs => $2) where build = $1`,
		build, ago.Seconds()); err != nil {
		t.Fatalf("move build %q's first start back %s: %v", build, ago, err)
	}
}

func Served(t *testing.T, database *store.Store, build string, startedAgo, leftAgo time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update dashboard_builds set last_started_at = now() - make_interval(secs => $2),
			last_live_at = now() - make_interval(secs => $3) where build = $1`,
		build, startedAgo.Seconds(), leftAgo.Seconds()); err != nil {
		t.Fatalf("move build %q's last start back %s and its last time live back %s: %v", build, startedAgo, leftAgo, err)
	}
}

func OneSettledBuild(t *testing.T, database *store.Store) {
	t.Helper()
	PublishBuild(t, database, "build-new", "/assets/index-new.js")
	PublishBuild(t, database, "build-old", "/assets/index-old.js")
	RegisterProcess(t, database, "build-new", 0)
	FirstStartedAgo(t, database, "build-new", 2*time.Hour)
	Served(t, database, "build-old", 3*time.Hour, 2*time.Hour)
}
