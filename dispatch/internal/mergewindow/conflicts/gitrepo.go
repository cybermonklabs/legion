package conflicts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchsettings"
)

//carry:part maintenance.go

const comparisonStore = "comparison-objects"
const landingCacheSize = 8192

const beforeCacheSize = 8192

const renameCacheSize = 8192

const blobHashCacheSize = 65536

const conflictMergeCacheSize = 8192

const maxHaveCommits = 100_000

//carry:part maintenance.go

const defaultStall = 30 * time.Second
const fetchedRefs = "refs/fetched/"

//carry:part maintenance.go

type repository struct {
	gitSpace         func() error
	fetch            sync.Mutex
	objects          sync.RWMutex
	work             atomic.Int64
	maintainAt       atomic.Int64
	maintaining      atomic.Bool
	maintenance      sync.WaitGroup
	maintenanceEnd   context.Context
	maintenanceMu    *sync.RWMutex
	dir              string
	scratch          string
	home             string
	url              string
	fileOrigin       bool
	httpOrigin       bool
	stall            time.Duration
	relay            string
	haveCommits      map[string]bool
	compMu           sync.Mutex
	compPool         []string
	landings         *memoCache[landingKey, landing]
	befores          *memoCache[beforeKey, beforeEntry]
	renames          *memoCache[renameKey, map[string]string]
	unlabelledHashes *memoCache[string, [32]byte]
	conflictMerges   *memoCache[string, bool]
	changeDiffs      *memoCache[changeDiffKey, *diffSummary]
	protMeta         *memoCache[beforeKey, *protSummary]
	shortCircuits    atomic.Int64
	base             atomic.Pointer[string]
	statsMu          sync.Mutex
	gitStats         map[string]GitCommandStats
	passes           []MaintenancePass
	baseMoves        []BaseMove
	format           atomic.Pointer[string]
	hooks            repositoryHooks
}

func (r *repository) store() string {
	return filepath.Join(r.dir, comparisonStore)
}
func (r *repository) objectFormat() string {
	if format := r.format.Load(); format != nil {
		return *format
	}
	return "sha1"
}

//carry:part git_runner.go

//carry:part memo_cache.go

func (h *handler) repository(repo string) (*repository, error) {
	return h.repositoryByIdentity(repo, 0)
}

func (h *handler) repositoryByIdentity(repo string, identity int64) (*repository, error) {
	repo, err := dispatchsettings.ParseRepo(repo)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	key := filepath.Join(owner, name)
	if identity > 0 {
		key = filepath.Join(".review-repositories", strconv.FormatInt(identity, 10), key)
	}
	dir := filepath.Join(h.gitDir, key)
	rel, err := filepath.Rel(h.gitDir, dir)
	if err != nil || !filepath.IsLocal(rel) || rel != key {
		return nil, errors.New("repo's clone directory would leave the worker's git directory")
	}
	h.reposMu.Lock()
	defer h.reposMu.Unlock()
	if r := h.repos[key]; r != nil {
		return r, nil
	}
	r := &repository{
		gitSpace:         h.gitSpace,
		dir:              dir,
		scratch:          filepath.Join(h.gitDir, ".comparisons"),
		home:             filepath.Join(h.gitDir, ".home"),
		url:              h.origin + "/" + repo + ".git",
		fileOrigin:       strings.HasPrefix(h.origin, "file://"),
		httpOrigin:       strings.HasPrefix(h.origin, "http://"),
		stall:            h.stall,
		relay:            h.relay,
		maintenanceEnd:   h.maintenanceEnd,
		maintenanceMu:    &h.maintenanceMu,
		haveCommits:      make(map[string]bool),
		landings:         newMemoCache[landingKey, landing](landingCacheSize),
		befores:          newMemoCache[beforeKey, beforeEntry](beforeCacheSize),
		renames:          newMemoCache[renameKey, map[string]string](renameCacheSize),
		unlabelledHashes: newMemoCache[string, [32]byte](blobHashCacheSize),
		conflictMerges:   newMemoCache[string, bool](conflictMergeCacheSize),
		changeDiffs:      newMemoCache[changeDiffKey, *diffSummary](landingCacheSize),
		protMeta:         newMemoCache[beforeKey, *protSummary](beforeCacheSize),
		gitStats:         make(map[string]GitCommandStats),
	}
	h.repos[key] = r
	return r, nil
}

