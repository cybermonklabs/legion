package repocache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache/fakegcs"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func (c *running) post(t *testing.T, path string) int {
	t.Helper()
	response, err := http.Post(c.url+path, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	return response.StatusCode
}

func (c *running) since(from int) []string {
	return c.run.transfers()[from:]
}

func (c *running) pass() []string {
	dir := "--git-dir=" + c.dir()
	return []string{dir + " ls-remote", dir + " fetch", dir + " ls-remote"}
}

func (c *running) askTip(t *testing.T, tip string) (int, Health) {
	t.Helper()
	response := c.get(t, "/healthz?tip="+tip, "")
	defer response.Body.Close()
	var health Health
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz?tip=%s: %v", tip, err)
	}
	return response.StatusCode, health
}

func (c *running) settled(t *testing.T) Health {
	t.Helper()
	health := c.ready(t)
	testwait.Eventually(t, "the first fetch's turn of the schedule to end", func() bool {
		return logged(c.log.all(), "the first fetch and the check after it ended: ")
	})
	return health
}

func notifiedOptions(t *testing.T, run *testRunner, refresh time.Duration) Options {
	t.Helper()
	opts := testOptions(t, run)
	opts.Refresh, opts.Backstop = refresh, time.Hour
	return opts
}

func TestTheCacheFetchesNothingWhileNothingMoved(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	c := start(t, notifiedOptions(t, run, 10*time.Millisecond))
	c.ready(t)
	from := len(run.transfers())

	time.Sleep(500 * time.Millisecond)

	if got := c.since(from); len(got) != 0 {
		t.Fatalf("with nothing owed and the backstop an hour away, the cache ran %q in 50 refresh periods, want no transfer", got)
	}
}

func TestAPushNoticeFetchesTheDefaultBranch(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	c := start(t, notifiedOptions(t, run, 10*time.Millisecond))
	c.ready(t)
	from := len(run.transfers())
	moved := advance(t, remote, "moved")

	if status := c.post(t, "/fetch?branch=main"); status != http.StatusAccepted {
		t.Fatalf("POST /fetch?branch=main answers %d, want 202", status)
	}

	c.waitFor(t, "at the pushed head", func(_ int, h Health) bool { return h.Head == moved })
	if got := c.since(from); !slices.Equal(got, c.pass()) {
		t.Errorf("after the notice the cache ran %q, want one pass %q", got, c.pass())
	}
}

func TestANoticeForAnotherBranchFetchesNothing(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	c := start(t, notifiedOptions(t, run, 10*time.Millisecond))
	if health := c.ready(t); health.Branch != "main" {
		t.Fatalf("/healthz names the branch %q, want main", health.Branch)
	}
	from := len(run.transfers())

	if status := c.post(t, "/fetch?branch=feature"); status != http.StatusNoContent {
		t.Fatalf("POST /fetch?branch=feature answers %d, want 204", status)
	}
	time.Sleep(200 * time.Millisecond)

	if got := c.since(from); len(got) != 0 {
		t.Errorf("a notice for another branch made the cache run %q, want nothing", got)
	}
	if status := c.post(t, "/fetch"); status != http.StatusAccepted {
		t.Fatalf("POST /fetch with no branch answers %d, want 202: a repository event can change the default branch", status)
	}
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool { return slices.Equal(c.since(from), c.pass()) }) {
		t.Errorf("after a notice naming no branch the cache ran %q, want one pass", c.since(from))
	}
}

func TestNoticesFetchNoMoreOftenThanRefresh(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 300 * time.Millisecond
	c := start(t, notifiedOptions(t, run, refresh))
	c.settled(t)
	from := len(run.transfers())

	began := time.Now()
	end := began.Add(1200 * time.Millisecond)
	for i := 0; time.Now().Before(end); i++ {
		if i%5 == 0 {
			advance(t, remote, fmt.Sprintf("push %d", i))
		}
		c.post(t, "/fetch?branch=main")
		time.Sleep(20 * time.Millisecond)
	}
	ran := c.since(from)
	elapsed := time.Since(began)

	fetches := 0
	for _, transfer := range ran {
		if transfer == c.pass()[1] {
			fetches++
		}
	}
	if limit := int(elapsed/refresh) + 1; fetches > limit || fetches == 0 {
		t.Errorf("a notice every 20ms for %s made %d fetches, want 1 to %d: one per refresh at most, as main's timer", elapsed, fetches, limit)
	}
}

