package workspace

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// historyDigestOf is the digest of the history the bare repository dir holds, as the repository
// cache vouches for it.
func historyDigestOf(t *testing.T, dir string) string {
	t.Helper()
	files, err := HistoryOf(dir, 20)
	if err != nil {
		t.Fatal(err)
	}
	return HistoryDigest(files)
}

// fsckCalls is how many `git fsck` run ran.
func fsckCalls(run *recordingRunner) int {
	n := 0
	for _, call := range run.Calls() {
		if slices.Contains(call.Argv, "fsck") {
			n++
		}
	}
	return n
}

// A fill takes the repository cache's check of the history it streamed, and runs no `git fsck`, only
// where the cache vouched for that history and the clone holds exactly it. Every other fill runs
// the check, and one whose history is not whole fails, whatever the cache vouched for.
func TestAFillTakesOnlyTheHistoryTheCacheVouchedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// streamed is the bare repository the tar holds, and vouched the digest its answer names.
		streamed func(t *testing.T, remote string) string
		vouched  func(t *testing.T, remote, streamed string) string
		taken    bool
		says     string
	}{
		{
			name:     "a vouched history the clone holds exactly",
			streamed: cacheOf,
			vouched:  func(t *testing.T, _, streamed string) string { return historyDigestOf(t, streamed) },
			taken:    true,
		},
		{
			name:     "no vouched history",
			streamed: cacheOf,
			vouched:  func(*testing.T, string, string) string { return "" },
		},
		{
			name:     "a vouched history of another repository",
			streamed: cacheOf,
			// seedRemote copies one template per default branch, so another branch is another history.
			vouched: func(t *testing.T, _, _ string) string {
				return historyDigestOf(t, cacheOf(t, seedRemote(t, t.TempDir(), "trunk")))
			},
		},
		{
			name:     "a whole history vouched for and a history with an object missing streamed",
			streamed: incompleteCacheOf,
			vouched:  func(t *testing.T, remote, _ string) string { return historyDigestOf(t, cacheOf(t, remote)) },
			says:     "the repository cache's history is not whole",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			// The seeded remote's history holds no blob for incompleteCacheOf to drop.
			pushRemoteBranch(t, run.remote, "main", "history.txt")
			streamed := tc.streamed(t, run.remote)
			vouched := tc.vouched(t, run.remote, streamed)
			cache := &fakeCache{body: cacheTar(t, streamed), verified: vouched}
			gitDir := filepath.Join(t.TempDir(), "widgets.git")

			report, err := StreamCache(context.Background(), run, cacheStream(cache.serve(t), newTestClock(), func(string) {}), gitDir)
			if tc.says != "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("StreamCache = %v, want %q", err, tc.says)
				}
				if checks := fsckCalls(run); checks != 1 {
					t.Errorf("StreamCache ran git fsck %d times, want once", checks)
				}
				return
			}
			if err != nil {
				t.Fatalf("StreamCache: %v", err)
			}
			want, checks := "", 1
			if tc.taken {
				want, checks = vouched, 0
			}
			if report.VouchedHistory != want {
				t.Errorf("StreamCache reported the vouched history %q, want %q", report.VouchedHistory, want)
			}
			if got := fsckCalls(run); got != checks {
				t.Errorf("StreamCache ran git fsck %d times, want %d", got, checks)
			}
			if got := historyDigestOf(t, gitDir); got != historyDigestOf(t, streamed) {
				t.Errorf("the clone holds the history %s, want the streamed %s", got, historyDigestOf(t, streamed))
			}
			runSetup(t, gitDir, "git", "--git-dir="+gitDir, "fsck", "--connectivity-only")
		})
	}
}

// A history's digest names its refs and its packs: a ref moved, or a pack another, gives another.
func TestAHistoryDigestNamesItsRefsAndItsPacks(t *testing.T) {
	t.Parallel()
	remote := seedRemote(t, t.TempDir(), "main")
	cache := cacheOf(t, remote)
	before := historyDigestOf(t, cache)
	if again := historyDigestOf(t, cache); again != before {
		t.Fatalf("the digest of one history is %s and then %s", before, again)
	}
	head := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "main"))
	next := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "commit-tree", head+"^{tree}", "-p", head, "-m", "next"))
	runSetup(t, cache, "git", "--git-dir="+cache, "update-ref", "refs/heads/main", next)
	if moved := historyDigestOf(t, cache); moved == before {
		t.Errorf("the digest stayed %s with main moved", before)
	}
	// seedRemote copies one template per default branch, so another branch is another history.
	other := cacheOf(t, seedRemote(t, t.TempDir(), "trunk"))
	if historyDigestOf(t, other) == before {
		t.Errorf("another repository's history has the digest %s too", before)
	}
}
