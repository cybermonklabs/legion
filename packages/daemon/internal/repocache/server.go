package repocache

import (
	"archive/tar"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/volumestat"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const Port = 8418

const tokenFileEnv = "LEGION_PROVISION_TOKEN_FILE"

const CacheTokenFileEnv = "LEGION_REPOSITORY_CACHE_TOKEN_FILE"

const BucketEnv = "LEGION_REPOSITORY_CACHE_BUCKET"

// DefaultBackstop is the backstop a cache pod runs with: the daemon starts it with no
// --backstop, so the command's default applies.
const DefaultBackstop = time.Hour

type Options struct {
	Repo           ghrepo.Repository
	Origin         workspace.GitOrigin
	Root           string
	TokenFile      string
	CacheTokenFile string
	CredentialDir  string
	// Refresh is the least time between two fetches, and the most a reader that names
	// a tip the cache lacks may find the clone behind GitHub. Upkeep, which asks nothing
	// of GitHub, comes every Refresh between fetches.
	Refresh time.Duration
	// Backstop is the most time between two fetches when no push notice or reader
	// says GitHub moved, for a notice that was lost. Below Refresh it is Refresh.
	Backstop time.Duration
	Listen   string
	Bucket   string
	Log      func(line string)
	Run      workspace.Runner
	ErrorLog *log.Logger
}

type Health struct {
	Ready              bool      `json:"ready"`
	DefaultBranchOnly  bool      `json:"defaultBranchOnly,omitempty"`
	Repo               string    `json:"repo"`
	Head               string    `json:"head,omitempty"`
	Branch             string    `json:"branch,omitempty"`
	LastFetchAt        time.Time `json:"lastFetchAt,omitzero"`
	Bytes              int64     `json:"bytes"`
	Streams            *int      `json:"streams,omitempty"`
	VolumeBytes        *uint64   `json:"volumeBytes,omitempty"`
	AvailableBytes     *uint64   `json:"availableBytes,omitempty"`
	VolumeError        string    `json:"volumeError,omitempty"`
	FetchOutOfSpaceAt  time.Time `json:"fetchOutOfSpaceAt,omitzero"`
	RepackOutOfSpaceAt time.Time `json:"repackOutOfSpaceAt,omitzero"`
	// Fetching names the tip a reader named that the cache fetches before the reader
	// may take the clone; the answer is then 503 though the cache is ready.
	Fetching string `json:"fetching,omitempty"`
}

var readVolume = volumestat.Read

const lowRoom = 1 << 30

var outOfSpacePhrases = []string{"No space left on device", "Out of diskspace"}

var repackEvery = 24 * time.Hour

var repackTimeout = 2 * time.Hour

var maxStreams = 32

// Serve: the cache leaves an object in place for at least 30 minutes after the first switch that
// leaves it outside both the clone and the listed set. A restarted cache starts that clock again
// at its first switch. At retirement, Google Cloud Storage deletes by generation. Amazon S3
// deletes by version ID after checking that the current object still matches the listing. The
// cache leaves unversioned S3 objects in place. It retries failed deletions at the next fetch or
// upkeep.
//
// Of /packs, each answer signs a fresh GET for each object using the cache identity. The requested
// lifetime is 15 minutes. On Amazon S3, the signing credentials can expire sooner.
func Serve(ctx context.Context, opts Options) error {
	if err := opts.check(); err != nil {
		return err
	}
	if _, err := config.ReadSecretPointer(CacheTokenFileEnv, opts.CacheTokenFile); err != nil {
		return err
	}
	dir, err := workspace.CacheRepository(opts.Root, opts.Repo)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", opts.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", opts.Listen, err)
	}
	c := newCache(opts, dir)
	defer c.closeStore()
	c.health.Store(&Health{Repo: opts.Repo.String()})
	c.loadRepackFailure()
	c.loadVerified(ctx)
	if recorded := c.verified.Load(); recorded == nil {
		opts.Log(fmt.Sprintf("the cache keeps no snapshot of %s checked whole, so /tar vouches for none until a check ends, and each issue pod checks the history itself", dir))
	} else if recorded.dir == "" {
		opts.Log(fmt.Sprintf("the cache keeps no snapshot of %s checked whole, so until a check ends /tar vouches for the clone only while it is %s, and each issue pod given another history checks it itself", dir, recorded.Digest))
	}
	server := &http.Server{Handler: c.handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: opts.ErrorLog}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	opts.Log(fmt.Sprintf("serving %s on %s", opts.Repo, listener.Addr()))

	c.schedule.begin()
	fetched := c.refresh(ctx)
	if err := fetched; err != nil {
		if ctx.Err() != nil {
			return nil
		}
		present, pathErr := pathExists(dir)
		if pathErr != nil {
			return pathErr
		}
		if !present {
			return err
		}
		opts.Log("fetch failed; serving the clone as it was: " + oneLine(err))
		if err := c.publish(ctx, time.Time{}); errors.Is(err, errDefaultBranchOnly) {
			opts.Log("cache remains unavailable: " + oneLine(err))
		} else if err != nil {
			return err
		}
		c.maint.Lock()
		c.syncUnlisted(ctx)
		c.maint.Unlock()
	}
	c.checkHistory(ctx)
	c.schedule.end(fetched == nil)
	soonest, _ := c.schedule.next()
	opts.Log("the first fetch and the check after it ended: the next fetch starts no sooner than " + soonest.UTC().Format(time.RFC3339))
	for {
		at, fetch := c.schedule.next()
		next := c.clock.NewTimerAt(at)
		select {
		case <-ctx.Done():
			next.Stop()
			return nil
		case err := <-served:
			next.Stop()
			return fmt.Errorf("serve %s: %w", opts.Repo, err)
		case <-c.schedule.wake:
			next.Stop()
		case <-next.C():
			if fetch {
				c.attempt(ctx)
			} else {
				c.upkeep(ctx)
			}
		}
	}
}

