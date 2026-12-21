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

// tokenFileEnv names the variable a cache pod's container points at the implement App's token for
// the repository's owner, projected from the cache's Secret: what a token file's refusal names.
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
	Repo ghrepo.Repository
	// Origin is where each fetch reaches Repo (workspace.GitOrigin): the zero Origin is GitHub.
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

// readVolume is the cache's one reading of its volume: one statfs of a path, volumestat.Read, the
// module's one reader, which the launcher's trimmer reads an issue pod's volume with too. It is a
// package variable so that a test sets the figures a failed step and a /healthz answer read.
var readVolume = volumestat.Read

// lowRoom is the room under which a failed fetch or repack counts as one for lack of space whatever
// git said: 1 GiB available, read when the step failed. git reports a ref it could not write for
// lack of space with neither of outOfSpacePhrases: on 2026-11-19 one deployment's full cache logged
// its fetch's `error: cannot lock ref '<ref>': unable to create directory for <path>`.
const lowRoom = 1 << 30

// outOfSpacePhrases are git's words for a write that found no room, matched case-sensitively in a
// failed step's error, which carries git's stderr (the workspace runner's command failure): the
// system's `No space left on device` after git's `write error`, and git's own `Out of diskspace`
// after its `sha1 file '<path>' write error.`. git 2.47.3 writes both, and on 2026-11-19 one
// deployment's cache logged the second for its repack and then the first for every fetch.
var outOfSpacePhrases = []string{"No space left on device", "Out of diskspace"}

// repackEvery is how long after the clone, or its last repack, a fetch repacks it.
var repackEvery = 24 * time.Hour

// repackTimeout bounds one repack, which follows the repository's size, in place of the runner's
// five-minute slow-command budget. A full `git repack -a -d` of a 3.2 GB, 5.4 million-object clone
// took 361 s at one core on a development host, and a gVisor cache pod ran the same git work four
// to six times slower per core on 2026-10-26, so the five minutes killed it every time, at every
// refresh once it was due. Nothing waits on a repack but the next fetch (refresh): it runs outside
// the clone's write lock, so a tar is served throughout.
var repackTimeout = 2 * time.Hour

// maxStreams is how many /tar streams the cache sends at once; a request past it waits for a stream
// to end, first come first served, within its own deadline. The streams share the pod's sending
// rate evenly, so with no bound every stream slows as the next pod launches, and a large launch
// leaves none of them done: on 2026-10-26 a 4.0 GB clone's cache sent about 400 MB/s in all over
// 290 streams at once, about 48 minutes before any reached its last byte, past the 30 minutes an
// issue pod's fetch then gave the stream and its verification together, so every fetch failed and
// started over. A stream that keeps receiving is no longer ended by a clock: it holds the
// low-speed bound instead, 1 MiB in 5 minutes (workspace.CacheStreamLowSpeedBytes), which a share
// of that rate is far above, so those 290 would now each reach their last byte. The bound stays
// because a launch waits out its pod's fetch (sandbox.Runtime.ProvisionBound), holding the node it
// reserved and the issue's lifecycle lane for as long as the stream runs. Bounded, a stream takes
// its share of the rate among maxStreams, and the queue drains at the same total rate.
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

