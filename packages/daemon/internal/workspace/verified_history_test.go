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
			runSetup(t, filepath.Dir(gitDir), "git", "init", "--bare", "--quiet", gitDir)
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

// A history's digest names each of its refs and each of its packs and indexes, in no order: a ref
// moved, a pack or an index of other bytes, or a file renamed gives another digest, and the same
// files listed in another order give the same one.
func TestAHistoryDigestNamesItsRefsAndItsPacks(t *testing.T) {
	t.Parallel()
	remote := seedRemote(t, t.TempDir(), "main")
	cache := cacheOf(t, remote)
	files, err := HistoryOf(cache, 20)
	if err != nil {
		t.Fatal(err)
	}
	before := HistoryDigest(files)
	reversedFiles := slices.Clone(files)
	slices.Reverse(reversedFiles)
	if reversed := HistoryDigest(reversedFiles); reversed != before {
		t.Errorf("the same files in another order have the digest %s, not %s", reversed, before)
	}
	changed := func(what string, keep func(HistoryFile) bool, edit func(HistoryFile) HistoryFile) {
		t.Helper()
		edited, found := slices.Clone(files), false
		for i, file := range edited {
			if keep(file) && !found {
				edited[i], found = edit(file), true
			}
		}
		if !found {
			t.Fatalf("the cache holds no file for %s: %v", what, files)
		}
		if HistoryDigest(edited) == before {
			t.Errorf("the digest stayed %s with %s", before, what)
		}
	}
	otherSum := func(file HistoryFile) HistoryFile { file.Sum = strings.Repeat("0", len(file.Sum)); return file }
	changed("a pack of other bytes", func(file HistoryFile) bool { return strings.HasSuffix(file.Name, ".pack") }, otherSum)
	changed("an index of other bytes", func(file HistoryFile) bool { return strings.HasSuffix(file.Name, ".idx") }, otherSum)
	changed("a ref renamed", func(file HistoryFile) bool { return file.Name == "refs/heads/main" || file.Name == "packed-refs" },
		func(file HistoryFile) HistoryFile { file.Name += "-renamed"; return file })

	head := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "main"))
	next := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "commit-tree", head+"^{tree}", "-p", head, "-m", "next"))
	runSetup(t, cache, "git", "--git-dir="+cache, "update-ref", "refs/heads/main", next)
	if moved := historyDigestOf(t, cache); moved == before {
		t.Errorf("the digest stayed %s with main moved", before)
	}
}
