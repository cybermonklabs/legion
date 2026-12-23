package repocache

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// ran is how many commands the runner ran whose argv holds word.
func (r *testRunner) ran(word string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, argv := range r.argv {
		if slices.Contains(argv, word) {
			n++
		}
	}
	return n
}

// tick is one tick of Serve's loop on c: its refresh, then the check of its history.
func tick(ctx context.Context, c *cache) error {
	err := c.refresh(ctx)
	c.checkHistory(ctx)
	return err
}

// A cache is ready, and streams, while it checks its whole history: a cache on a volume that keeps
// no snapshot checked before says so, and until that check ends /tar vouches for no history; once
// it ends /tar vouches for the history it checked.
func TestACheckOfTheWholeHistoryHoldsNoReadiness(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	run.instead("fsck", func(ctx context.Context, command workspace.Command) (workspace.Result, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return workspace.Result{}, ctx.Err()
		}
		return run.runner.Run(ctx, command)
	})
	c := start(t, testOptions(t, run))
	testwait.Receive(t, "the cache's check of its whole history", started)
	c.ready(t)
	if !logged(c.log.all(), "the cache keeps no snapshot of "+c.dir()+" checked whole, so /tar vouches for none until a check ends") {
		t.Errorf("the cache logged %q, want the line that it keeps no snapshot checked whole", c.log.all())
	}
	vouched := func() string {
		response := c.get(t, "/tar", c.bearer(t))
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("/tar answered %s", response.Status)
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatal(err)
		}
		return response.Header.Get(workspace.VerifiedHistoryHeader)
	}
	if got := vouched(); got != "" {
		t.Fatalf("/tar vouched for %s while the check of the history ran", got)
	}
	close(release)
	testwait.Eventually(t, "the cache's check of its whole history to end", func() bool { return checkedLine(c.log.all(), c.dir(), "the whole history") })
	if got := vouched(); got == "" {
		t.Errorf("/tar vouched for no history once the check ended")
	}
}

// fill is an issue pod's fill of a clone from the cache c serves at url, with a runner of its own:
// its report, and how many `git fsck` it ran.
func fill(t *testing.T, remote, url string) (workspace.StreamReport, int, error) {
	t.Helper()
	pod := newTestRunner(t, remote)
	gitDir := filepath.Join(t.TempDir(), "widgets.git")
	git(t, filepath.Dir(gitDir), "init", "--bare", "--quiet", "--object-format="+git(t, remote, "--git-dir="+remote, "rev-parse", "--show-object-format"), gitDir)
	report, err := workspace.StreamCache(context.Background(), pod, workspace.CacheStream{
		Repo: ghrepo.MustParse("acme/widgets"), URL: url, Token: testCacheToken,
		Log: func(string) {}, Clock: clock.Real(), Bound: workspace.FetchTimeout,
	}, gitDir)
	if err == nil {
		git(t, gitDir, "--git-dir="+gitDir, "fsck", "--connectivity-only")
	}
	return report, pod.ran("fsck"), err
}

// checkedLine is whether lines hold the line the cache logs for a check of its history that
// succeeded, how naming whether it checked the whole history or only what is new since the history
// it checked before.
func checkedLine(lines []string, dir, how string) bool {
	return logged(lines, "checked the history of "+dir+" whole ("+how)
}

// The cache checks its clone's history once for each snapshot it serves, the whole of it after a
// fill or a repack and only what a fetch added after that, and vouches for that snapshot on each
// /tar; an issue pod's fill then runs no `git fsck` of its own. A cache made again on the volume
// keeps what it checked. It does so for a repository of each object format.
func TestTheCacheChecksItsHistoryOnceAndVouchesForIt(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) { cacheChecksItsHistoryOnce(t, format) })
	}
}

