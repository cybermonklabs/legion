// Package repocache is the Kubernetes runtime's per-repository cache: one process per repository,
// holding a bare clone of it on its own volume, fetched from GitHub with the implement App's token
// on a schedule, and streaming its default branch to issue pods' workspace-init containers.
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

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/volumestat"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Port is the port a cache pod serves on: its readiness probe's, and the one an issue pod's
// workspace-init reaches it at.
const Port = 8418

const tokenFileEnv = "LEGION_PROVISION_TOKEN_FILE"

// CacheTokenFileEnv names the variable that points at the cache's bearer token: in the cache's
// container the token every request but /readyz must present, and in an issue pod's workspace-init
// container the token it presents. Both are projected from Secrets the daemon writes, never an
// environment literal.
const CacheTokenFileEnv = "LEGION_REPOSITORY_CACHE_TOKEN_FILE"

// BucketEnv names the variable that tells a cache's container the Cloud Storage bucket it keeps
// each pack it serves in (runtime.kubernetes.repository_cache.bucket). The daemon sets it on the
// cache container alone, and only where the bucket is configured, together with the ServiceAccount
// the cache pods alone run as (runtime.kubernetes.repository_cache.service_account), the one that
// holds the bucket's grant: no issue pod or controller pod is told it, since an issue pod reads the
// packs through the addresses its cache signs and holds no grant of its own. A cache told no bucket
// serves /tar alone, and a cache of an earlier release ignores the variable.
const BucketEnv = "LEGION_REPOSITORY_CACHE_BUCKET"

// Options is one cache's: the repository, the volume its bare clone lives on (at
// <Root>/<owner>/<repo>.git, workspace.CacheRepository's layout), the provisioning token's file,
// the file holding the bearer token its clients present (read again for every request, so a token
// the Secret's projection rewrote is the one taken), where each fetch's one-shot credential goes
// (the container's TMPDIR), how long between fetches, the address it serves on, its log, the runner
// its git runs under, and the logger its HTTP server writes the errors of a connection to (nil is
// Go's standard logger).
//
// Bucket is the Cloud Storage bucket the cache keeps each pack it serves in (BucketEnv), or empty
// for none: a cache with none serves /tar alone and sends Google nothing, and one with a bucket
// also uploads its packs there and answers GET /packs (Serve). Opening the bucket is no check of
// the cache's start: a bucket that cannot be opened or written is logged at each sync, and the
// cache serves /tar and /healthz as it would with none.
type Options struct {
	Repo           ghrepo.Repository
	Origin         workspace.GitOrigin
	Root           string
	TokenFile      string
	CacheTokenFile string
	CredentialDir  string
	Refresh        time.Duration
	Listen         string
	Bucket         string
	Log            func(line string)
	Run            workspace.Runner
	ErrorLog       *log.Logger
}

// Health is what GET /healthz answers: whether the cache has a clone narrowed to the default branch
// to serve, its repository, the clone's default branch head, when its last fetch in this process
// succeeded (zero before one has), how many bytes a /tar of the clone streams, and how many /tar
// requests it is sending or holding in its queue at the answer (Streams), which the daemon waits to
// reach zero before it replaces a live cache pod. Head and bytes are the clone's: while the cache
// checks a newer snapshot, /tar streams the one it kept (verifiedSnapshotPrefix), whose head and
// size can be a refresh or more behind them. DefaultBranchOnly is absent from an earlier cache
// release and true only after this process validated the clone and its marker.
//
// It carries the cache's room on its volume too, which the daemon's capability report reads: the
// volume's size (VolumeBytes) and the bytes available to the cache (AvailableBytes), from a statfs
// of Options.Root read at the answer, or the error of that statfs where it failed (VolumeError),
// with neither figure; and, for the fetch and for the daily repack, the time of that step's last
// failure for lack of space since its last success (FetchOutOfSpaceAt, RepackOutOfSpaceAt;
// outOfSpace says what counts as one), zero while there is none. The Health a fetch or a repack
// stores holds none of these: the handler joins them at each answer (fillRoom), in the 503 answer
// too, since a volume exists before the first clone does.
//
// A cache of an earlier release answers no streams and none of the room fields, so Streams and the
// two figures are nil there and the rest empty, which counts for nothing.
type Health struct {
	Ready              bool      `json:"ready"`
	DefaultBranchOnly  bool      `json:"defaultBranchOnly,omitempty"`
	Repo               string    `json:"repo"`
	Head               string    `json:"head,omitempty"`
	LastFetchAt        time.Time `json:"lastFetchAt,omitzero"`
	Bytes              int64     `json:"bytes"`
	Streams            *int      `json:"streams,omitempty"`
	VolumeBytes        *uint64   `json:"volumeBytes,omitempty"`
	AvailableBytes     *uint64   `json:"availableBytes,omitempty"`
	VolumeError        string    `json:"volumeError,omitempty"`
	FetchOutOfSpaceAt  time.Time `json:"fetchOutOfSpaceAt,omitzero"`
	RepackOutOfSpaceAt time.Time `json:"repackOutOfSpaceAt,omitzero"`
}