// attempt fetches and then checks the history /tar streams. Its turn of the schedule ends
// after the check, so a reader waiting on the fetch is answered once /tar can stream it.
func (c *cache) attempt(ctx context.Context) {
	c.schedule.begin()
	err := c.refresh(ctx)
	if err != nil && ctx.Err() == nil {
		c.opts.Log("fetch failed; serving the clone as it was: " + oneLine(err))
	}
	c.checkHistory(ctx)
	c.schedule.end(err == nil)
}

// upkeep does again, without a fetch, what follows one: it publishes the ready clone's
// packs to the bucket, with the uploads and deletes a publication makes, and checks the
// history /tar streams. The fixed refresh timer ran both every refresh, so a failure of
// either is still tried again within refresh while nothing moves; neither asks GitHub.
func (c *cache) upkeep(ctx context.Context) {
	c.schedule.tend()
	if c.health.Load().Ready {
		c.maint.Lock()
		c.syncPacks(ctx)
		c.maint.Unlock()
	}
	c.checkHistory(ctx)
}

func (opts Options) check() error {
	switch {
	case opts.Repo.IsZero():
		return errors.New("repository cache repository is required")
	case !filepath.IsAbs(opts.Root):
		return fmt.Errorf("repository cache root must be an absolute path (got %q)", opts.Root)
	case opts.TokenFile == "":
		return errors.New("repository cache token file is required")
	case opts.CacheTokenFile == "":
		return errors.New("repository cache bearer token file is required")
	case opts.CredentialDir == "":
		return errors.New("repository cache credential directory is required")
	case opts.Refresh <= 0:
		return fmt.Errorf("repository cache refresh must be positive (got %s)", opts.Refresh)
	case opts.Backstop <= 0:
		return fmt.Errorf("repository cache backstop must be positive (got %s)", opts.Backstop)
	case opts.Listen == "":
		return errors.New("repository cache listen address is required")
	case opts.Log == nil:
		return errors.New("repository cache log is required")
	case opts.Run == nil:
		return errors.New("repository cache runner is required")
	}
	return nil
}