func TestTheBackstopFetchesOnceItsPeriodPasses(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := testOptions(t, run)
	opts.Refresh, opts.Backstop = 10*time.Millisecond, 400*time.Millisecond
	began := time.Now()
	c := start(t, opts)
	c.ready(t)
	from := len(run.transfers())
	time.Sleep(opts.Backstop / 2)
	if got := c.since(from); len(got) != 0 {
		t.Fatalf("the cache ran %q within half the backstop of its first fill, want nothing: the backstop fetches once its period passes, not before", got)
	}
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool { return len(c.since(from)) == len(c.pass()) }) {
		t.Fatalf("the backstop ran %q, want one pass", c.since(from))
	}
	if after := time.Since(began); after < opts.Backstop {
		t.Errorf("the backstop's pass ended %s after the first fill began, want at least the backstop, %s", after, opts.Backstop)
	}
	if got := c.since(from); !slices.Equal(got, c.pass()) {
		t.Errorf("the backstop ran %q, want %q", got, c.pass())
	}
}

func TestAFailedPublicationIsTriedAgainWithinRefreshWithNoFetch(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	opts := notifiedOptions(t, run, 2*time.Second)
	opts.Bucket = testBucket
	double, running := startDouble(t, fakegcs.Options{Email: EmulatorEmail, Now: (&bucketClock{}).Now})
	t.Setenv(emulatorHostEnv, running.Addr())
	double.FailUpload(1, http.StatusForbidden)
	c := start(t, opts)
	c.ready(t)
	from := len(run.transfers())
	if !testwait.Holds(testTimeout, testwait.Poll, func() bool {
		return logged(c.log.all(), "publish the packs to bucket "+testBucket+" failed")
	}) {
		t.Fatalf("the first fill's publication, whose upload the bucket refused, logged no failure: %q", c.log.all())
	}

	if !testwait.Holds(testTimeout, testwait.Poll, func() bool {
		response := c.get(t, "/packs", c.bearer(t))
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	}) {
		t.Fatalf("/packs never listed a set after the failed publication, with the backstop an hour away: upkeep tries it again every refresh, as the fixed timer did; log %q", c.log.all())
	}
	if got := c.since(from); len(got) != 0 {
		t.Errorf("the publication was tried again after %q, want no transfer: upkeep asks nothing of GitHub", got)
	}
}

func TestAReaderWhoseTipCheckHangsIsAnsweredWithinTipWaitAndOwesItsFetch(t *testing.T) {
	defer func(was time.Duration) { tipWait = was }(tipWait)
	tipWait = 300 * time.Millisecond
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 200 * time.Millisecond
	c := start(t, notifiedOptions(t, run, refresh))
	c.settled(t)
	from := len(run.transfers())
	moved := advance(t, remote, "moved")
	time.Sleep(2 * refresh)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	run.instead("merge-base", func(ctx context.Context, _ workspace.Command) (workspace.Result, error) {
		select {
		case <-ctx.Done():
			return workspace.Result{}, ctx.Err()
		case <-stop:
			return workspace.Result{}, errors.New("the test ended")
		}
	})
	type answer struct {
		status int
		health Health
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := http.Get(c.url + "/healthz?tip=" + moved)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		var health Health
		err = json.NewDecoder(response.Body).Decode(&health)
		answered <- answer{status: response.StatusCode, health: health, err: err}
	}()

	select {
	case got := <-answered:
		if got.err != nil || got.status != http.StatusServiceUnavailable || !got.health.Ready || got.health.Fetching != moved {
			t.Errorf("/healthz?tip= whose check of the tip hung answered %d %+v, %v; want 503, ready and fetching %s, so the reader asks again", got.status, got.health, got.err, moved)
		}
	case <-time.After(10 * tipWait):
		t.Fatalf("/healthz?tip= whose check of the tip hung gave no answer within %s; want one within tipWait, %s, so the reader's own wait bounds it", 10*tipWait, tipWait)
	}
	if !testwait.Holds(testTimeout, testwait.Poll, func() bool { return len(c.since(from)) >= len(c.pass()) }) {
		t.Fatalf("the cache ran %q after it told the reader it fetches %s, with the backstop an hour away; want a fetch: a check past tipWait owes one", c.since(from), moved)
	}
}

