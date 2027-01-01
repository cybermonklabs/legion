package workspace

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const listedTip = "0123456789abcdef0123456789abcdef01234567"

func TestStreamCacheNamesItsTipAndWaitsWhileTheCacheFetchesIt(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	served := &fakeCache{body: cacheTar(t, cacheOf(t, run.remote)), fetching: 2}
	url := served.serve(t)
	clock := newTestClock()
	var logged []string
	stream := cacheStream(url, clock, func(line string) { logged = append(logged, line) })
	stream.Tip = listedTip

	if _, err := StreamCache(context.Background(), run, stream, filepath.Join(t.TempDir(), "widgets.git")); err != nil {
		t.Fatalf("StreamCache: %v", err)
	}
	if want := []string{listedTip, listedTip, listedTip}; !slices.Equal(served.tips, want) || served.tarAsked != 1 {
		t.Fatalf("StreamCache asked /healthz with tips %q and /tar %d times, want %q then one tar", served.tips, served.tarAsked, want)
	}
	if want := []time.Duration{CachePoll, CachePoll}; !slices.Equal(clock.waits, want) {
		t.Errorf("StreamCache waited %v, want %v: one poll for each answer that the cache fetched the tip", clock.waits, want)
	}
	if len(served.healthCredentials) != 0 {
		t.Errorf("the health polls carried %q, want no credential", served.healthCredentials)
	}
	want := "waiting for the repository cache " + url + " to be ready: it fetches " + listedTip + ", the tip GitHub named"
	if !slices.Equal(logged, []string{want}) {
		t.Errorf("StreamCache logged %q, want %q once", logged, want)
	}
}

func TestStreamCacheTakesTheCloneAsItIsOnceTheCachesFetchRunsPastItsBound(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	served := &fakeCache{body: cacheTar(t, cacheOf(t, run.remote)), fetching: 1 << 30}
	url := served.serve(t)
	clock := newTestClock()
	var logged []string
	stream := cacheStream(url, clock, func(line string) { logged = append(logged, line) })
	stream.Tip = listedTip

	if _, err := StreamCache(context.Background(), run, stream, filepath.Join(t.TempDir(), "widgets.git")); err != nil {
		t.Fatalf("StreamCache: %v", err)
	}
	var waited time.Duration
	for _, wait := range clock.waits {
		waited += wait
	}
	if waited != CacheFetchWait {
		t.Errorf("StreamCache paused %s in all on the cache's fetch, want %s: no pause runs past the bound counted from the first ask that found the fetch", waited, CacheFetchWait)
	}
	if last := served.tips[len(served.tips)-1]; last != "" || served.tarAsked != 1 {
		t.Errorf("StreamCache's last /healthz named the tip %q and it asked /tar %d times, want no tip and one tar", last, served.tarAsked)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.Contains(line, "the repository cache "+url+" fetched "+listedTip+" for over "+CacheFetchWait.String())
	}) {
		t.Errorf("StreamCache logged %q, want the bound it gave the cache's fetch", logged)
	}
}

func TestTheFillNamesTheTipItListedToTheRepositoryCache(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pushRemoteBranch(t, run.remote, "main", "history.txt")
	served := &fakeCache{body: cacheTar(t, cacheOf(t, run.remote))}
	url := served.serve(t)
	clock := newTestClock()

	if _, err := fillIssueClone(t, run, clock, issuePodRemote(t, staticToken(testInstallationToken), url, clock, func(string) {})); err != nil {
		t.Fatalf("the fill: %v", err)
	}
	tip := strings.TrimSpace(runSetup(t, run.remote, "git", "--git-dir="+run.remote, "rev-parse", "main"))
	if len(served.tips) == 0 || served.tips[0] != tip {
		t.Errorf("the fill asked /healthz with tips %q, want GitHub's main %s, which it listed before the cache", served.tips, tip)
	}
}