type cache struct {
	opts             Options
	dir              string
	lock             sync.RWMutex
	owned            bool
	narrowed         bool
	maint            sync.Mutex
	health           atomic.Pointer[Health]
	room             room
	lastRepack       time.Time
	streams          chan struct{}
	inFlight         atomic.Int64
	listed           atomic.Pointer[listedSet]
	store            bucketStore
	digests          map[string]packDigest
	absent           map[string]absence
	foreign          map[string]bool
	lone             map[string]bool
	clock            clock.Clock
	schedule         *fetchSchedule
	tipChecks        chan struct{}
	verified         atomic.Pointer[verifiedHistory]
	packsGate        sync.RWMutex
	packsWrite       time.Duration
	packsChecked     func()
	packsGateBlocked func()
}

type room struct {
	mu     sync.Mutex
	fetch  time.Time
	repack time.Time
}

func (r *room) failures() (fetch, repack time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fetch, r.repack
}

func (r *room) setFetch(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fetch = at
}

func (r *room) setRepack(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repack = at
}

func newCache(opts Options, dir string) *cache {
	wall := clock.Real()
	return &cache{
		opts: opts, dir: dir, streams: make(chan struct{}, maxStreams), tipChecks: make(chan struct{}, maxTipChecks),
		digests: map[string]packDigest{}, absent: map[string]absence{}, foreign: map[string]bool{}, lone: map[string]bool{},
		clock: wall, schedule: newFetchSchedule(opts.Refresh, opts.Backstop, wall), packsWrite: packsWriteBound,
	}
}

func (c *cache) outOfSpace(err error) bool {
	text := err.Error()
	if slices.ContainsFunc(outOfSpacePhrases, func(phrase string) bool { return strings.Contains(text, phrase) }) {
		return true
	}
	reading, err := readVolume(c.opts.Root)
	return err == nil && reading.AvailableBytes < lowRoom
}

func (c *cache) fillRoom(health *Health) {
	if reading, err := readVolume(c.opts.Root); err != nil {
		health.VolumeError = err.Error()
	} else {
		health.VolumeBytes, health.AvailableBytes = &reading.SizeBytes, &reading.AvailableBytes
	}
	health.FetchOutOfSpaceAt, health.RepackOutOfSpaceAt = c.room.failures()
}

func (c *cache) refresh(ctx context.Context) error {
	c.maint.Lock()
	defer c.maint.Unlock()
	defer reapOrphans(c.opts.Log)
	fetched, first, err := c.fetch(ctx)
	if err != nil {
		if failed := time.Now(); c.outOfSpace(err) {
			if !first {
				c.room.setFetch(failed)
			}
			c.lock.Lock()
			dropped := c.dropUnheldLocked()
			c.lock.Unlock()
			c.removeKept(dropped)
		}
		if c.owned {
			c.removePartialPacks()
		}
		c.syncUnlisted(ctx)
		return err
	}
	c.room.setFetch(time.Time{})
	c.syncPacks(ctx)
	if first {
		c.recordRepack(fetched)
		return nil
	}
	if c.lastRepack.IsZero() {
		at, ok := c.recordedRepack()
		if !ok {
			c.recordRepack(fetched)
			return nil
		}
		c.lastRepack = at
	}
	if fetched.Sub(c.lastRepack) < repackEvery {
		return nil
	}
	repacked := c.repack(ctx, fetched)
	if err := c.publish(ctx, fetched); err != nil {
		return fmt.Errorf("publish the clone after its repack: %w", err)
	}
	if repacked {
		c.syncPacks(ctx)
	}
	return nil
}

const lastRepackFile = ".legion-last-repack"

func (c *cache) recordedRepack() (time.Time, bool) {
	at, err := c.readTime(lastRepackFile)
	return at, err == nil
}

func (c *cache) recordRepack(at time.Time) {
	c.lastRepack = at
	if err := c.writeTime(lastRepackFile, at); err != nil {
		c.opts.Log("record the last repack: " + oneLine(err))
	}
}