func TestAReaderWhoseTipTheCacheLacksWaitsForItsFetch(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 100 * time.Millisecond
	c := start(t, notifiedOptions(t, run, refresh))
	before := c.settled(t)
	from := len(run.transfers())
	moved := advance(t, remote, "moved")
	time.Sleep(2 * refresh)
	if got := c.since(from); len(got) != 0 {
		t.Fatalf("the cache ran %q before any notice or reader, want nothing", got)
	}

	status, health := c.askTip(t, moved)

	if status != http.StatusOK || !health.Ready || health.Head != moved {
		t.Fatalf("/healthz?tip=<the pushed head> past refresh answers %d %+v, want 200 at %s: a reader may not see the cache staler than main's refresh allows", status, health, moved)
	}
	if got := c.since(from); !slices.Equal(got, c.pass()) {
		t.Errorf("the reader's tip made the cache run %q, want one pass %q", got, c.pass())
	}
	if status, health := c.askTip(t, before.Head); status != http.StatusOK || health.Head != moved || len(c.since(from)) != len(c.pass()) {
		t.Errorf("a reader naming a tip the cache holds got %d %+v after %q, want 200 and no fetch", status, health, c.since(from))
	}
}

func TestAReaderStillWaitingAtTipWaitIsToldTheCacheFetchesItsTip(t *testing.T) {
	defer func(was time.Duration) { tipWait = was }(tipWait)
	tipWait = 300 * time.Millisecond
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 100 * time.Millisecond
	c := start(t, notifiedOptions(t, run, refresh))
	c.settled(t)
	moved := advance(t, remote, "moved")
	time.Sleep(2 * refresh)
	started, release := run.hold()
	defer release()

	status, health := c.askTip(t, moved)

	if status != http.StatusServiceUnavailable || !health.Ready || health.Fetching != moved {
		t.Fatalf("/healthz?tip= while the fetch of the tip runs past tipWait answered %d %+v, want 503, ready and fetching %s", status, health, moved)
	}
	testwait.Receive(t, "the fetch of the reader's tip to start", started)
	release()
	testwait.Eventually(t, "the check of what the fetch brought to end", func() bool { return checkedLines(c.log.all(), c.dir()) == 2 })
	if status, health := c.askTip(t, moved); status != http.StatusOK || health.Head != moved || health.Fetching != "" {
		t.Errorf("/healthz?tip= once the fetch and its history check ended answered %d %+v, want 200 at %s", status, health, moved)
	}
}

func TestAReaderWithinRefreshOfTheLastFetchIsServedAtOnce(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 3 * time.Second
	began := time.Now()
	c := start(t, notifiedOptions(t, run, refresh))
	before := c.settled(t)
	moved := advance(t, remote, "moved")

	asked := time.Now()
	status, health := c.askTip(t, moved)

	if took := time.Since(asked); status != http.StatusOK || health.Head != before.Head || took > refresh/2 {
		t.Fatalf("/healthz?tip=<the pushed head> within refresh answers %d %+v after %s, want 200 at once on %s: main's timer allows that age", status, health, took, before.Head)
	}
	c.waitFor(t, "at the pushed head", func(_ int, h Health) bool { return h.Head == moved })
	if after := time.Since(began); after < refresh {
		t.Errorf("the owed fetch landed %s after the first fill began, want no sooner than refresh, %s", after, refresh)
	}
}

func TestAReaderWhoseFetchFailsIsServedTheCloneAsItWas(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 100 * time.Millisecond
	c := start(t, notifiedOptions(t, run, refresh))
	before := c.settled(t)
	time.Sleep(2 * refresh)
	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}

	status, health := c.askTip(t, "0123456789abcdef0123456789abcdef01234567")

	if status != http.StatusOK || !health.Ready || health.Head != before.Head {
		t.Fatalf("/healthz?tip= after the fetch failed answers %d %+v, want 200 on the clone as it was, %s", status, health, before.Head)
	}
	if !logged(c.log.all(), "fetch failed; serving the clone as it was: ") {
		t.Errorf("the reader's fetch did not run and fail: %q", c.log.all())
	}
}

func TestAnIssuePodStreamsTheTipItListedFromACacheThatLackedIt(t *testing.T) {
	remote := newRemote(t)
	run := newTestRunner(t, remote)
	const refresh = 100 * time.Millisecond
	c := start(t, notifiedOptions(t, run, refresh))
	c.settled(t)
	moved := advance(t, remote, "moved")
	time.Sleep(2 * refresh)
	gitDir := filepath.Join(t.TempDir(), "widgets.git")

	_, err := workspace.StreamCache(context.Background(), run, workspace.CacheStream{
		Repo: ghrepo.MustParse("acme/widgets"), URL: c.url, Token: testCacheToken, Tip: moved,
		Log: func(string) {}, Clock: clock.Real(), Bound: workspace.FetchTimeout,
	}, gitDir)

	if err != nil {
		t.Fatalf("StreamCache naming the pushed tip: %v", err)
	}
	if got := git(t, gitDir, "--git-dir="+gitDir, "rev-parse", "refs/heads/main"); got != moved {
		t.Errorf("the streamed main is %s, want the tip the pod listed, %s", got, moved)
	}
}