func (r *repository) prepareAll(ctx context.Context, via remote, groups [][]string) []error {
	errs := make([]error, len(groups))
	err := r.prepare(ctx, via, slices.Concat(groups...))
	if err == nil {
		return errs
	}
	if len(groups) == 1 || errors.Is(err, errGitDiskPressure) {
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	for i, group := range groups {
		errs[i] = r.prepare(ctx, via, group)
	}
	return errs
}

func (r *repository) prepare(ctx context.Context, via remote, shas []string) error {
	fetched, err := r.fetchMissing(ctx, via, shas)
	if fetched {
		r.worked(ctx)
	}
	return err
}

func (r *repository) recordHaveCommit(sha string) {
	if r.haveCommits[sha] {
		return
	}
	if len(r.haveCommits) >= maxHaveCommits {
		clear(r.haveCommits)
	}
	r.haveCommits[sha] = true
}

func (r *repository) fetchMissing(ctx context.Context, via remote, shas []string) (bool, error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	if err := r.refuseWithoutSpace(ctx); err != nil {
		return false, err
	}
	named := ""
	for _, sha := range shas {
		if named = commitid.FormatName(sha); named != "" {
			break
		}
	}
	if err := r.create(ctx, named); err != nil {
		return false, err
	}
	var unknown []string
	var seen map[string]bool
	for _, sha := range shas {
		if sha == "" || r.haveCommits[sha] || seen[sha] {
			continue
		}
		if seen == nil {
			seen = make(map[string]bool, len(shas))
		}
		seen[sha] = true
		unknown = append(unknown, sha)
	}
	if len(unknown) == 0 {
		return false, nil
	}

	g := gitRunner{repo: r, dir: r.dir, via: via}
	stamp := fmt.Sprintf("%s%020d/", fetchedRefs, time.Now().UnixNano())
	var stdin bytes.Buffer
	for _, sha := range unknown {
		stdin.WriteString(sha)
		stdin.WriteString("^{commit}\n")
	}

	var refspecs []string
	var toFetch []string
	out, err := g.execute(ctx, stdin.Bytes(), false, "cat-file", "--batch-check=%(objecttype)")
	if err == nil {
		trimmed := strings.TrimSuffix(string(out), "\n")
		var lines []string
		if trimmed != "" {
			lines = strings.Split(trimmed, "\n")
		}
		if len(lines) == len(unknown) {
			for i, sha := range unknown {
				if strings.TrimSpace(lines[i]) == "commit" {
					r.recordHaveCommit(sha)
				} else {
					refspecs = append(refspecs, sha+":"+stamp+sha)
					toFetch = append(toFetch, sha)
				}
			}
		} else {
			err = fmt.Errorf("unexpected cat-file --batch-check line count: got %d, want %d", len(lines), len(unknown))
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		for _, sha := range unknown {
			if _, checkErr := g.local(ctx, "cat-file", "-e", "--", sha+"^{commit}"); checkErr != nil {
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				refspecs = append(refspecs, sha+":"+stamp+sha)
				toFetch = append(toFetch, sha)
			} else {
				r.recordHaveCommit(sha)
			}
		}
	}
	if len(refspecs) == 0 {
		return false, nil
	}
	_, err = g.run(ctx, nil, append([]string{"fetch", "--no-tags", "--no-write-fetch-head", "--filter=blob:none", "--", "origin"}, refspecs...)...)
	if err == nil {
		for _, sha := range toFetch {
			r.recordHaveCommit(sha)
		}
	}
	return true, err
}

func (r *repository) refuseWithoutSpace(ctx context.Context) error {
	if r.gitSpace == nil {
		return nil
	}
	err := r.gitSpace()
	if err != nil && !r.maintaining.Load() && r.storeOver() {
		r.startMaintenance(ctx)
	}
	return err
}

func (r *repository) makeDirs() error {
	for _, dir := range []string{r.home, r.scratch, filepath.Dir(r.dir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare the worker's git directories: %w", err)
		}
	}
	return nil
}

func (r *repository) create(ctx context.Context, named string) error {
	if err := r.makeDirs(); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(r.dir, "HEAD")); err == nil {
		if r.format.Load() == nil {
			out, err := (&gitRunner{repo: r, dir: r.dir}).local(ctx, "rev-parse", "--show-object-format")
			if err != nil {
				return fmt.Errorf("read the clone's object format: %w", err)
			}
			kept := strings.TrimSpace(string(out))
			r.format.Store(&kept)
		}
		if named == "" || named == r.objectFormat() {
			return r.ensureStore()
		}
		if held, err := r.holdsObjects(ctx); err != nil {
			return err
		} else if held {
			return r.ensureStore()
		}
		r.objects.Lock()
		defer r.objects.Unlock()
		r.compMu.Lock()
		for _, dir := range r.compPool {
			_ = os.RemoveAll(dir)
		}
		r.compPool = nil
		r.compMu.Unlock()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	format := named
	if format == "" {
		format = r.objectFormat()
	}
	r.format.Store(&format)
	clear(r.haveCommits)
	r.landings.clear()
	r.befores.clear()
	r.renames.clear()
	r.unlabelledHashes.clear()
	r.conflictMerges.clear()
	r.changeDiffs.clear()
	r.protMeta.clear()
	r.base.Store(nil)
	if err := os.RemoveAll(r.dir); err != nil {
		return err
	}
	made, err := os.MkdirTemp(r.scratch, "clone-")
	if err != nil {
		return err
	}
	g := gitRunner{repo: r, dir: made}
	if err := g.initBare(ctx); err != nil {
		_ = os.RemoveAll(made)
		return err
	}
	if err := os.Rename(made, r.dir); err != nil {
		_ = os.RemoveAll(made)
		return err
	}
	return r.ensureStore()
}

func (r *repository) ensureStore() error {
	if err := os.MkdirAll(r.store(), 0o700); err != nil {
		return fmt.Errorf("make the comparison store: %w", err)
	}
	return nil
}

func (r *repository) holdsObjects(ctx context.Context) (bool, error) {
	out, err := (&gitRunner{repo: r, dir: r.dir}).local(ctx, "count-objects", "-v")
	if err != nil {
		return false, fmt.Errorf("count the clone's objects: %w", err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if name, value, ok := strings.Cut(line, ": "); ok && (name == "count" || name == "in-pack") && value != "0" {
			return true, nil
		}
	}
	return false, nil
}

//carry:part maintenance.go

var errGitDiskPressure = errors.New("merge window git disk pressure")

func checkGitVolume(dir string, statfs func(string, *syscall.Statfs_t) error) error {
	var volume syscall.Statfs_t
	for {
		err := statfs(dir, &volume)
		if err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, os.ErrNotExist) || parent == dir {
			return fmt.Errorf("%w: cannot read Git volume capacity: %w", errGitDiskPressure, err)
		}
		dir = parent
	}
	if volume.Blocks == 0 || volume.Bsize == 0 {
		return fmt.Errorf("%w: Git volume reported no capacity", errGitDiskPressure)
	}
	blockSize := uint64(volume.Bsize)
	reserveBlocks := min(volume.Blocks/5, (4<<30)/blockSize)
	if volume.Bavail <= reserveBlocks {
		return fmt.Errorf("%w: refusing to start Git work with %d bytes available (%.1f%%); need more than %d bytes",
			errGitDiskPressure, volume.Bavail*blockSize, 100*float64(volume.Bavail)/float64(volume.Blocks), reserveBlocks*blockSize)
	}
	return nil
}

//carry:part maintenance.go

func (r *repository) enterBase(ctx context.Context, base string) {
	for {
		recorded := r.recordedBase()
		if base == recorded {
			return
		}
		if recorded != "" {
			older, err := r.precedes(ctx, base, recorded)
			if err != nil && ctx.Err() == nil {
				slog.Warn("merge window: kept the base, since git could not tell whether the request's base precedes it", "repository", r.dir, "error", err)
			}
			if err != nil || older {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		r.hooks.runBeforeBaseMove(base)
		started := time.Now()
		held, moved, err := r.moveBase(recorded, base)
		if !moved {
			continue
		}
		move := BaseMove{Started: started, HeldSeconds: held.Seconds()}
		if err != nil {
			move.Error = err.Error()
			slog.Warn("merge window: a base move failed", "repository", r.dir, "error", err, "held_seconds", move.HeldSeconds)
		} else {
			slog.Info("merge window: base move", "repository", r.dir, "held_seconds", move.HeldSeconds)
		}
		r.recordBaseMove(move)
		return
	}
}

func (r *repository) recordedBase() string {
	if base := r.base.Load(); base != nil {
		return *base
	}
	return ""
}

func (r *repository) precedes(ctx context.Context, base, recorded string) (bool, error) {
	r.objects.RLock()
	defer r.objects.RUnlock()
	g := gitRunner{repo: r, dir: r.dir}
	_, err := g.local(ctx, "merge-base", "--is-ancestor", "--", base, recorded)
	if err == nil {
		return true, nil
	}
	if ExitedOne(err) {
		return false, nil
	}
	return false, err
}

func (r *repository) moveBase(recorded, base string) (held time.Duration, moved bool, err error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	asked := time.Now()
	r.objects.Lock()
	defer func() {
		r.objects.Unlock()
		held = time.Since(asked)
	}()
	if r.recordedBase() != recorded {
		return 0, false, nil
	}
	r.clearKept()
	r.base.Store(&base)
	store := r.store()
	loose := looseDirs(store)
	if len(loose) == 0 {
		return 0, true, nil
	}
	trash := ""
	trashes := filepath.Join(r.dir, maintenanceTrash)
	if os.MkdirAll(trashes, 0o700) == nil {
		if made, mkErr := os.MkdirTemp(trashes, "base-"); mkErr == nil {
			trash = made
		}
	}
	for _, name := range loose {
		dir := filepath.Join(store, name)
		if trash != "" && os.Rename(dir, filepath.Join(trash, name)) == nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return 0, true, err
		}
	}
	return 0, true, nil
}

func looseDirs(objects string) []string {
	entries, _ := os.ReadDir(objects)
	var loose []string
	for _, entry := range entries {
		if ok, _ := filepath.Match("[0-9a-f][0-9a-f]", entry.Name()); ok {
			loose = append(loose, entry.Name())
		}
	}
	return loose
}

func (r *repository) clearKept() {
	r.landings.clear()
	r.befores.clear()
	r.renames.clear()
	r.changeDiffs.clear()
	r.protMeta.clear()
}

//carry:part maintenance.go

//carry:part conflict_questions.go

//carry:part forward_merges.go

//carry:part maintenance.go

//carry:part git_runner.go

func (r *repository) borrowComparison(ctx context.Context) (string, error) {
	r.compMu.Lock()
	if n := len(r.compPool); n > 0 {
		dir := r.compPool[n-1]
		r.compPool = r.compPool[:n-1]
		r.compMu.Unlock()
		return dir, nil
	}
	r.compMu.Unlock()

	if err := os.MkdirAll(r.scratch, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(r.scratch, "comparison-")
	if err != nil {
		return "", err
	}
	g := gitRunner{repo: r, dir: dir}
	if err := g.initBare(ctx); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "refs", "heads"), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func (r *repository) returnComparison(dir string) {
	r.compMu.Lock()
	r.compPool = append(r.compPool, dir)
	r.compMu.Unlock()
}