const repackOutOfSpaceFile = ".legion-repack-out-of-space"

func (c *cache) keepRepackFailure(at time.Time) {
	if err := c.writeTime(repackOutOfSpaceFile, at); err != nil {
		c.opts.Log("keep the repack's failure for lack of space: " + oneLine(err))
	}
}

func (c *cache) dropRepackFailure() {
	if err := os.Remove(filepath.Join(c.opts.Root, repackOutOfSpaceFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.opts.Log("remove the kept repack failure for lack of space: " + oneLine(err))
	}
}

func (c *cache) loadRepackFailure() {
	at, err := c.readTime(repackOutOfSpaceFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		c.opts.Log("read the kept repack failure for lack of space, ignoring it: " + oneLine(err))
	default:
		c.room.setRepack(at)
	}
}

func (c *cache) writeTime(name string, at time.Time) error {
	return os.WriteFile(filepath.Join(c.opts.Root, name), []byte(at.UTC().Format(time.RFC3339)+"\n"), 0o644)
}

func (c *cache) readTime(name string) (time.Time, error) {
	body, err := os.ReadFile(filepath.Join(c.opts.Root, name))
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(string(body)))
}

func (c *cache) fetch(ctx context.Context) (time.Time, bool, error) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.owned, c.narrowed = false, false
	served := c.health.Load()
	defer func() {
		if !c.narrowed {
			c.markUnready()
		}
	}()
	cloned, err := workspace.OwnCacheRepository(c.dir, c.opts.Repo, time.Now(), c.opts.Log)
	if err != nil {
		return time.Time{}, false, err
	}
	c.owned = true
	c.removePartialPacks()
	first := !cloned
	previous := ""
	interrupted, err := c.marker(defaultBranchFetchFile)
	if err != nil {
		return time.Time{}, first, err
	}
	headMissing := false
	bound := workspace.FetchTimeout
	if first {
		c.setListed(nil)
		bound = workspace.CacheFetchTimeout
		if interrupted {
			if err := c.clear(defaultBranchFetchFile); err != nil {
				return time.Time{}, first, err
			}
		}
	} else if err := c.narrow(ctx, false, interrupted); err != nil {
		if !errors.Is(err, errCacheHeadMissing) {
			return time.Time{}, first, fmt.Errorf("narrow the cache before its fetch: %w", c.removeCloneAfterNarrowingOutOfSpace(err))
		}
		headMissing = true
	} else if previous, err = c.defaultBranchHead(ctx); err != nil {
		return time.Time{}, first, err
	}
	var packsBefore map[string]bool
	if !first {
		if err := c.mark(defaultBranchFetchFile); err != nil {
			return time.Time{}, first, err
		}
		if packsBefore, err = c.packs(); err != nil {
			return time.Time{}, first, err
		}
	}
	resumed := ""
	fetchErr := workspace.Fetch(ctx, c.opts.Run, workspace.FetchRequest{
		Repo: c.opts.Repo, Origin: c.opts.Origin, CredentialDir: c.opts.CredentialDir, Root: c.opts.Root,
		Token: func() (string, error) { return config.ReadSecretPointer(tokenFileEnv, c.opts.TokenFile) },
		Log:   c.opts.Log, Clock: clock.Real(), Bound: bound,
		Resumed: func(tip string) { resumed = tip },
	})
	present, err := pathExists(c.dir)
	if err != nil {
		return time.Time{}, first, err
	}
	if present {
		c.removeKept(c.dropUnreachedLocked(ctx))
		rewritten := headMissing
		if previous == "" {
			previous = resumed
		}
		if previous != "" {
			changed, err := c.defaultBranchRewritten(ctx, previous)
			if err != nil {
				return time.Time{}, first, err
			}
			rewritten = rewritten || changed
		}
		if fetchErr != nil && packsBefore != nil {
			packsAfter, err := c.packs()
			if err != nil {
				return time.Time{}, first, err
			}
			rewritten = rewritten || packAdded(packsBefore, packsAfter)
		}
		if err := c.narrow(ctx, first, rewritten); err != nil {
			return time.Time{}, first, fmt.Errorf("narrow the cache after its fetch: %w", c.removeCloneAfterNarrowingOutOfSpace(err))
		}
	} else {
		c.narrowed = false
	}
	if !first {
		if err := c.clear(defaultBranchFetchFile); err != nil {
			return time.Time{}, first, err
		}
	}
	if fetchErr != nil {
		if served != nil && served.Ready && c.narrowed {
			if err := c.publishLocked(ctx, served.LastFetchAt); err != nil {
				return time.Time{}, first, errors.Join(fetchErr, err)
			}
		}
		return time.Time{}, first, fetchErr
	}
	fetched := time.Now()
	return fetched, first, c.publishLocked(ctx, fetched)
}