func cacheChecksItsHistoryOnce(t *testing.T, format string) {
	remote := newRemoteIn(t, format)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()

	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	if first == nil || !checkedLine(log.all(), c.dir, "the whole history") {
		t.Fatalf("the first refresh recorded %+v and logged %q, want the whole history checked", first, log.all())
	}
	report, checks, err := fill(t, remote, server.URL)
	if err != nil || report.VouchedHistory != first.Digest || checks != 0 {
		t.Fatalf("the fill reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, first.Digest)
	}

	advance(t, remote, "a fetch's worth")
	fscks := run.ran("fsck")
	if err := tick(ctx, c); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	second := c.verified.Load()
	if second == nil || second.Digest == first.Digest || !checkedLine(log.all(), c.dir, "since "+first.Digest) || run.ran("fsck") != fscks {
		t.Fatalf("after a fetch the cache recorded %+v, ran git fsck %d more times and logged %q; want only what the fetch added checked", second, run.ran("fsck")-fscks, log.all())
	}
	if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != second.Digest || checks != 0 {
		t.Fatalf("the fill after the fetch reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, second.Digest)
	}

	c.lastRepack = time.Now().Add(-repackEvery - time.Hour)
	advance(t, remote, "a repack's worth")
	fscks = run.ran("fsck")
	if err := tick(ctx, c); err != nil {
		t.Fatalf("third refresh: %v", err)
	}
	if run.repacks() == 0 || run.ran("fsck") != fscks+1 {
		t.Fatalf("the due refresh ran %d repacks and git fsck %d more times, want a repack and the whole history checked once", run.repacks(), run.ran("fsck")-fscks)
	}
	third := c.verified.Load()
	if third == nil {
		t.Fatalf("the due refresh recorded no checked history; it logged %q", log.all())
	}
	if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != third.Digest || checks != 0 {
		t.Fatalf("the fill after the repack reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, third.Digest)
	}

	left := filepath.Join(opts.Root, historyCheckPrefix+"killed")
	if err := os.MkdirAll(filepath.Join(left, "repo.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	restarted := cacheOn(t, opts)
	restarted.loadVerified(ctx)
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("the check a killed process left at %s is still there (%v)", left, err)
	}
	restarted.lock.Lock()
	restarted.narrowed = true
	restarted.lock.Unlock()
	checksBefore, revListsBefore := run.ran("fsck"), run.ran("rev-list")
	restarted.verifyHistory(ctx)
	if got := restarted.verified.Load(); got == nil || got.Digest != third.Digest || run.ran("fsck") != checksBefore || run.ran("rev-list") != revListsBefore {
		t.Fatalf("a cache made again recorded %+v and checked again (%d fsck, %d rev-list), want %s kept with no check", got, run.ran("fsck")-checksBefore, run.ran("rev-list")-revListsBefore, third.Digest)
	}
}

// A clone whose history is not whole, where the cache keeps no snapshot it checked before, is
// vouched for by no /tar, so an issue pod's fill checks it and fails.
func TestTheCacheVouchesForNoHistoryThatIsNotWhole(t *testing.T) {
	remote := newRemote(t)
	advance(t, remote, "a second commit")
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	dropABlob(t, c.dir)
	c.checkHistory(ctx)
	if got := c.verified.Load(); got != nil {
		t.Fatalf("the cache recorded the checked history %+v of a clone that lost a blob", got)
	}
	if !logged(log.all(), "the history of "+c.dir+" is not checked whole, so /tar vouches for none: ") {
		t.Errorf("the cache logged %q, want the failed check", log.all())
	}
	response, err := http.DefaultClient.Do(tarRequest(t, server.URL))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if vouched := response.Header.Get(workspace.VerifiedHistoryHeader); vouched != "" {
		t.Errorf("/tar vouched for %s", vouched)
	}
	if _, checks, err := fill(t, remote, server.URL); err == nil || !strings.Contains(err.Error(), "the repository cache's history is not whole") || checks != 1 {
		t.Fatalf("the fill ran git fsck %d times and answered %v, want one check that refuses the history", checks, err)
	}
}

// What a fetch added is checked before /tar vouches for it: a new pack whose commit reaches a blob
// the clone lacks fails the check from the history checked before, then the whole check, and the
// cache records no new snapshot: it keeps the one it checked before.
func TestTheCacheChecksWhatAFetchAddedBeforeItVouches(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	first := c.verified.Load()
	if first == nil {
		t.Fatalf("the refresh recorded no checked history; it logged %q", log.all())
	}

	missing := strings.Repeat("ab", 20)
	tree := gitWithInput(t, c.dir, "100644 blob "+missing+"\tlost.txt\n", "mktree", "--missing")
	head := git(t, c.dir, "--git-dir="+c.dir, "rev-parse", "refs/heads/main")
	commit := git(t, c.dir, "--git-dir="+c.dir, "commit-tree", tree, "-p", head, "-m", "a fetch that lost a blob")
	git(t, c.dir, "--git-dir="+c.dir, "update-ref", "refs/heads/main", commit)
	gitWithInput(t, c.dir, commit+"\n"+tree+"\n", "pack-objects", "--quiet", filepath.Join(c.dir, "objects", "pack", "pack"))
	revLists, fscks := run.ran("rev-list"), run.ran("fsck")
	c.verifyHistory(ctx)

	if got := c.verified.Load(); got == nil || got.Digest != first.Digest {
		t.Fatalf("the cache recorded %+v for a ref whose history lacks %s, want %s kept", got, missing, first.Digest)
	}
	if run.ran("rev-list") != revLists+1 || run.ran("fsck") != fscks+1 {
		t.Errorf("the cache ran %d rev-list and %d fsck, want the check from the history checked before, then the whole one", run.ran("rev-list")-revLists, run.ran("fsck")-fscks)
	}
	if !logged(log.all(), "the check of the history of "+c.dir+" since the one checked before failed, so it is checked whole: ") {
		t.Errorf("the cache logged %q, want the failed check from the history checked before", log.all())
	}
}

// The cache vouches only for what /tar streams: a history that is whole in its clone only through a
// loose object, through a ref /tar leaves out, or through a pack of a checked pack's name and other
// bytes is checked in a repository of the streamed files and found not whole, so the cache records
// no new snapshot, and /tar goes on streaming the one it checked before, whole, with its digest.
func TestTheCacheVouchesOnlyForWhatTarStreams(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, dir string)
	}{
		{"a commit main names that the clone holds loose", func(t *testing.T, dir string) {
			head := git(t, dir, "--git-dir="+dir, "rev-parse", "refs/heads/main")
			commit := git(t, dir, "--git-dir="+dir, "commit-tree", head+"^{tree}", "-p", head, "-m", "loose")
			git(t, dir, "--git-dir="+dir, "update-ref", "refs/heads/main", commit)
		}},
		{"a ref /tar leaves out that shadows a packed ref of a missing commit", func(t *testing.T, dir string) {
			head := git(t, dir, "--git-dir="+dir, "rev-parse", "refs/heads/main")
			git(t, dir, "--git-dir="+dir, "update-ref", "refs/heads/main", head)
			if err := os.WriteFile(filepath.Join(dir, "packed-refs"), []byte(strings.Repeat("ab", 20)+" refs/heads/tmp_main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "refs", "heads", "tmp_main"), []byte(head+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a pack of the checked pack's name whose bytes lack a blob", func(t *testing.T, dir string) {
			old := packNames(t, dir)
			dropABlob(t, dir)
			renamePacks(t, dir, old)
		}},
		{"a symbolic ref to a ref that is not there, which for-each-ref leaves out", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "refs", "heads", "extra"), []byte("ref: refs/heads/absent\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := newRemote(t)
			advance(t, remote, "a second commit")
			run := newTestRunner(t, remote)
			opts := testOptions(t, run)
			log := &syncLog{}
			opts.Log = log.log
			c := cacheOn(t, opts)
			server := httptest.NewServer(c.handler())
			t.Cleanup(server.Close)
			ctx := context.Background()
			if err := tick(ctx, c); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			first := c.verified.Load()
			if first == nil {
				t.Fatalf("the refresh recorded no checked history; it logged %q", log.all())
			}
			before := git(t, c.dir, "--git-dir="+c.dir, "rev-parse", "refs/heads/main")

			tc.damage(t, c.dir)
			c.checkHistory(ctx)
			if got := c.verified.Load(); got == nil || got.Digest != first.Digest {
				t.Fatalf("the cache recorded %+v for a history /tar does not stream whole, want %s kept; it logged %q", got, first.Digest, log.all())
			}
			if !logged(log.all(), "the history of "+c.dir+" is not checked whole, so /tar keeps streaming the snapshot checked before, "+first.Digest+": ") {
				t.Errorf("the cache logged %q, want the failed check", log.all())
			}
			if head, vouched := tarHead(t, server.URL); head != before || vouched != first.Digest {
				t.Errorf("/tar streamed main at %s vouched for %q, want the snapshot checked before: %s vouched for %s", head, vouched, before, first.Digest)
			}
			if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != first.Digest || checks != 0 {
				t.Fatalf("the fill reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, first.Digest)
			}
		})
	}
}

// A check from the history checked before that fails is not the end: the whole check that follows
// it decides, and a whole history is recorded and vouched for.
func TestAFailedCheckSinceTheLastOneFallsBackToAWholeCheck(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	advance(t, remote, "a fetch's worth")
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	run.instead("rev-list", func(context.Context, workspace.Command) (workspace.Result, error) {
		return workspace.Result{ExitCode: 128, Stderr: "fatal: a stand-in failure\n"}, nil
	})
	fscks := run.ran("fsck")
	c.checkHistory(ctx)
	got := c.verified.Load()
	if got == nil || run.ran("fsck") != fscks+1 || !checkedLine(log.all(), c.dir, "the whole history") {
		t.Fatalf("the cache recorded %+v, ran git fsck %d more times and logged %q; want the whole history checked and recorded", got, run.ran("fsck")-fscks, log.all())
	}
	if vouched := tarVouched(t, server.URL); vouched != got.Digest {
		t.Errorf("/tar vouched for %q, want %s", vouched, got.Digest)
	}
}

// A cache removes the history checks a killed process left in its own root, read literally: a root
// named like a pattern (cache[1]) has its own removed, and a sibling the pattern would match
// (cache1) keeps its.
func TestALeftHistoryCheckIsRemovedUnderTheRootAlone(t *testing.T) {
	parent := t.TempDir()
	root, sibling := filepath.Join(parent, "cache[1]"), filepath.Join(parent, "cache1")
	own, theirs := filepath.Join(root, historyCheckPrefix+"killed"), filepath.Join(sibling, historyCheckPrefix+"killed")
	for _, dir := range []string{own, theirs} {
		if err := os.MkdirAll(filepath.Join(dir, "repo.git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	opts := testOptions(t, newTestRunner(t, newRemote(t)))
	opts.Root = root
	opts.Log = (&syncLog{}).log
	cacheOn(t, opts).loadVerified(context.Background())
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Errorf("the check left in the root at %s is still there (%v)", own, err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("the check left beside the root at %s is gone: %v", theirs, err)
	}
}

// A record read back names the size of an object name of a format git writes, 20 bytes in a SHA-1
// repository and 32 in a SHA-256 one, and each tip and pack checksum it names has twice that many
// hex digits. A record of any other size, or with a tip of the other format's length, is no record
// keepVerified writes, so the next check reads the clone's whole history.
func TestARecordReadBackNamesTheHashSizeOfAFormat(t *testing.T) {
	t.Parallel()
	record := func(size, tipDigits int) verifiedHistory {
		return verifiedHistory{
			Digest:   "sha256:" + strings.Repeat("c", 64),
			HashSize: size,
			Packs:    []string{"objects/pack/pack-" + strings.Repeat("a", 2*size) + ".pack " + strings.Repeat("d", 2*size)},
			Tips:     []string{strings.Repeat("e", tipDigits)},
		}
	}
	for _, row := range []struct{ size, tipDigits int }{{20, 40}, {32, 64}} {
		if err := record(row.size, row.tipDigits).check(); err != nil {
			t.Errorf("a record of %d-byte names with a %d-digit tip: %v, want it read", row.size, row.tipDigits, err)
		}
	}
	for _, size := range []int{0, 19, 21, 31, 33, 64} {
		if err := record(size, 2*size).check(); err == nil || !strings.Contains(err.Error(), "hash size") {
			t.Errorf("a record of %d-byte names: %v, want its hash size refused", size, err)
		}
	}
	for _, row := range []struct{ size, tipDigits int }{{20, 64}, {32, 40}} {
		if err := record(row.size, row.tipDigits).check(); err == nil || !strings.Contains(err.Error(), "tip") {
			t.Errorf("a record of %d-byte names with a %d-digit tip: %v, want the tip refused", row.size, row.tipDigits, err)
		}
	}
}

// A default branch whose name ends in .pack is a ref, not a pack: the record the cache writes of its
// history names the clone's packs alone, so a cache made again on the volume reads it back and
// vouches with no new check.
func TestARecordOfABranchNamedLikeAPackIsReadBack(t *testing.T) {
	remote := newRemote(t)
	git(t, remote, "--git-dir="+remote, "branch", "-m", "main", "main.pack")
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	recorded := c.verified.Load()
	if recorded == nil {
		t.Fatalf("the refresh recorded no checked history; it logged %q", log.all())
	}
	for _, pack := range recorded.Packs {
		if !strings.HasPrefix(pack, "objects/pack/") {
			t.Errorf("the record names %q as a pack", pack)
		}
	}
	restarted := cacheOn(t, opts)
	restarted.loadVerified(ctx)
	if got := restarted.verified.Load(); got == nil || got.Digest != recorded.Digest {
		t.Fatalf("a cache made again read back %+v, want %s; it logged %q", got, recorded.Digest, log.all())
	}
}

// After a fetch, /tar streams the snapshot the cache checked before, naming its digest, until the
// check of the new snapshot ends, and an issue pod's fill meanwhile takes that check and runs no
// `git fsck` of its own; once the check ends, /tar streams the new snapshot with its digest.
func TestTarServesTheCheckedSnapshotUntilTheNewOneIsChecked(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	opts.Log = (&syncLog{}).log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	before := git(t, remote, "--git-dir="+remote, "rev-parse", "main")
	if first == nil {
		t.Fatal("the first refresh recorded no checked history")
	}
	moved := advance(t, remote, "a fetch's worth")
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if head, vouched := tarHead(t, server.URL); head != before || vouched != first.Digest {
		t.Fatalf("after a fetch and before its check /tar streamed main at %s vouched for %q, want the snapshot checked before: %s vouched for %s", head, vouched, before, first.Digest)
	}
	if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != first.Digest || checks != 0 {
		t.Fatalf("the fill before the check reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, first.Digest)
	}
	c.checkHistory(ctx)
	second := c.verified.Load()
	if second == nil || second.Digest == first.Digest {
		t.Fatalf("after the second check the cache recorded %+v, want a snapshot other than %s", second, first.Digest)
	}
	if head, vouched := tarHead(t, server.URL); head != moved || vouched != second.Digest {
		t.Fatalf("after the check /tar streamed main at %s vouched for %q, want %s vouched for %s", head, vouched, moved, second.Digest)
	}
}

// The window this closes on a large repository: after a repack, whose packs no snapshot checked
// before holds, the cache checks the whole history for minutes. All that time /tar streams the
// snapshot it checked before with its digest, so an issue pod's fill runs no `git fsck`; once the
// check ends, /tar streams the repacked snapshot with its own.
func TestTarServesTheCheckedSnapshotWhileARepackIsCheckedWhole(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	before := git(t, remote, "--git-dir="+remote, "rev-parse", "main")
	if first == nil {
		t.Fatal("the first refresh recorded no checked history")
	}
	c.lastRepack = time.Now().Add(-repackEvery - time.Hour)
	moved := advance(t, remote, "a repack's worth")
	repacks := run.repacks()
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("the due refresh: %v", err)
	}
	if run.repacks() != repacks+1 {
		t.Fatalf("the due refresh ran %d repacks, want one", run.repacks()-repacks)
	}

	started, release := make(chan struct{}), make(chan struct{})
	run.instead("fsck", func(ctx context.Context, command workspace.Command) (workspace.Result, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return workspace.Result{}, ctx.Err()
		}
		return run.runner.Run(ctx, command)
	})
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		c.checkHistory(ctx)
	}()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		testwait.Receive(t, "the end of the cache's check of the repacked history", checked)
	})
	testwait.Receive(t, "the cache's check of the repacked history", started)
	if head, vouched := tarHead(t, server.URL); head != before || vouched != first.Digest {
		t.Fatalf("during the check of the repacked history /tar streamed main at %s vouched for %q, want the snapshot checked before: %s vouched for %s", head, vouched, before, first.Digest)
	}
	if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != first.Digest || checks != 0 {
		t.Fatalf("the fill during the check reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, first.Digest)
	}

	close(release)
	testwait.Receive(t, "the end of the cache's check of the repacked history", checked)
	second := c.verified.Load()
	if second == nil || second.Digest == first.Digest || !checkedLine(log.all(), c.dir, "the whole history") {
		t.Fatalf("after the check the cache recorded %+v and logged %q, want the repacked history checked whole", second, log.all())
	}
	if head, vouched := tarHead(t, server.URL); head != moved || vouched != second.Digest {
		t.Fatalf("after the check /tar streamed main at %s vouched for %q, want %s vouched for %s", head, vouched, moved, second.Digest)
	}
}

// A check that fails records nothing and drops nothing: /tar goes on streaming the snapshot checked
// before, whole, with its digest, and the cache logs the failure.
func TestAFailedCheckKeepsServingTheSnapshotCheckedBefore(t *testing.T) {
	remote := newRemote(t)
	advance(t, remote, "a second commit")
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	before := git(t, remote, "--git-dir="+remote, "rev-parse", "main")
	if first == nil {
		t.Fatal("the first refresh recorded no checked history")
	}
	advance(t, remote, "a fetch's worth")
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	dropABlob(t, c.dir)
	c.checkHistory(ctx)

	if got := c.verified.Load(); got == nil || got.Digest != first.Digest {
		t.Fatalf("after a failed check the cache recorded %+v, want %s kept", got, first.Digest)
	}
	if !logged(log.all(), "the history of "+c.dir+" is not checked whole, so /tar keeps streaming the snapshot checked before, "+first.Digest+": ") {
		t.Errorf("the cache logged %q, want the failed check", log.all())
	}
	if head, vouched := tarHead(t, server.URL); head != before || vouched != first.Digest {
		t.Fatalf("after a failed check /tar streamed main at %s vouched for %q, want the snapshot checked before: %s vouched for %s", head, vouched, before, first.Digest)
	}
	if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != first.Digest || checks != 0 {
		t.Fatalf("the fill after a failed check reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, first.Digest)
	}
}

// A cache made again on its volume streams, from its first answer, the snapshot the process before
// it checked last, with its digest, though that process's fetch moved the clone past it before it
// ended, and goes on until its own check of the clone ends.
func TestARestartedCacheServesTheSnapshotCheckedBefore(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	opts.Log = (&syncLog{}).log
	c := cacheOn(t, opts)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	before := git(t, remote, "--git-dir="+remote, "rev-parse", "main")
	if first == nil {
		t.Fatal("the first refresh recorded no checked history")
	}
	moved := advance(t, remote, "a fetch the process before made")
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}

	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	run.instead("--objects", func(ctx context.Context, command workspace.Command) (workspace.Result, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return workspace.Result{}, ctx.Err()
		}
		return run.runner.Run(ctx, command)
	})
	restarted := start(t, opts)
	testwait.Receive(t, "the restarted cache's check of what the fetch before it added", started)
	if head, vouched := tarHead(t, restarted.url); head != before || vouched != first.Digest {
		t.Fatalf("the restarted cache's /tar streamed main at %s vouched for %q, want the snapshot checked before: %s vouched for %s", head, vouched, before, first.Digest)
	}
	if logged(restarted.log.all(), "the cache keeps no snapshot of "+restarted.dir()+" checked whole") {
		t.Errorf("the restarted cache logged %q, want no line that it keeps no snapshot", restarted.log.all())
	}
	close(release)
	testwait.Eventually(t, "the restarted cache's check to end", func() bool {
		return checkedLine(restarted.log.all(), restarted.dir(), "since "+first.Digest)
	})
	if head, vouched := tarHead(t, restarted.url); head != moved || vouched == "" || vouched == first.Digest {
		t.Fatalf("after its check the restarted cache's /tar streamed main at %s vouched for %q, want %s vouched for a new snapshot", head, vouched, moved)
	}
}

// A volume a cache of an earlier release checked holds the record and no kept snapshot: a cache made
// again on it keeps the clone's own files as that snapshot, where the clone is still it, so /tar
// streams it with its digest after the next fetch moves the clone; a kept snapshot no record names
// is removed.
func TestACacheKeepsTheSnapshotAnEarlierReleaseRecorded(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	ctx := context.Background()
	if err := tick(ctx, cacheOn(t, opts)); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	before := git(t, remote, "--git-dir="+remote, "rev-parse", "main")
	kept := keptSnapshots(t, opts.Root)
	if len(kept) != 1 {
		t.Fatalf("the cache keeps %q, want the snapshot it checked", kept)
	}
	if err := os.RemoveAll(kept[0]); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(opts.Root, verifiedSnapshotPrefix+strings.Repeat("ab", 32))
	if err := os.MkdirAll(filepath.Join(stray, "repo.git"), 0o755); err != nil {
		t.Fatal(err)
	}

	c := cacheOn(t, opts)
	c.loadVerified(ctx)
	recorded := c.verified.Load()
	if recorded == nil || recorded.dir == "" {
		t.Fatalf("a cache made again on the volume recorded %+v, want the recorded snapshot kept; it logged %q", recorded, log.all())
	}
	if got := keptSnapshots(t, opts.Root); !slices.Equal(got, []string{filepath.Dir(recorded.dir)}) {
		t.Errorf("the volume keeps %q, want the recorded snapshot's alone", got)
	}
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	advance(t, remote, "a fetch's worth")
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if head, vouched := tarHead(t, server.URL); head != before || vouched != recorded.Digest {
		t.Fatalf("/tar streamed main at %s vouched for %q, want the recorded snapshot: %s vouched for %s", head, vouched, before, recorded.Digest)
	}
}

// The cache drops the snapshot it keeps, and /tar streams the clone itself, vouching for none of it
// until a check passes, where keeping it would stream history the default branch no longer reaches,
// or hold room on the volume: the default branch rewritten, a check of the default branch against
// it that git cannot answer, the clone removed for lack of space, and a repack, the daily one or a
// narrowing's, or a fetch that fails for lack of space, while the snapshot holds packs the clone
// does not, as after a repack whose check failed. Each drop is logged with its rule and reason.
func TestTheCacheDropsTheSnapshotItKeeps(t *testing.T) {
	// repackWithAFailedCheck repacks the clone and fails the check after it, so the snapshot kept
	// holds packs the clone no longer does.
	repackWithAFailedCheck := func(t *testing.T, c *cache, run *testRunner, remote string) {
		t.Helper()
		first := c.verified.Load()
		c.lastRepack = time.Now().Add(-repackEvery - time.Hour)
		advance(t, remote, "a repack's worth")
		run.instead("fsck", func(context.Context, workspace.Command) (workspace.Result, error) {
			return workspace.Result{ExitCode: 1, Stderr: "error: a stand-in failure\n"}, nil
		})
		if err := tick(context.Background(), c); err != nil {
			t.Fatalf("the due refresh: %v", err)
		}
		if got := c.verified.Load(); got == nil || got.Digest != first.Digest {
			t.Fatalf("after a repack whose check failed the cache recorded %+v, want %s kept", got, first.Digest)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, c *cache, run *testRunner, remote string)
		rule   string
		why    string
		fails  bool
	}{
		{"the default branch rewritten", func(t *testing.T, _ *cache, _ *testRunner, remote string) {
			forcePushMain(t, remote)
		}, dropRewritten, "the clone's default branch no longer reaches it", false},
		{"a check of the default branch against it that git cannot answer", func(t *testing.T, _ *cache, run *testRunner, remote string) {
			advance(t, remote, "a fetch's worth")
			run.instead("--max-count=1", func(context.Context, workspace.Command) (workspace.Result, error) {
				return workspace.Result{ExitCode: 128, Stderr: "fatal: a stand-in failure\n"}, nil
			})
		}, dropUnreadable, "the clone's default branch cannot be read against it: ", false},
		{"the clone removed for lack of space", func(t *testing.T, c *cache, run *testRunner, _ string) {
			// An interrupted fetch has the next refresh narrow again, and that repack finds no room.
			if err := c.mark(defaultBranchFetchFile); err != nil {
				t.Fatal(err)
			}
			run.instead("repack", func(context.Context, workspace.Command) (workspace.Result, error) {
				return workspace.Result{ExitCode: 128, Stderr: repackOutOfSpace(c.dir) + "\n"}, nil
			})
		}, dropOutOfSpace, "the clone was removed for lack of space", true},
		{"the daily repack while the snapshot holds packs the clone does not", func(t *testing.T, c *cache, run *testRunner, remote string) {
			repackWithAFailedCheck(t, c, run, remote)
			c.lastRepack = time.Now().Add(-repackEvery - time.Hour)
		}, dropUnheld, "it holds objects/pack/", false},
		{"a narrowing's repack while the snapshot holds packs the clone does not", func(t *testing.T, c *cache, run *testRunner, remote string) {
			repackWithAFailedCheck(t, c, run, remote)
			// An interrupted fetch has the next refresh narrow again; no daily repack is due.
			if err := c.mark(defaultBranchFetchFile); err != nil {
				t.Fatal(err)
			}
		}, dropUnheld, "it holds objects/pack/", false},
		{"a fetch out of space while the snapshot holds packs the clone does not", func(t *testing.T, c *cache, run *testRunner, remote string) {
			repackWithAFailedCheck(t, c, run, remote)
			run.instead("fetch", func(context.Context, workspace.Command) (workspace.Result, error) {
				return workspace.Result{ExitCode: 128, Stderr: fetchOutOfSpace + "\n"}, nil
			})
		}, dropUnheld, "it holds objects/pack/", true},
		{"a fresh fill out of space while the snapshot holds the removed clone's packs", func(t *testing.T, c *cache, run *testRunner, _ string) {
			if err := os.RemoveAll(c.dir); err != nil {
				t.Fatal(err)
			}
			run.instead("fetch", func(context.Context, workspace.Command) (workspace.Result, error) {
				return workspace.Result{ExitCode: 128, Stderr: fetchOutOfSpace + "\n"}, nil
			})
		}, dropUnheld, "it holds objects/pack/", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := newRemote(t)
			advance(t, remote, "a second commit")
			run := newTestRunner(t, remote)
			opts := testOptions(t, run)
			log := &syncLog{}
			opts.Log = log.log
			c := cacheOn(t, opts)
			server := httptest.NewServer(c.handler())
			t.Cleanup(server.Close)
			ctx := context.Background()
			if err := tick(ctx, c); err != nil {
				t.Fatalf("first refresh: %v", err)
			}
			first := c.verified.Load()
			if first == nil || len(keptSnapshots(t, opts.Root)) != 1 {
				t.Fatalf("the first refresh recorded %+v and kept %q, want the snapshot it checked kept", first, keptSnapshots(t, opts.Root))
			}

			tc.change(t, c, run, remote)
			if err := c.refresh(ctx); (err != nil) != tc.fails {
				t.Fatalf("the refresh answered %v, want a failure %t", err, tc.fails)
			}
			if got := c.verified.Load(); got != nil {
				t.Errorf("the cache recorded %+v, want the snapshot dropped", got)
			}
			if got := keptSnapshots(t, opts.Root); len(got) != 0 {
				t.Errorf("the volume keeps %q, want no snapshot", got)
			}
			if _, err := os.Stat(filepath.Join(opts.Root, verifiedHistoryFile)); !os.IsNotExist(err) {
				t.Errorf("the record of the checked history is still on the volume (%v)", err)
			}
			if !logged(log.all(), "dropped the snapshot of "+c.dir+" checked whole, "+first.Digest+", by the "+tc.rule+" rule, since "+tc.why) {
				t.Errorf("the cache logged %q, want the drop by the %s rule since %s", log.all(), tc.rule, tc.why)
			}
			if tc.fails {
				return
			}
			if _, vouched := tarHead(t, server.URL); vouched != "" {
				t.Errorf("/tar vouched for %s after the drop and before a check", vouched)
			}
			c.checkHistory(ctx)
			if _, vouched := tarHead(t, server.URL); vouched == "" || vouched == first.Digest {
				t.Errorf("/tar vouched for %q after the check, want the new snapshot's digest", vouched)
			}
		})
	}
}

// A fresh fill, of a clone the volume no longer holds, drops nothing, in the process that served
// the clone and in one made again on the volume: the filled history still reaches the snapshot
// checked before, which /tar goes on streaming with its digest until the fill's own check passes.
func TestAFreshFillKeepsServingTheSnapshotCheckedBefore(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted %t", restart), func(t *testing.T) {
			remote := newRemote(t)
			run := newTestRunner(t, remote)
			opts := testOptions(t, run)
			log := &syncLog{}
			opts.Log = log.log
			c := cacheOn(t, opts)
			ctx := context.Background()
			if err := tick(ctx, c); err != nil {
				t.Fatalf("first refresh: %v", err)
			}
			first := c.verified.Load()
			before := git(t, remote, "--git-dir="+remote, "rev-parse", "main")
			if first == nil {
				t.Fatal("the first refresh recorded no checked history")
			}
			fills := func() int {
				return len(slices.DeleteFunc(run.transfers(), func(transfer string) bool { return !inStaging(transfer, c.dir, "fetch") }))
			}
			filled := fills()
			if err := os.RemoveAll(c.dir); err != nil {
				t.Fatal(err)
			}
			if restart {
				c = cacheOn(t, opts)
				c.loadVerified(ctx)
			}
			server := httptest.NewServer(c.handler())
			t.Cleanup(server.Close)
			moved := advance(t, remote, "a fill's worth")
			if err := c.refresh(ctx); err != nil {
				t.Fatalf("the refresh that fills the clone afresh: %v", err)
			}
			if fills() != filled+1 {
				t.Fatalf("the refresh filled the clone %d times, want once afresh: %q", fills()-filled, run.transfers())
			}
			if head, vouched := tarHead(t, server.URL); head != before || vouched != first.Digest {
				t.Fatalf("after the fresh fill and before its check /tar streamed main at %s vouched for %q, want the snapshot checked before: %s vouched for %s; it logged %q", head, vouched, before, first.Digest, log.all())
			}
			c.checkHistory(ctx)
			if head, vouched := tarHead(t, server.URL); head != moved || vouched == "" || vouched == first.Digest {
				t.Fatalf("after the fill's check /tar streamed main at %s vouched for %q, want %s vouched for a new snapshot", head, vouched, moved)
			}
		})
	}
}