// cache is Serve's state: lock is the clone's refs and packs as a tar reads them, written by every
// fetch and read by every tar, and it orders each tar's take of the snapshot kept of the history
// checked last (verified) against a switch or a drop of it; maint keeps a fetch, a repack and a
// sync of the packs from running at once, and is held by refresh, and by Serve for the sync of a
// clone whose first fetch failed; health is what /healthz answers, swapped whole after each fetch
// and repack; room is each step's last failure for lack of space, which /healthz joins to health at
// each answer; streams holds one token per /tar stream being sent, maxStreams at most; inFlight
// counts the /tar requests being sent or waiting for a token, which /healthz reports as
// Health.Streams.
//
// Where Options.Bucket names a bucket: listed is the listed set every /packs answer is signed from,
// nil until a sync installed one and again from a narrowing that repacks the clone or a fresh
// fill until the next sync (narrow, fetch), swapped whole by each sync that succeeds and finds the
// clone's snapshot changed; and, under maint, store is the bucket a sync opened (nil until one did),
// digests the figures of each pack and index file the last snapshot held (packDigest), absent the
// objects no set names any more, each since the sync that first left it out (absence), foreign the
// names under the prefix the cache does not write that it has logged, and lone the names of the
// clone's packs without an index, and indexes without a pack, that it has logged leaving out of the
// set (leaveOut). clock is the time the switches and retirement read, the real one but in a test.
// verified is the last snapshot of the clone whose history the cache checked whole (verifyHistory),
// with the repository that keeps its files, nil while there is none, swapped whole under maint and
// the write lock, and read by each /tar under the read lock (keptSnapshot), so a tar takes the files
// of one snapshot whole.
//
// packsGate orders each /packs answer against every change of what /packs may answer: an answer
// holds its read side from its last check of health and listed through its write (servePacks), and
// the cache going unready and the listed set dropped or replaced take its write side (lockPacks).
// It is no lock /tar or a refresh holds otherwise, so /packs answers 503 during a repack rather
// than wait for it. packsWrite is the write deadline of each /packs answer (packsWriteBound, a
// test's shorter one), which bounds how long an answer holds the read side; an answer that cannot
// set it is 503 before it writes. packsChecked and
// packsGateBlocked are a test's seams, nil outside tests: the first runs in an answer after its
// last check, holding the read side, before its write; the second runs where a change finds the
// gate held.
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

// room is the time of the fetch's and of the repack's last failure for lack of space since that
// step's last success, zero for a step with none. It is kept apart from health because
// publishLocked stores a new Health whole at every publish, which would drop a failure kept there,
// and it has a mutex of its own because the handler reads it while refresh writes it.
type room struct {
	mu     sync.Mutex
	fetch  time.Time
	repack time.Time
}

// failures is the two steps' failure times as they stand.
func (r *room) failures() (fetch, repack time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fetch, r.repack
}

// setFetch records at as the fetch's last failure for lack of space; the zero time clears it.
func (r *room) setFetch(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fetch = at
}

// setRepack records at as the repack's last failure for lack of space; the zero time clears it.
func (r *room) setRepack(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repack = at
}

// newCache is the state Serve keeps for opts' clone at dir.
func newCache(opts Options, dir string) *cache {
	return &cache{
		opts: opts, dir: dir, streams: make(chan struct{}, maxStreams),
		digests: map[string]packDigest{}, absent: map[string]absence{}, foreign: map[string]bool{}, lone: map[string]bool{},
		clock: clock.Real(), packsWrite: packsWriteBound,
	}
}

// outOfSpace is whether err, the failure of the fetch or of the repack, is one for lack of space:
// its text holds one of outOfSpacePhrases, or the volume has less than lowRoom available now. Its
// callers ask before removePartialPacks runs, since that removal frees what the failed step wrote.
// A statfs that fails here counts for nothing, so the failure is then one for lack of space by
// git's words alone; /healthz names that statfs's error at every answer.
func (c *cache) outOfSpace(err error) bool {
	text := err.Error()
	if slices.ContainsFunc(outOfSpacePhrases, func(phrase string) bool { return strings.Contains(text, phrase) }) {
		return true
	}
	reading, err := readVolume(c.opts.Root)
	return err == nil && reading.AvailableBytes < lowRoom
}

// fillRoom sets health's room fields: the volume's figures from a statfs of Options.Root read now,
// or that statfs's error and no figures, and each step's failure time as room holds it.
func (c *cache) fillRoom(health *Health) {
	if reading, err := readVolume(c.opts.Root); err != nil {
		health.VolumeError = err.Error()
	} else {
		health.VolumeBytes, health.AvailableBytes = &reading.SizeBytes, &reading.AvailableBytes
	}
	health.FetchOutOfSpaceAt, health.RepackOutOfSpaceAt = c.room.failures()
}

