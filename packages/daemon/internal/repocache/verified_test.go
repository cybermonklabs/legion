package repocache

import (
	"context"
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

// A cache is ready, and streams, while it checks its whole history: until that check ends, /tar
// vouches for no history, and once it ends /tar vouches for the history it checked.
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
	restarted.loadVerified()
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

// A clone whose history is not whole is vouched for by no /tar, so an issue pod's fill checks it and
// fails.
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
	if err := tick(ctx, c); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if c.verified.Load() == nil {
		t.Fatalf("the refresh recorded no checked history; it logged %q", log.all())
	}

	dropABlob(t, c.dir)
	c.verifyHistory(ctx)
	if got := c.verified.Load(); got != nil {
		t.Fatalf("the cache kept the checked history %+v of a clone that lost a blob", got)
	}
	if !logged(log.all(), "the history of "+c.dir+" is not checked whole, so /tar vouches for none: ") {
		t.Errorf("the cache logged %q, want the failed check", log.all())
	}
	if _, err := os.Stat(filepath.Join(opts.Root, verifiedHistoryFile)); !os.IsNotExist(err) {
		t.Errorf("the record of the checked history is still on the volume (%v)", err)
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
// cache vouches for nothing.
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
	if c.verified.Load() == nil {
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

	if got := c.verified.Load(); got != nil {
		t.Fatalf("the cache recorded %+v for a ref whose history lacks %s", got, missing)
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
// bytes is checked in a repository of the streamed files, found not whole, and vouched for by no
// /tar, so an issue pod's fill checks it and refuses it.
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
			if c.verified.Load() == nil {
				t.Fatalf("the refresh recorded no checked history; it logged %q", log.all())
			}

			tc.damage(t, c.dir)
			c.checkHistory(ctx)
			if got := c.verified.Load(); got != nil {
				t.Fatalf("the cache recorded %+v for a history /tar does not stream whole; it logged %q", got, log.all())
			}
			if vouched := tarVouched(t, server.URL); vouched != "" {
				t.Errorf("/tar vouched for %s", vouched)
			}
			if _, checks, err := fill(t, remote, server.URL); err == nil || !strings.Contains(err.Error(), "the repository cache's history is not whole") || checks != 1 {
				t.Fatalf("the fill ran git fsck %d times and answered %v, want one check that refuses the history", checks, err)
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
	cacheOn(t, opts).loadVerified()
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
	restarted.loadVerified()
	if got := restarted.verified.Load(); got == nil || got.Digest != recorded.Digest {
		t.Fatalf("a cache made again read back %+v, want %s; it logged %q", got, recorded.Digest, log.all())
	}
}

// /tar vouches for no snapshot the cache has not checked: after a fetch and before its check, it
// streams the new snapshot with no digest, and after the check with the new one.
func TestTarVouchesForNoSnapshotItHasNotChecked(t *testing.T) {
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
	if first == nil || tarVouched(t, server.URL) != first.Digest {
		t.Fatalf("after the first check the cache recorded %+v and /tar vouched for %q", first, tarVouched(t, server.URL))
	}
	advance(t, remote, "a fetch's worth")
	if err := c.refresh(ctx); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if vouched := tarVouched(t, server.URL); vouched != "" {
		t.Fatalf("/tar vouched for %s before the new snapshot was checked", vouched)
	}
	c.checkHistory(ctx)
	second := c.verified.Load()
	if second == nil || second.Digest == first.Digest || tarVouched(t, server.URL) != second.Digest {
		t.Fatalf("after the second check the cache recorded %+v and /tar vouched for %q", second, tarVouched(t, server.URL))
	}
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