// A fetch that brought a rewritten default branch and was cut off before its check of the kept
// snapshot, as when its cache pod is replaced, leaves no old history streamed: the ending process
// forgets the snapshot at once and streams the clone, and the process after it drops the snapshot,
// by the rewritten rule, before it serves.
func TestAFetchCutOffAfterARewriteLeavesNoOldHistoryServed(t *testing.T) {
	remote := newRemote(t)
	advance(t, remote, "old")
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	if err := tick(context.Background(), c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	if first == nil {
		t.Fatal("the first refresh recorded no checked history")
	}
	rewritten := forcePushMain(t, remote)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	run.instead("--max-count=1", func(context.Context, workspace.Command) (workspace.Result, error) {
		cancel()
		return workspace.Result{}, context.Canceled
	})
	if err := c.refresh(ctx); err == nil {
		t.Fatal("the refresh cut off after its fetch answered nil")
	}
	if got := git(t, c.dir, "--git-dir="+c.dir, "rev-parse", "refs/heads/main"); got != rewritten {
		t.Fatalf("the cut-off fetch left main at %s, want the rewritten %s", got, rewritten)
	}
	if got := c.verified.Load(); got != nil {
		t.Errorf("the cut-off process still holds %+v, want the snapshot forgotten", got)
	}
	if head, vouched := tarHead(t, server.URL); head != rewritten || vouched != "" {
		t.Errorf("after the cut-off fetch /tar streamed main at %s vouched for %q, want the rewritten %s and no digest", head, vouched, rewritten)
	}
	if _, err := os.Stat(filepath.Join(opts.Root, verifiedHistoryFile)); err != nil || len(keptSnapshots(t, opts.Root)) != 1 {
		t.Fatalf("the cut-off process left the record %v and kept %q, want both for the next process to check", err, keptSnapshots(t, opts.Root))
	}

	restarted := cacheOn(t, opts)
	restarted.loadVerified(context.Background())
	if got := restarted.verified.Load(); got != nil {
		t.Errorf("the next process kept %+v, want the snapshot of the old history dropped", got)
	}
	if got := keptSnapshots(t, opts.Root); len(got) != 0 {
		t.Errorf("the volume keeps %q, want no snapshot", got)
	}
	if !logged(log.all(), "dropped the snapshot of "+c.dir+" checked whole, "+first.Digest+", by the "+dropRewritten+" rule, since the clone's default branch no longer reaches it") {
		t.Errorf("the next process logged %q, want the drop by the rewritten rule", log.all())
	}
}

// A kept snapshot whose files are not the recorded snapshot's, as one changed or removed by hand,
// is removed and kept again from the clone while the clone is still that snapshot: at the cache's
// start, and at the next check while it serves.
func TestADamagedKeptSnapshotIsKeptAgainFromTheClone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		damage  func(t *testing.T, gitDir string)
		restart bool
	}{
		{"at the start, a ref changed", func(t *testing.T, gitDir string) {
			if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/other\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"while it serves, the directory removed", func(t *testing.T, gitDir string) {
			if err := os.RemoveAll(filepath.Dir(gitDir)); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := newRemote(t)
			run := newTestRunner(t, remote)
			opts := testOptions(t, run)
			log := &syncLog{}
			opts.Log = log.log
			c := cacheOn(t, opts)
			ctx := context.Background()
			if err := tick(ctx, c); err != nil {
				t.Fatalf("first refresh: %v", err)
			}
			first := c.verified.Load()
			if first == nil || first.dir == "" {
				t.Fatalf("the first refresh recorded %+v, want a kept snapshot", first)
			}
			tc.damage(t, first.dir)
			if tc.restart {
				c = cacheOn(t, opts)
				c.loadVerified(ctx)
			} else {
				c.checkHistory(ctx)
			}
			got := c.verified.Load()
			if got == nil || got.Digest != first.Digest || got.dir == "" {
				t.Fatalf("the cache recorded %+v, want %s kept again; it logged %q", got, first.Digest, log.all())
			}
			if err := sameHistory(got.dir, *got); err != nil {
				t.Errorf("the snapshot kept again at %s is not the one recorded: %v", got.dir, err)
			}
			if !logged(log.all(), "the snapshot kept at "+filepath.Dir(first.dir)+" is not the one recorded, so ") {
				t.Errorf("the cache logged %q, want the damaged snapshot named", log.all())
			}
			if tc.restart {
				return
			}
			server := httptest.NewServer(c.handler())
			t.Cleanup(server.Close)
			if _, vouched := tarHead(t, server.URL); vouched != first.Digest {
				t.Errorf("/tar vouched for %q, want %s", vouched, first.Digest)
			}
		})
	}
}