var repackMemory = []string{
	"-c", "pack.threads=1", "-c", "pack.windowMemory=256m", "-c", "pack.deltaCacheSize=64m",
	"-c", "core.deltaBaseCacheLimit=64m", "-c", "core.packedGitLimit=512m", "-c", "core.packedGitWindowSize=64m",
	"-c", "repack.writeBitmaps=false",
}

func (c *cache) runRepack(ctx context.Context) error {
	_, err := workspace.CacheGitWithin(ctx, c.opts.Run, c.dir, repackTimeout, slices.Concat(repackMemory, []string{"repack", "-a", "-d", "--quiet"})...)
	return err
}

func (c *cache) repack(ctx context.Context, fetched time.Time) bool {
	c.recordRepack(fetched)
	c.lock.Lock()
	dropped := c.dropUnheldLocked()
	c.lock.Unlock()
	c.removeKept(dropped)
	if err := c.runRepack(ctx); err != nil {
		c.opts.Log(fmt.Sprintf("repack failed; tried again in %s: %s", repackEvery, oneLine(err)))
		failed := time.Now()
		outOfSpace := c.outOfSpace(err)
		if outOfSpace {
			c.room.setRepack(failed)
		}
		c.removePartialPacks()
		if outOfSpace {
			c.keepRepackFailure(failed)
		}
		return false
	}
	c.room.setRepack(time.Time{})
	c.dropRepackFailure()
	c.opts.Log("repacked " + c.dir)
	return true
}

func (c *cache) removePartialPacks() {
	pack := filepath.Join(c.dir, "objects", "pack")
	for _, dir := range []string{filepath.Dir(pack), pack} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return
		}
	}
	entries, err := os.ReadDir(pack)
	if err != nil {
		c.opts.Log("read " + pack + " for partial packs: " + oneLine(err))
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !(strings.HasPrefix(name, "tmp_") || strings.HasPrefix(name, ".tmp-")) {
			continue
		}
		if err := os.Remove(filepath.Join(pack, name)); err != nil {
			c.opts.Log("remove the partial pack " + name + ": " + oneLine(err))
			continue
		}
		c.opts.Log("removed the partial pack " + name + ", which a killed git left")
	}
}

func reapOrphans(log func(string)) {
	if os.Getpid() != 1 {
		return
	}
	if _, err := reapExited(); err != nil {
		log("reap the orphans git left: " + oneLine(err))
	}
}

func reapExited() (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	reaped := 0
	for _, entry := range fault.ProcEntries(entries) {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || pid == os.Getpid() {
			continue
		}
		got, err := syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
		if f := fault.ProcWaitError(err); f != nil && f.Class != fault.Gone {
			return reaped, fmt.Errorf("reap process %d: %w", pid, f.Err)
		}
		if got == pid {
			reaped++
		}
	}
	return reaped, nil
}

func (c *cache) publish(ctx context.Context, fetched time.Time) error {
	c.lock.RLock()
	defer c.lock.RUnlock()
	return c.publishLocked(ctx, fetched)
}