// refresh fetches the clone from GitHub under the write lock (cloning it the first time) and
// publishes what it then holds; then, when a repack is due, repacks it (repack). The token is read
// from its file again before every transfer (workspace.Fetch), as the file stands then. The repack
// runs outside the write lock: it changes no ref and adds no object, and an open pack stays readable
// after the repack removes it, so a tar is served while it runs (snapshot takes a pack that vanished
// between its listing and its opening again). maint keeps the next fetch from starting until the
// repack ends. A fetch that fails has the partial packs its `git index-pack` left removed, as a
// failed repack does. Once both have ended, and no git of this process runs, the orphans git left
// are reaped (reapOrphans).
//
// Where the cache keeps a bucket, a fetch that succeeds is followed by a sync of the packs
// (syncPacks), before a repack that is due, and a repack that succeeds by another, so the listed
// set follows each change of the clone's packs; a sync that fails changes nothing of the rest,
// and the repack that is due still runs. A fetch that fails is followed by a sync only where the
// cache serves its narrowed clone again and lists no set (syncUnlisted): its narrowing repacked
// away a pack the failed fetch left, which dropped the set listed before.
//
// A fetch that fails for lack of space (outOfSpace, asked before the removal frees what it left)
// is recorded in room, and the next fetch that succeeds clears it; the first clone, onto a volume
// that held none, is not recorded, since a cache whose first clone fails never turns ready. Such a
// fetch, a fresh fill too, also drops a snapshot /tar keeps that holds packs the clone does not
// (dropUnheldLocked), which would hold their room until the next repack, or for good where no
// clone is left to repack. The publish after a repack is neither step's, so its failure is not
// recorded either. A recorded failure changes nothing of the schedule: a failed fetch ends its
// refresh as any failure does, and the next refresh whose fetch succeeds runs the repack that is
// due.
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
	// A fresh fill (the first one onto an empty volume, or the one after a clone the cache removed)
	// starts its own repack clock: its packs are new, and a record that outlived the old clone on
	// the volume would repack the new one at once, on a volume that may have had no room minutes
	// before.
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

// lastRepackFile is where the cache keeps, on its own volume beside the clone, when it last
// repacked or tried to: a cache pod is replaced at every image change and on eviction, more often
// than repackEvery, and a time kept in memory alone would start the wait again with every new
// process, so the clone would never be repacked.
const lastRepackFile = ".legion-last-repack"

// recordedRepack is when the clone was last repacked, or a repack last tried, as lastRepackFile
// records it, and whether it records one that reads as an RFC 3339 time. With none, the process's
// first fetch starts the record and repacks nothing: a clone just cloned needs no repack.
func (c *cache) recordedRepack() (time.Time, bool) {
	at, err := c.readTime(lastRepackFile)
	return at, err == nil
}

// recordRepack takes at as the clone's last repack, or last tried one, in memory and in
// lastRepackFile, logging a failed write: a lost record costs one repack too early, nothing more.
func (c *cache) recordRepack(at time.Time) {
	c.lastRepack = at
	if err := c.writeTime(lastRepackFile, at); err != nil {
		c.opts.Log("record the last repack: " + oneLine(err))
	}
}

// repackOutOfSpaceFile is where the cache keeps, on its own volume beside lastRepackFile and
// outside the clone, so /tar never streams it, the time of the repack's last failure for lack of
// space, as one RFC 3339 UTC time and a line feed: a repack runs once a repackEvery, and a cache
// pod is replaced more often than that, so a failure kept in memory alone would be gone from the
// pod that replaced it until a repack failed again, a day later. The next repack that succeeds
// removes it, so a failure stays reported for up to a repackEvery after its claim is grown. A
// fetch's failure is kept in memory alone: the next fetch, a Refresh later, reports it again.
const repackOutOfSpaceFile = ".legion-repack-out-of-space"

