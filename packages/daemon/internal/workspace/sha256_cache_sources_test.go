package workspace

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/repocache/fakegcs"
)

// An issue pod's clone filled from a stock git cache of its origin (ForIssuePodFromGitCache) is in
// the origin's object format: the git cache filled it, each of its reads under the provisioning
// token, and the fill's line names the git cache with the bytes it brought.
func TestAnIssuePodCloneFromTheGitCacheTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			cache := fixturegit.ServeGitCache(t, testInstallationToken, map[string]string{"acme/widgets": origin.remote})
			var logged []string
			req := provisionRequest(t)
			req.Source = ForIssuePodFromGitCache(staticToken(testInstallationToken), t.TempDir(), GitCache{URL: cache.URL + "/acme/widgets", CAFile: cache.CAFile},
				newTestClock(), 0, func(line string) { logged = append(logged, line) })
			working, err := Provision(context.Background(), origin.runner(), req)
			if err != nil {
				t.Fatalf("an issue pod's provision from the git cache of a %s origin: %v\nit logged: %q", format, err, logged)
			}
			cache.Admitted(t, "/acme/widgets/")
			named := " bytes from the git cache " + cache.URL + "/acme/widgets in "
			line := slices.IndexFunc(logged, func(line string) bool { return strings.Contains(line, named) })
			if line < 0 || strings.HasPrefix(logged[line], "0 ") {
				t.Errorf("the provision logged %q, want a line naming the git cache and the bytes it brought: %q", logged, named)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

// An issue pod's clone filled from the repository cache's bucket is in its origin's object format:
// the cache's first fill from the origin (Fetch) is what /packs lists, its pack and index in the
// bucket, and the pod downloads each of them, asks no /tar, and logs the bucket as its source.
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
