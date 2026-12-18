package workspace

import (
	"context"
	"os"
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

// headOf is the commit main names in the bare repository dir.
func headOf(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(runSetup(t, dir, "git", "--git-dir="+dir, "rev-parse", "refs/heads/main"))
}

// withExtraRef is the bare repository dir with refs/heads/extra naming the commit main names, and
// nothing else changed.
func withExtraRef(t *testing.T, dir string) string {
	t.Helper()
	runSetup(t, dir, "git", "--git-dir="+dir, "update-ref", "refs/heads/extra", headOf(t, dir))
	return dir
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
		{
			name:     "a vouched history whose pack the transfer damaged inside, its checksum kept",
			streamed: corruptCacheOf,
			vouched:  func(t *testing.T, _, streamed string) string { return historyDigestOf(t, streamed) },
			says:     "which does not verify",
		},
		{
			name:     "a vouched history of one ref more than the clone holds",
			streamed: cacheOf,
			vouched: func(t *testing.T, _, streamed string) string {
				files, err := HistoryOf(streamed, 20)
				if err != nil {
					t.Fatal(err)
				}
				return HistoryDigest(append(files, HistoryFile{Name: "refs/heads/extra", Sum: RefSum([]byte(headOf(t, streamed) + "\n"))}))
			},
		},
		{
			name:     "a clone of one ref more than the vouched history",
			streamed: func(t *testing.T, remote string) string { return withExtraRef(t, cacheOf(t, remote)) },
			vouched:  func(t *testing.T, remote, _ string) string { return historyDigestOf(t, cacheOf(t, remote)) },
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
				// "not whole" is git fsck's refusal, and "does not verify" pack-check's, ahead of it.
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("StreamCache = %v, want %q", err, tc.says)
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

// A clone that holds a ref no digest names, one whose own name or whose directory's name
// CacheEntry refuses, is not the history the cache vouched for, whatever the digest of what the
// digest does name: git reads that ref, so the fill runs `git fsck`, which refuses a ref of a
// missing object.
func TestAFillWithARefNoDigestNamesRunsTheCheck(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"refs/heads/tmp_local", "refs/heads/tmp_dir/main", "refs/heads/incoming-dir/main"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			streamed := cacheOf(t, run.remote)
			gitDir := filepath.Join(t.TempDir(), "widgets.git")
			runSetup(t, filepath.Dir(gitDir), "git", "init", "--bare", "--quiet", gitDir)
			planted := filepath.Join(gitDir, filepath.FromSlash(ref))
			if err := os.MkdirAll(filepath.Dir(planted), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(planted, []byte(strings.Repeat("ab", 20)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cache := &fakeCache{body: cacheTar(t, streamed), verified: historyDigestOf(t, streamed)}

			report, err := StreamCache(context.Background(), run, cacheStream(cache.serve(t), newTestClock(), func(string) {}), gitDir)
			if err == nil || !strings.Contains(err.Error(), "the repository cache's history is not whole") {
				t.Fatalf("StreamCache = %v, want git fsck's refusal", err)
			}
			if report.VouchedHistory != "" || !strings.Contains(report.VouchMissed, ref) {
				t.Errorf("StreamCache reported the vouched history %q and the miss %q, want none taken and %s named", report.VouchedHistory, report.VouchMissed, ref)
			}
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