// keepRepackFailure writes at to repackOutOfSpaceFile, logging a failure: room keeps it in memory
// all the same, so only a process that replaces this one misses it.
func (c *cache) keepRepackFailure(at time.Time) {
	if err := c.writeTime(repackOutOfSpaceFile, at); err != nil {
		c.opts.Log("keep the repack's failure for lack of space: " + oneLine(err))
	}
}

// dropRepackFailure removes repackOutOfSpaceFile once a repack has succeeded, logging a failure
// other than its absence.
func (c *cache) dropRepackFailure() {
	if err := os.Remove(filepath.Join(c.opts.Root, repackOutOfSpaceFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.opts.Log("remove the kept repack failure for lack of space: " + oneLine(err))
	}
}

// loadRepackFailure reads repackOutOfSpaceFile into room, which Serve does before its listener
// serves, so the process's first /healthz answer, the 503 one included, carries a failure the
// process before it kept. A file it cannot read, or whose text is no RFC 3339 time, is logged and
// ignored; no file is no failure.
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

// writeTime writes at to the file name under Options.Root, beside the clone, as one RFC 3339 UTC
// time and a line feed: the shape of lastRepackFile and repackOutOfSpaceFile alike.
func (c *cache) writeTime(name string, at time.Time) error {
	return os.WriteFile(filepath.Join(c.opts.Root, name), []byte(at.UTC().Format(time.RFC3339)+"\n"), 0o644)
}

// readTime is the time the file name under Options.Root holds, as writeTime writes it. Its error is
// os.ReadFile's as it returns it, so a caller tells a file that is not there (fs.ErrNotExist), or
// time.Parse's for a text that is no RFC 3339 time.
func (c *cache) readTime(name string) (time.Time, error) {
	body, err := os.ReadFile(filepath.Join(c.opts.Root, name))
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(string(body)))
}

// fetch fetches the clone from GitHub under the write lock (workspace.Fetch) and publishes what it
// then holds, answering when, and whether it was a fresh fill onto a volume that held no clone the
// cache wrote (workspace.OwnCacheRepository), which gets workspace.CacheFetchTimeout rather than
// workspace.FetchTimeout. A clone the cache held is narrowed before the fetch (narrow), and the
// fetch is marked as begun meanwhile (defaultBranchFetchFile), so that the next fetch narrows
// afresh a clone a killed fetch left; whatever clone is there after the fetch is narrowed then. A
// fetch that fails is the answer, and a cache that served before it serves the clone again,
// narrowed, as of its last fetch.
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
		// A fresh fill replaces whatever clone a set listed before it was made from (one this
		// process removed): /packs answers none until the sync after the fill lists its packs.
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
		// First, before any other git command can fail: a kept snapshot the default branch no
		// longer reaches stops being streamed.
		c.removeKept(c.dropUnreachedLocked(ctx))
		rewritten := headMissing
		if previous != "" {
			changed, err := c.defaultBranchRewritten(ctx, previous)
			if err != nil {
				return time.Time{}, first, err
			}
			rewritten = rewritten || changed
		}
		// A fetch that failed after it wrote its pack (its ref update refused, say) leaves objects
		// no ref reaches; the narrowing's repack drops them before the cache serves again.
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
		// A cache that served before the fetch serves the clone as it now is, still as of its last
		// fetch: the narrowing after the failed fetch answered unready while it repacked.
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

// repackMemory bounds the repack's memory, which git leaves unbounded by default: one thread, a
// 256 MiB delta window, 64 MiB of delta and delta-base caches, and pack data mapped 64 MiB at a
// time up to 512 MiB. A full repack of a 3.2 GB, 5.4 million-object clone peaked at 4.35 GiB
// resident without it, past the cache container's 4Gi default memory limit, and at 1.78 GiB with
// it, taking 7m04s rather than 6m07s at one core (sjawhar/legion#2240). It writes no bitmap
// either: the cache serves no git protocol and streams no `.bitmap`, so one costs time and memory
// for nothing. CacheGitWithin puts these after the smaller pack settings every other cache git
// command gets, so these win for the repack.
var repackMemory = []string{
	"-c", "pack.threads=1", "-c", "pack.windowMemory=256m", "-c", "pack.deltaCacheSize=64m",
	"-c", "core.deltaBaseCacheLimit=64m", "-c", "core.packedGitLimit=512m", "-c", "core.packedGitWindowSize=64m",
	"-c", "repack.writeBitmaps=false",
}

