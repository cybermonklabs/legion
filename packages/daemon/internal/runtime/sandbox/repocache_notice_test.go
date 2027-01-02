package sandbox

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type fetchAsks struct {
	mu   sync.Mutex
	seen []string
}

func (f *fetchAsks) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

func noticeCache(t *testing.T, branch string) (*httptest.Server, *fetchAsks) {
	t.Helper()
	asks := &fetchAsks{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(workspace.CacheRepositoryHeader, cacheRepo.String())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			_ = json.NewEncoder(w).Encode(repocache.Health{Ready: true, DefaultBranchOnly: true, Repo: cacheRepo.String(), Head: "0123abcd", Branch: branch})
		case r.Method == http.MethodPost && r.URL.Path == "/fetch":
			asks.mu.Lock()
			asks.seen = append(asks.seen, r.URL.RawQuery+" credential="+r.Header.Get("Authorization"))
			asks.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, asks
}

func TestAPushNoticeAsksTheCachePodToFetch(t *testing.T) {
	t.Parallel()
	served, asks := noticeCache(t, "main")
	g := newRig(t, nil, withCacheDial((&podNetwork{routes: map[string]string{"10.0.0.5:8418": served.Listener.Addr().String()}}).dial))
	readyCache(t, g, "10.0.0.5")
	var notifier runtime.RepositoryCacheNotifier = g.r

	notifier.NoteRepositoryChange(cacheRepo, "main")

	g.eventually("the cache pod asked to fetch", func() bool { return len(asks.all()) == 1 })
	if got := asks.all(); got[0] != "branch=main credential=" {
		t.Errorf("the cache pod was asked %q, want POST /fetch?branch=main with no credential", got)
	}
}

func TestEveryNoticeForTheCachesRepositoryReachesItsPod(t *testing.T) {
	t.Parallel()
	served, asks := noticeCache(t, "main")
	g := newRig(t, nil, withCacheDial((&podNetwork{routes: map[string]string{"10.0.0.5:8418": served.Listener.Addr().String()}}).dial))
	readyCache(t, g, "10.0.0.5")
	g.r.readCacheHealth(g.ctx)

	// The health read names main; after a rename to trunk it is old until the next read.
	g.r.NoteRepositoryChange(cacheRepo, "")
	g.r.NoteRepositoryChange(cacheRepo, "trunk")
	g.r.NoteRepositoryChange(ghrepo.MustParse("acme/gadgets"), "main")

	g.eventually("the cache pod asked to fetch twice", func() bool { return len(asks.all()) >= 2 })
	time.Sleep(100 * time.Millisecond)
	got := asks.all()
	slices.Sort(got)
	if want := []string{" credential=", "branch=trunk credential="}; !slices.Equal(got, want) {
		t.Errorf("the cache pod was asked %q, want %q: the cache, not a health read that a rename made old, judges the branch, and acme/gadgets has no cache", got, want)
	}
}