func (c *cache) publishLocked(ctx context.Context, fetched time.Time) error {
	if !c.narrowed {
		return errDefaultBranchOnly
	}
	marked, err := c.defaultBranchOnlyMarked()
	if err != nil {
		return err
	}
	if !marked {
		return errDefaultBranchOnly
	}
	head, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("read the default branch's head: %w", err)
	}
	named, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, "symbolic-ref", "HEAD")
	if err != nil {
		return fmt.Errorf("read the default branch's name: %w", err)
	}
	var size int64
	if err := c.walk(func(_ string, _ fs.DirEntry, info fs.FileInfo) error {
		if info.Mode().IsRegular() {
			size += info.Size()
		}
		return nil
	}); err != nil {
		return err
	}
	branch := strings.TrimPrefix(strings.TrimSuffix(named.Stdout, "\n"), "refs/heads/")
	c.health.Store(&Health{Ready: true, DefaultBranchOnly: true, Repo: c.opts.Repo.String(), Head: strings.TrimSpace(head.Stdout), Branch: branch, LastFetchAt: fetched, Bytes: size})
	return nil
}

func (c *cache) walk(visit func(name string, entry fs.DirEntry, info fs.FileInfo) error) error {
	return walkEntries(c.dir, visit)
}

func walkEntries(gitDir string, visit func(name string, entry fs.DirEntry, info fs.FileInfo) error) error {
	return workspace.WalkCacheEntries(gitDir, func(name string, entry fs.DirEntry) error {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return visit(name, entry, info)
	})
}

func (c *cache) handler() http.Handler {
	mux := http.NewServeMux()
	// arch: receives id=kube-cache-probe at="Legion daemon" from="Kubernetes" via="HTTP" crosses="Direct readiness GET from kubelet to the repository-cache process managed by Legion" direction="two-way" when="runtime=kubernetes"
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !c.health.Load().Ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		fetching := c.awaitTip(r.Context(), r.URL.Query().Get("tip"))
		answer := *c.health.Load()
		streams := int(c.inFlight.Load())
		answer.Streams = &streams
		answer.Fetching = fetching
		c.fillRoom(&answer)
		health := &answer
		w.Header().Set(workspace.CacheRepositoryHeader, c.opts.Repo.String())
		w.Header().Set("Content-Type", "application/json")
		if !health.Ready || fetching != "" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(health)
	})
	mux.HandleFunc("POST /fetch", c.serveFetch)
	mux.HandleFunc("GET /tar", c.authorized(c.serveTar))
	if c.opts.Bucket != "" {
		mux.HandleFunc("GET /packs", c.authorized(c.servePacks))
	}
	return mux
}

// tipWait bounds how long one /healthz holds a reader while the cache fetches the tip
// it named; the reader asks again after its poll.
var tipWait = 20 * time.Second

// maxTipChecks bounds the git processes that /healthz?tip= starts at once.
var maxTipChecks = 4

// awaitTip owes a fetch when a reader names a tip that /tar does not stream. It holds
// the reader until a fetch that began after it asked ends with its history check, unless
// the last fetch that ended began within Refresh: a fixed Refresh timer would leave the
// clone that stale too. It returns the tip while the reader still has to wait, and holds
// no reader past tipWait, its check of the tip included; a check that runs past it owes a
// fetch too, so the reader told the cache fetches is not told so falsely. No token is
// needed: a reader can make the cache fetch no more often than Refresh, and learns only
// whether /tar streams a commit it names, besides what /healthz shows.
func (c *cache) awaitTip(ctx context.Context, tip string) string {
	if !commitid.Valid(tip) {
		return ""
	}
	bound, cancel := context.WithTimeout(ctx, tipWait)
	defer cancel()
	asked := c.schedule.now()
	for {
		if !c.health.Load().Ready || c.tarHolds(bound, tip) {
			return ""
		}
		if bound.Err() != nil {
			c.schedule.oweIdle()
			return tip
		}
		current, changed := c.schedule.current(asked)
		c.schedule.oweIdle()
		if current {
			return ""
		}
		select {
		case <-changed:
		case <-bound.Done():
			return tip
		}
	}
}