// runRepack runs `git repack -a -d` on the clone within repackTimeout and repackMemory: the
// narrowing's repack and the daily one alike.
func (c *cache) runRepack(ctx context.Context) error {
	_, err := workspace.CacheGitWithin(ctx, c.opts.Run, c.dir, repackTimeout, slices.Concat(repackMemory, []string{"repack", "-a", "-d", "--quiet"})...)
	return err
}

// repack runs `git repack -a -d` on the clone within repackTimeout and repackMemory. One that fails
// is logged, its partial packs are removed at once, and it is tried again a repackEvery later
// rather than at the next fetch, so one that cannot fit never holds maint, and the cache's CPU,
// from fetch to fetch. Either way the attempt's time is recorded (recordRepack). Removing the
// partial packs (removePartialPacks) is what keeps a repack that keeps failing from filling the
// cache's volume: on 2026-10-26 one deployment's cache's 20Gi volume filled with two killed
// repacks' 13 GB of `tmp_pack_*` files, after which every fetch failed `No space left on device`
// (sjawhar/legion#2240).
//
// One that fails for lack of space (outOfSpace, asked before the removal frees what it left) is
// recorded in room and kept in repackOutOfSpaceFile, written once the removal has freed that room,
// so the write has some; one that succeeds clears both. Neither changes when the next repack runs.
// It answers whether the repack succeeded, which is whether the clone's packs changed. Before it
// runs, under the write lock, it drops a snapshot /tar keeps that holds packs the clone no longer
// does (dropUnheldLocked), which would hold a third set of packs on the volume through the repack.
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

// removePartialPacks removes, and logs, each partial pack a killed git left in the clone's
// objects/pack: every `tmp_*` git writes there (a pack, its index, reverse index, bitmap and mtimes
// as it receives or writes them), and the `.tmp-*` pack pack-objects writes for a repack before
// renaming it. Its callers run it only while no git of the cache runs: after OwnCacheRepository takes
// the clone and before narrowing, and after a failed narrowing, fetch, or repack under maint. It
// looks only in objects/pack, and only when neither objects nor objects/pack is a link.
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

// reapOrphans reaps, when this process is its container's PID 1, every exited process it was
// handed as their parent died: git's helpers (`git remote-https`, `git index-pack`) outlive a git
// that dies on an error, and the kernel gives them to PID 1, which nothing else waits for. On
// 2026-10-26 one deployment's cache held 56 such zombies, two more at every refresh. It runs only between
// refreshes, with no git of this process running, so every process left to it is such an orphan
// and none is a child an exec.Cmd still waits for. As launcher.reapNamespace does, it waits on
// each process by id with WNOHANG, so it never blocks on one still running.
func reapOrphans(log func(string)) {
	if os.Getpid() != 1 {
		return
	}
	if _, err := reapExited(); err != nil {
		log("reap the orphans git left: " + oneLine(err))
	}
}

// reapExited waits, with WNOHANG, on every process /proc lists but this one and PID 1, and answers
// how many it reaped. A process that is not this one's child answers ECHILD and is passed over.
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

// publish makes /healthz answer ready with what the clone holds, fetched when it was last fetched
// (zero when this process has not fetched it).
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

// walk calls visit, in lexical order, for every regular file and directory of the clone the tar
// streams (walkEntries).
func (c *cache) walk(visit func(name string, entry fs.DirEntry, info fs.FileInfo) error) error {
	return walkEntries(c.dir, visit)
}