var readVolume = volumestat.Read

const lowRoom = 1 << 30

var outOfSpacePhrases = []string{"No space left on device", "Out of diskspace"}

var repackEvery = 24 * time.Hour

var repackTimeout = 2 * time.Hour

var maxStreams = 32

// Serve listens, then clones the repository onto the volume — or, when the volume holds it, fetches
// into it — then serves until ctx ends:
//
//	GET /readyz   the kubelet's readiness probe, which carries no token: 200 once the narrowed clone
//	              is there to serve, 503 before, and nothing else.
//	GET /healthz  200 {"ready":true,"defaultBranchOnly":true,"repo":"acme/widgets","head":"<default branch sha>",
//	              "lastFetchAt":"…","bytes":N,"streams":S,"volumeBytes":V,"availableBytes":A,
//	              "fetchOutOfSpaceAt":"…","repackOutOfSpaceAt":"…"} once the narrowed clone is
//	              there to serve; 503 {"ready":false,…} before. streams is the /tar requests being
//	              sent or waiting at the answer; volumeBytes and availableBytes are a statfs of the
//	              volume read at the answer, in the 503 answer too, with volumeError in their place
//	              when it fails; each …OutOfSpaceAt is that step's last failure for lack of space
//	              since its last success, absent while there is none (Health).
//	GET /tar      a tar stream of the bare clone's refs and packs (workspace.CacheEntry), taken
//	              under the read lock, so no fetch moves refs or packs while it streams, at most
//	              maxStreams at once, a request past them waiting its turn; 503 before the narrowed
//	              clone is there. Where the cache keeps the files of the snapshot whose history it
//	              checked last (checkHistory, verifiedSnapshotPrefix), the stream is of that snapshot,
//	              naming its digest in workspace.VerifiedHistoryHeader, until a check of a newer one
//	              passes, so it may be a refresh or more behind the head /healthz names; where it
//	              keeps none, the stream is of the clone, naming the digest only where the clone is
//	              the snapshot checked last.
//	GET /packs    where Options.Bucket names a bucket, and only there: the listed set, the refs
//	              and every pack with its index of one snapshot of the narrowed clone, each pack
//	              and index an object of the bucket with a V4 address signed for it on this
//	              request, good for signedLife (workspace.PackManifest, servePacks); 503 while the
//	              cache is not ready with its clone narrowed, as /tar, while no set is listed (a
//	              narrowing drops the set it listed before, so the first set after it is made from
//	              the narrowed packs), or when an address cannot be signed. A cache with no bucket
//	              registers no /packs, so it answers the mux's plain 404 there, as a cache of an
//	              earlier release does.
//
// /tar and /packs answer only a request whose `Authorization: Bearer` is the token CacheTokenFile
// holds now, compared in constant time; any other is 401 and names nothing. /healthz answers any
// request: its health holds no secret and nothing of the repository's content, the same class of
// information as /readyz, so the daemon reads it with no credential at all. Each of them names the
// repository in workspace.CacheRepositoryHeader on every answer it gives past the token, which a
// reader checks is the repository it asked for before it takes anything.
//
// Every fetch holds the write lock for workspace.Fetch, which reaches GitHub with the one-shot
// credential, the isolated git configuration and the pins every holder of a provisioning token
// uses. The cache narrows an old volume before its first fetch, then checks after every fetch that
// it still holds only HEAD's default branch. The daily repack after repackEvery stays outside the
// write lock, which it takes only for a moment first (dropUnheldLocked), so a tar is served while it
// runs (snapshot), and only the next fetch waits for it.
// /readyz and /healthz take no lock, so neither the readiness probe nor a health read ever waits on
// a fetch or a repack. A fetch that fails is logged and tried at the next tick; a previously
// narrowed clone stays ready on its last good state, a restart's clone on the volume included. A
// fetch or a repack that fails for lack of space is reported at /healthz until that step next
// succeeds, the repack's across a restart too (repackOutOfSpaceFile, read before the listener
// serves). A first clone that fails ends Serve with its failure: there is nothing to serve, and the
// kubelet restarts the container. As its container's PID 1, Serve reaps every orphan git leaves it
// after each refresh (reapOrphans).
//
// Where Options.Bucket names a bucket, the cache publishes its packs there (syncPacks) after every
// fetch that succeeds, the first clone included, and again after every repack that succeeds; a
// restart whose first fetch fails publishes the clone it serves as it was, once that clone is
// narrowed. Each sync lists the bucket once, uploads the packs and indexes the listed set lacks and
// each object that the listed set names and the new snapshot keeps, but that the bucket no longer
// holds (putObjects), then switches the listed set to the clone's snapshot, so /packs answers the
// set before it until every object of the new one is in the bucket whole, and then retires what no
// set names any more (retire); a snapshot that lists what the listed set lists already keeps that
// set, its lost objects put back. A narrowing that repacks the clone, and a fresh fill, drop the
// listed set (narrow, fetch), so /packs answers 503 until the sync after it lists the narrowed
// packs, and a failed fetch whose narrowing republished the clone syncs too (refresh). A sync holds
// no lock /tar takes and fails on its own: the cache serves /tar and /healthz as it would with no
// bucket.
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

	if err := c.refresh(ctx); err != nil {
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
	ticker := time.NewTicker(opts.Refresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			return fmt.Errorf("serve %s: %w", opts.Repo, err)
		case <-ticker.C:
			if err := c.refresh(ctx); err != nil && ctx.Err() == nil {
				opts.Log("fetch failed; serving the clone as it was: " + oneLine(err))
			}
			c.checkHistory(ctx)
		}
	}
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
	store            *bucket
	digests          map[string]packDigest
	absent           map[string]absence
	foreign          map[string]bool
	lone             map[string]bool
	clock            clock.Clock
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
	return &cache{
		opts: opts, dir: dir, streams: make(chan struct{}, maxStreams),
		digests: map[string]packDigest{}, absent: map[string]absence{}, foreign: map[string]bool{}, lone: map[string]bool{},
		clock: clock.Real(), packsWrite: packsWriteBound,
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
	fetchErr := workspace.Fetch(ctx, c.opts.Run, workspace.FetchRequest{
		Repo: c.opts.Repo, Origin: c.opts.Origin, CredentialDir: c.opts.CredentialDir, Root: c.opts.Root,
		Token: func() (string, error) { return config.ReadSecretPointer(tokenFileEnv, c.opts.TokenFile) },
		Log:   c.opts.Log, Clock: clock.Real(), Bound: bound,
	})
	present, err := pathExists(c.dir)
	if err != nil {
		return time.Time{}, first, err
	}
	if present {
		c.removeKept(c.dropUnreachedLocked(ctx))
		rewritten := headMissing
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
	for _, entry := range entries {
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
	var size int64
	if err := c.walk(func(_ string, _ fs.DirEntry, info fs.FileInfo) error {
		if info.Mode().IsRegular() {
			size += info.Size()
		}
		return nil
	}); err != nil {
		return err
	}
	c.health.Store(&Health{Ready: true, DefaultBranchOnly: true, Repo: c.opts.Repo.String(), Head: strings.TrimSpace(head.Stdout), LastFetchAt: fetched, Bytes: size})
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
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !c.health.Load().Ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		answer := *c.health.Load()
		streams := int(c.inFlight.Load())
		answer.Streams = &streams
		c.fillRoom(&answer)
		health := &answer
		w.Header().Set(workspace.CacheRepositoryHeader, c.opts.Repo.String())
		w.Header().Set("Content-Type", "application/json")
		if !health.Ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(health)
	})
	mux.HandleFunc("GET /tar", c.authorized(c.serveTar))
	if c.opts.Bucket != "" {
		mux.HandleFunc("GET /packs", c.authorized(c.servePacks))
	}
	return mux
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
