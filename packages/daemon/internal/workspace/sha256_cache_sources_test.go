package workspace

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/repocache/fakegcs"
)

func TestAnIssuePodCloneFromTheCachesBucketTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			fetch := fetchRequest(t)
			if err := Fetch(context.Background(), run, fetch); err != nil {
				t.Fatalf("the cache's first fill from a %s origin: %v", format, err)
			}
			cache := newPacksCache(t, filepath.Join(fetch.Root, "acme", "widgets.git"), 0)
			var logged []string
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), cache.serve(t, ""), testCacheToken, newTestClock(), 0, procgroup.NoReaper,
				func(line string) { logged = append(logged, line) })
			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from the bucket of a %s cache: %v\nit logged: %q", format, err, logged)
			}
			if !slices.Contains(logged, "source=bucket") {
				t.Errorf("the provision logged %q, want the bucket as its source", logged)
			}
			if downloads := cache.double.Count(fakegcs.RouteDownload).Requests; downloads != len(cache.manifest.Objects) {
				t.Errorf("the bucket served %d downloads, want one for each of the manifest's %d objects", downloads, len(cache.manifest.Objects))
			}
			if cache.tar.tarAsked != 0 {
				t.Errorf("the cache's tar was asked for %d times, want the clone filled from the bucket alone", cache.tar.tarAsked)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}