// walkEntries calls visit, in lexical order, for every regular file and directory of the git
// directory gitDir that a tar streams, with its slash-separated path relative to gitDir: its
// history and refs (workspace.WalkCacheEntries), nothing of its own configuration, and no temporary
// or lock file git is writing.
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

// authorized serves next only for a request whose bearer token is the one CacheTokenFile holds
// now, naming the repository in workspace.CacheRepositoryHeader; any other request is 401 and
// names nothing. A token file it cannot read is 500, logged.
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

// serveTar streams the snapshot tarSnapshot takes: the files kept of the history checked last, where
// the cache keeps them, or else the clone as it stood when the stream began, its refs and packs
// taken under the read lock, then sent with no lock held, so a slow or stalled reader holds nothing
// a refresh waits on. Before the first clone is there it answers 503 at once, without waiting on
// the lock the clone holds. Once maxStreams streams are being sent it waits, holding no lock and no
// open pack, for one of them to end, first come first served, and gives up with nothing sent when
// its request ends first. A failure once the stream has begun aborts the connection, so the reader
// sees a broken transfer rather than a tar that merely ends early. A stream of the snapshot whose
// history the cache checked whole names that history's digest (vouchedHistory) in
// workspace.VerifiedHistoryHeader, so the issue pod need not check it again.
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

// tarEntry is one entry of a snapshot of the clone: its tar header, and for a file either its bytes
// (HEAD, packed-refs and the refs) or, for a pack, the pack opened.
type tarEntry struct {
	header *tar.Header
	body   []byte
	file   *os.File
}

// tarSnapshot takes everything one /tar stream sends, and the digest the stream names
// (vouchedHistory), "" for none: the files the cache keeps of the snapshot whose history it checked
// last, with that snapshot's digest, where it keeps them (keptSnapshot), and otherwise the clone
// (snapshot), naming the digest of the snapshot checked last only where the clone is that snapshot.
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

// keptSnapshot takes, under the read lock, the files the cache keeps of the snapshot whose history
// it checked last (verified), and that snapshot's digest. No fetch, repack or check changes those
// files, and a switch or a drop of them waits for the lock, so the snapshot is one whole. It
// answers false where the clone is not narrowed or the cache keeps no such files, and where they
// cannot be taken or are not the snapshot's, which it logs, so /tar streams the clone itself.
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

// snapshot takes, under the read lock, everything one tar stream of the clone sends (takeEntries):
// each entry's header, the refs' bytes, and each pack opened. No fetch runs while it holds the lock,
// so the refs it read name only objects in the packs the clone held; a pack never changes once
// written, and an open pack stays readable after a repack removes it, so the stream needs no lock.
// A repack may run meanwhile (refresh): it adds a pack and removes the ones it replaced, and the
// snapshot must have taken all of the old ones or the new one. So a snapshot whose pack was removed
// before it opened it, or that finds the clone's packs other than the ones it took once it has
// taken them, is taken again, up to snapshotTries times, snapshotPause apart: a repack moves its
// packs in moments at its very end.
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

// snapshotTries and snapshotPause bound snapshot's retakes while a repack moves its packs.
const (
	snapshotTries = 20
	snapshotPause = 250 * time.Millisecond
)

// snapshotWalked, when set, runs in each snapshot between taking the clone's entries and checking
// its packs are still those: a test's seam for a repack landing there. Nil outside tests.
var snapshotWalked func()

// errPacksMoved is a snapshot that found the clone's packs changed once it had taken them.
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

// takeEntries takes everything one tar stream of the git directory gitDir sends (walkEntries):
// each entry's header, the refs' bytes, and each pack and index opened, which it also answers by
// path. Where one cannot be taken it closes what it opened.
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

// samePacks is errPacksMoved when the packs the clone holds now (the walk's entries under
// objects/pack) are not exactly taken.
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

// closeEntries closes every pack a snapshot opened.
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

// oneLine is err's text on one line, its lines joined by " | ", as the fetch logs a retried failure.
func oneLine(err error) string {
	return strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " | ")
}