// A record the cache cannot write switches nothing: /tar goes on streaming the snapshot the record
// on the volume names, whose files stay, the new snapshot's are removed, and a cache made again on
// the volume streams the same one. Memory names what the volume holds, so the next repack drops
// that snapshot by the unheld rule, and no third set of packs is left on the volume.
func TestAFailedRecordWriteKeepsTheSnapshotTheVolumeNames(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	log := &syncLog{}
	opts.Log = log.log
	c := cacheOn(t, opts)
	server := httptest.NewServer(c.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := tick(ctx, c); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := c.verified.Load()
	if first == nil || first.dir == "" {
		t.Fatalf("the first refresh recorded %+v, want a kept snapshot", first)
	}
	record := filepath.Join(opts.Root, verifiedHistoryFile)
	body, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	repackDue := func(what string) {
		t.Helper()
		c.lastRepack = time.Now().Add(-repackEvery - time.Hour)
		advance(t, remote, what)
		repacks := run.repacks()
		if err := c.refresh(ctx); err != nil {
			t.Fatalf("the refresh with %s: %v", what, err)
		}
		if run.repacks() != repacks+1 {
			t.Fatalf("the refresh with %s ran %d repacks, want one", what, run.repacks()-repacks)
		}
	}
	repackDue("a repack's worth")
	// A directory at the record's name takes no rename over it.
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(record, "in-the-way"), 0o755); err != nil {
		t.Fatal(err)
	}
	checkedLines := func() int {
		return len(slices.DeleteFunc(log.all(), func(line string) bool { return !checkedLine([]string{line}, c.dir, "") }))
	}
	checks := checkedLines()
	c.checkHistory(ctx)
	if !logged(log.all(), "record the verified history sha256:") {
		t.Fatalf("the cache logged %q, want the failed record write", log.all())
	}
	if checkedLines() != checks {
		t.Errorf("the cache logged %q, want no line that it checked a snapshot it did not switch to", log.all())
	}
	if got := c.verified.Load(); got == nil || got.Digest != first.Digest || got.dir != first.dir {
		t.Fatalf("the cache holds %+v, want %s kept at %s, as the volume's record names it", got, first.Digest, first.dir)
	}
	if got := keptSnapshots(t, opts.Root); !slices.Equal(got, []string{filepath.Dir(first.dir)}) {
		t.Errorf("the volume keeps %q, want the recorded snapshot's alone", got)
	}
	if _, vouched := tarHead(t, server.URL); vouched != first.Digest {
		t.Errorf("/tar vouched for %q, want %s", vouched, first.Digest)
	}

	// The volume as the next process finds it: the record names the snapshot before.
	if err := os.RemoveAll(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, body, 0o644); err != nil {
		t.Fatal(err)
	}
	restarted := cacheOn(t, opts)
	restarted.loadVerified(ctx)
	if got := restarted.verified.Load(); got == nil || got.Digest != first.Digest || got.dir != first.dir {
		t.Fatalf("a cache made again recorded %+v, want %s kept at %s", got, first.Digest, first.dir)
	}

	// The snapshot before the repack holds packs the clone no longer does: the next repack drops it.
	repackDue("a second repack's worth")
	if got := keptSnapshots(t, opts.Root); len(got) != 0 {
		t.Errorf("after the next repack the volume keeps %q, want no snapshot holding packs the clone does not", got)
	}
	if !logged(log.all(), "dropped the snapshot of "+c.dir+" checked whole, "+first.Digest+", by the "+dropUnheld+" rule, since it holds objects/pack/") {
		t.Errorf("the cache logged %q, want the drop by the unheld rule", log.all())
	}
}