// tarHolds reports whether /tar streams a history that holds the commit: the snapshot whose
// history the cache checked last where it keeps one, else the clone. While a fetch or a
// repack rewrites the clone it answers false, and the reader waits for it to end.
func (c *cache) tarHolds(ctx context.Context, commit string) bool {
	select {
	case c.tipChecks <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-c.tipChecks }()
	if !c.lock.TryRLock() {
		return false
	}
	defer c.lock.RUnlock()
	heads := []string{"HEAD"}
	if recorded := c.verified.Load(); c.narrowed && recorded != nil && recorded.dir != "" {
		heads = recorded.Tips
	}
	for _, head := range heads {
		if head == commit {
			return true
		}
		if _, err := workspace.CacheGit(ctx, c.opts.Run, c.dir, "merge-base", "--is-ancestor", commit, head); err == nil {
			return true
		}
	}
	return false
}

// serveFetch takes a push notice from the daemon, naming the pushed branch, or no branch
// after a rename, transfer or change of the default branch. A push to another branch owes
// nothing. No token is needed: a notice can make the cache fetch no more often than
// Refresh, and its answer says nothing of the clone.
func (c *cache) serveFetch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(workspace.CacheRepositoryHeader, c.opts.Repo.String())
	if branch := r.URL.Query().Get("branch"); branch != "" {
		if held := c.health.Load().Branch; held != "" && held != branch {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	c.schedule.owe()
	w.WriteHeader(http.StatusAccepted)
}

func (c *cache) authorized(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		want, err := config.ReadSecretPointer(CacheTokenFileEnv, c.opts.CacheTokenFile)
		if err != nil {
			c.opts.Log("read the bearer token: " + oneLine(err))
			http.Error(w, "the repository cache cannot read its token", http.StatusInternalServerError)
			return
		}
		presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(presented), []byte(want)) != 1 {
			http.Error(w, "this repository cache's token is required", http.StatusUnauthorized)
			return
		}
		w.Header().Set(workspace.CacheRepositoryHeader, c.opts.Repo.String())
		next(w, r)
	}
}

func (c *cache) serveTar(w http.ResponseWriter, r *http.Request) {
	if !c.health.Load().Ready {
		http.Error(w, "the repository cache holds no clone yet", http.StatusServiceUnavailable)
		return
	}
	c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	select {
	case c.streams <- struct{}{}:
		defer func() { <-c.streams }()
	case <-r.Context().Done():
		return
	}
	entries, vouched, err := c.tarSnapshot()
	if err != nil {
		if errors.Is(err, errDefaultBranchOnly) {
			http.Error(w, "the repository cache is not narrowed to its default branch", http.StatusServiceUnavailable)
			return
		}
		c.opts.Log("take the clone's tar for " + r.RemoteAddr + ": " + oneLine(err))
		http.Error(w, "the repository cache cannot read its clone", http.StatusInternalServerError)
		return
	}
	defer closeEntries(entries)
	if vouched != "" {
		w.Header().Set(workspace.VerifiedHistoryHeader, vouched)
	}
	w.Header().Set("Content-Type", "application/x-tar")
	archive := tar.NewWriter(w)
	for _, entry := range entries {
		if err = archive.WriteHeader(entry.header); err != nil {
			break
		}
		switch {
		case entry.file != nil:
			_, err = io.CopyN(archive, entry.file, entry.header.Size)
		case entry.body != nil:
			_, err = archive.Write(entry.body)
		}
		if err != nil {
			err = fmt.Errorf("stream %s: %w", entry.header.Name, err)
			break
		}
	}
	if err == nil {
		err = archive.Close()
	}
	if err != nil {
		if r.Context().Err() == nil {
			c.opts.Log("tar stream to " + r.RemoteAddr + " failed: " + oneLine(err))
		}
		panic(http.ErrAbortHandler)
	}
}

