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
	select {
	case <-started:
	case <-time.After(testTimeout):
		t.Fatalf("the cache never checked its whole history; it logged %q", c.log.all())
	}
	c.ready(t)
	vouched := func() string {
		response := c.get(t, "/tar", c.bearer(t))
		defer response.Body.Close()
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
	if !testwait.Holds(testTimeout, testwait.Poll, func() bool { return checkedLine(c.log.all(), c.dir(), "the whole history") }) {
		t.Fatalf("the check never ended; the cache logged %q", c.log.all())
	}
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
	report, err := workspace.StreamCache(context.Background(), pod, workspace.CacheStream{
		Repo: ghrepo.MustParse("acme/widgets"), URL: url, Token: testCacheToken,
		Log: func(string) {}, Clock: clock.Real(), Bound: workspace.FetchTimeout,
	}, gitDir)
	if err == nil {
		git(t, gitDir, "--git-dir="+gitDir, "fsck", "--connectivity-only")
	}
	return report, pod.ran("fsck"), err
}

// checkedLine is the line the cache logs for a check of its history that succeeded, how naming
// whether it checked the whole history or only what is new since the history it checked before.
func checkedLine(lines []string, dir, how string) bool {
	return slices.ContainsFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, "checked the history of "+dir+" whole ("+how)
	})
}

// The cache checks its clone's history once for each snapshot it serves, the whole of it after a
// fill or a repack and only what a fetch added after that, and vouches for that snapshot on each
// /tar; an issue pod's fill then runs no `git fsck` of its own. A cache made again on the volume
// keeps what it checked.
func TestTheCacheChecksItsHistoryOnceAndVouchesForIt(t *testing.T) {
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
	if report, checks, err := fill(t, remote, server.URL); err != nil || report.VouchedHistory != third.Digest || checks != 0 {
		t.Fatalf("the fill after the repack reported %q, ran git fsck %d times, failed %v; want the vouched %s and no fsck", report.VouchedHistory, checks, err, third.Digest)
	}

	restarted := cacheOn(t, opts)
	restarted.loadVerified()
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
// fails, as it did before the cache checked anything.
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
	if !slices.ContainsFunc(log.all(), func(line string) bool {
		return strings.HasPrefix(line, "the history of "+c.dir+" is not checked whole, so /tar vouches for none: ")
	}) {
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

// What a fetch added is checked before /tar vouches for it: a new ref whose history reaches an
// object the clone lacks fails the check from the history checked before, then the whole check, and
// the cache vouches for nothing.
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