// keptSnapshots is each directory under root that keeps a snapshot (verifiedSnapshotPrefix).
func keptSnapshots(t *testing.T, root string) []string {
	t.Helper()
	var kept []string
	for _, name := range mustReadDir(t, root) {
		if strings.HasPrefix(name, verifiedSnapshotPrefix) {
			kept = append(kept, filepath.Join(root, name))
		}
	}
	return kept
}

// tarHead is the default branch's head in the tar GET <url>/tar streams, and the digest its answer
// names in workspace.VerifiedHistoryHeader.
func tarHead(t *testing.T, url string) (string, string) {
	t.Helper()
	response, err := http.DefaultClient.Do(tarRequest(t, url))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/tar answered %s", response.Status)
	}
	unpacked, _ := unpack(t, response.Body)
	return git(t, unpacked, "--git-dir="+unpacked, "rev-parse", "refs/heads/main"), response.Header.Get(workspace.VerifiedHistoryHeader)
}

// tarVouched is the digest GET <url>/tar names in workspace.VerifiedHistoryHeader, its answer read
// whole.
func tarVouched(t *testing.T, url string) string {
	t.Helper()
	response, err := http.DefaultClient.Do(tarRequest(t, url))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/tar answered %s", response.Status)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	return response.Header.Get(workspace.VerifiedHistoryHeader)
}