type tarEntry struct {
	header *tar.Header
	body   []byte
	file   *os.File
}

func (c *cache) tarSnapshot() ([]tarEntry, string, error) {
	if entries, vouched, ok := c.keptSnapshot(); ok {
		return entries, vouched, nil
	}
	entries, err := c.snapshot()
	if err != nil {
		return nil, "", err
	}
	return entries, vouchedHistory(entries, c.verified.Load()), nil
}

func (c *cache) keptSnapshot() ([]tarEntry, string, bool) {
	c.lock.RLock()
	defer c.lock.RUnlock()
	recorded := c.verified.Load()
	if !c.narrowed || recorded == nil || recorded.dir == "" {
		return nil, "", false
	}
	entries, _, err := takeEntries(recorded.dir)
	if err == nil {
		if vouched := vouchedHistory(entries, recorded); vouched != "" {
			return entries, vouched, true
		}
		closeEntries(entries)
		err = errors.New("its files are not the snapshot recorded")
	}
	c.opts.Log(fmt.Sprintf("take the snapshot of %s kept at %s, so /tar streams the clone itself: %s", c.dir, recorded.dir, oneLine(err)))
	return nil, "", false
}

func (c *cache) snapshot() ([]tarEntry, error) {
	var lastErr error
	for try := range snapshotTries {
		if try > 0 {
			time.Sleep(snapshotPause)
		}
		entries, err := c.snapshotOnce()
		if err == nil {
			return entries, nil
		}
		if !errors.Is(err, errPacksMoved) && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		lastErr = err
	}
	return nil, fmt.Errorf("the clone's packs kept changing under %d snapshots: %w", snapshotTries, lastErr)
}

const (
	snapshotTries = 20
	snapshotPause = 250 * time.Millisecond
)

var snapshotWalked func()

var errPacksMoved = errors.New("the clone's packs changed while the snapshot took them")

func (c *cache) snapshotOnce() ([]tarEntry, error) {
	c.lock.RLock()
	defer c.lock.RUnlock()
	if !c.narrowed {
		return nil, errDefaultBranchOnly
	}
	entries, taken, err := takeEntries(c.dir)
	if err == nil && snapshotWalked != nil {
		snapshotWalked()
	}
	if err == nil {
		err = c.samePacks(taken)
	}
	if err != nil {
		closeEntries(entries)
		return nil, err
	}
	return entries, nil
}

func takeEntries(gitDir string) ([]tarEntry, map[string]bool, error) {
	var entries []tarEntry
	taken := map[string]bool{}
	err := walkEntries(gitDir, func(name string, entry fs.DirEntry, info fs.FileInfo) error {
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name, header.Uid, header.Gid, header.Uname, header.Gname = name, 0, 0, "", ""
		one := tarEntry{header: header}
		path := filepath.Join(gitDir, filepath.FromSlash(name))
		switch {
		case entry.IsDir():
			header.Name += "/"
		case strings.HasPrefix(name, "objects/pack/"):
			if one.file, err = os.Open(path); err != nil {
				return err
			}
			taken[path] = true
		default:
			if one.body, err = os.ReadFile(path); err != nil {
				return err
			}
			header.Size = int64(len(one.body))
		}
		entries = append(entries, one)
		return nil
	})
	if err != nil {
		closeEntries(entries)
		return nil, nil, err
	}
	return entries, taken, nil
}

func (c *cache) samePacks(taken map[string]bool) error {
	now := map[string]bool{}
	err := c.walk(func(name string, entry fs.DirEntry, _ fs.FileInfo) error {
		if !entry.IsDir() && strings.HasPrefix(name, "objects/pack/") {
			now[filepath.Join(c.dir, filepath.FromSlash(name))] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !maps.Equal(now, taken) {
		return errPacksMoved
	}
	return nil
}

func closeEntries(entries []tarEntry) {
	for _, entry := range entries {
		if entry.file != nil {
			_ = entry.file.Close()
		}
	}
}

func pathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func oneLine(err error) string {
	return strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " | ")
}