// renamePacks gives the bare clone at dir's one pack and its index the names of the pack old named
// (packNames before a repack), and removes its reverse index: a pack of a checked pack's name and
// other bytes.
func renamePacks(t *testing.T, dir string, old []string) {
	t.Helper()
	packs := filepath.Join(dir, "objects", "pack")
	oldPack := ""
	for _, name := range old {
		if strings.HasSuffix(name, ".pack") {
			oldPack = strings.TrimSuffix(name, ".pack")
		}
	}
	now := packNames(t, dir)
	for _, name := range now {
		_, suffix, _ := strings.Cut(name, ".")
		if suffix == "rev" {
			if err := os.Remove(filepath.Join(packs, name)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.Rename(filepath.Join(packs, name), filepath.Join(packs, oldPack+"."+suffix)); err != nil {
			t.Fatal(err)
		}
	}
}

// gitWithInput runs git with args on the bare repository dir, input on its standard input, under the
// fixtures' isolated environment, and returns its output, trimmed.
func gitWithInput(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"--git-dir=" + dir}, args...)...)
	command.Dir = dir
	command.Env = fixtureenv.Isolated(t.TempDir())
	command.Stdin = strings.NewReader(input)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

// tarRequest is GET <url>/tar with the cache's bearer.
func tarRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, url+"/tar", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testCacheToken)
	return request
}

// dropABlob packs the bare clone at dir again without one blob its history reaches, and removes its
// old packs: a clone that lost an object.
func dropABlob(t *testing.T, dir string) {
	t.Helper()
	var kept []string
	dropped := ""
	for _, line := range strings.Split(git(t, dir, "--git-dir="+dir, "rev-list", "--objects", "--all"), "\n") {
		id, _, _ := strings.Cut(line, " ")
		if dropped == "" && git(t, dir, "--git-dir="+dir, "cat-file", "-t", id) == "blob" {
			dropped = id
			continue
		}
		kept = append(kept, id)
	}
	if dropped == "" {
		t.Fatal("the clone's history holds no blob to drop")
	}
	old := packNames(t, dir)
	packs := filepath.Join(dir, "objects", "pack")
	gitWithInput(t, dir, strings.Join(kept, "\n")+"\n", "pack-objects", "--quiet", filepath.Join(packs, "pack"))
	// packNames named every pack file the clone held before the new pack: each pack, index and
	// reverse index of the old packs.
	for _, name := range old {
		if err := os.Remove(filepath.Join(packs, name)); err != nil {
			t.Fatal(err)
		}
	}
}
