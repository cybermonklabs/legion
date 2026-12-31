package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"cloud.google.com/go/storage"
	"golang.org/x/sys/unix"
)

var errNamedWithdrawal = errors.New("named generation withdrawn")
var errInstalledBaseSync = errors.New("sync installed base")

type reservation struct {
	dir  string
	file *os.File
}

func newStaging(repoDir, generation string) (reservation, error) {
	if !ValidGeneration(generation) {
		return reservation{}, errors.New("staging requires a generation UUID")
	}
	dir := filepath.Join(repoDir, "staging", generation)
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return reservation{}, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return reservation{}, err
	}
	stage := reservation{dir: dir}
	var success bool
	defer func() {
		if !success {
			stage.close()
		}
	}()
	file, err := os.OpenFile(filepath.Join(dir, "staging.lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return reservation{}, err
	}
	stage.file = file
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return reservation{}, err
	}
	success = true
	return stage, nil
}

func reserve(repoDir string, entry Entry, recovery bool) (reservation, error) {
	if entry.RepositoryID <= 0 {
		return reservation{}, errors.New("reservation requires a repository ID")
	}
	stage, err := newStaging(repoDir, entry.Generation)
	if err != nil {
		return reservation{}, err
	}
	var success bool
	defer func() {
		if !success {
			stage.close()
		}
	}()
	dir := stage.dir
	if err := os.WriteFile(filepath.Join(dir, "raw-size"), []byte(strconv.FormatInt(entry.Raw.Size, 10)+"\n"), 0600); err != nil {
		return reservation{}, err
	}
	if err := writeSelection(dir, entry); err != nil {
		return reservation{}, err
	}
	if recovery {
		if err := os.WriteFile(filepath.Join(dir, "recovery"), nil, 0600); err != nil {
			return reservation{}, err
		}
	}
	success = true
	return stage, nil
}

func (r reservation) close() {
	if r.file == nil {
		_ = detachGenerationForDeletion(r.dir)
		return
	}
	defer r.file.Close()
	held, holdErr := r.file.Stat()
	current, pathErr := os.Stat(filepath.Join(r.dir, "staging.lock"))
	if holdErr == nil && pathErr == nil && os.SameFile(held, current) {
		_ = detachGenerationForDeletion(r.dir)
	}
}

type stagingLocation struct {
	dir    string
	engine string
}

type storeUsage struct {
	count    int
	total    uint64
	largest  uint64
	recovery *stagingLocation
}

const storeGenerationLimit = 2

func (u storeUsage) fits(size int64) bool {
	if size <= 0 || u.count >= storeGenerationLimit {
		return false
	}
	proposed := uint64(size)
	return u.total+proposed <= 2*max(u.largest, proposed)
}

func (u *storeUsage) add(raw int64) {
	size := uint64(raw)
	u.count++
	u.largest = max(u.largest, size)
	if math.MaxUint64-u.total < size {
		u.total = math.MaxUint64
	} else {
		u.total += size
	}
}

func inspectUsage(root, repo string) (storeUsage, error) {
	engines, err := storeEngines(root)
	if err != nil {
		return storeUsage{}, err
	}
	var result storeUsage
	for _, engine := range engines {
		repoDir, err := storeRepoDir(filepath.Join(root, engine), repo)
		if err != nil {
			return storeUsage{}, err
		}
		if repoDir == "" {
			continue
		}
		bases, err := generationDirs(filepath.Join(repoDir, "bases"))
		if err != nil {
			return storeUsage{}, err
		}
		for _, id := range bases {
			if !ValidGeneration(id) {
				continue
			}
			dir := filepath.Join(repoDir, "bases", id)
			lease, err := storeRegularFile(filepath.Join(dir, "lease"))
			if err != nil {
				return storeUsage{}, err
			}
			if lease == nil {
				continue
			}
			info, err := storeRegularFile(filepath.Join(dir, "codegraph.db"))
			if err != nil {
				return storeUsage{}, err
			}
			if info == nil {
				continue
			}
			result.add(info.Size())
		}
		stages, err := generationDirs(filepath.Join(repoDir, "staging"))
		if err != nil {
			return storeUsage{}, err
		}
		for _, id := range stages {
			if !ValidGeneration(id) {
				continue
			}
			dir := filepath.Join(repoDir, "staging", id)
			lock, err := storeRegularFile(filepath.Join(dir, "staging.lock"))
			if err != nil {
				return storeUsage{}, err
			}
			if lock == nil {
				continue
			}
			rawSizePath := filepath.Join(dir, "raw-size")
			rawSize, err := storeRegularFile(rawSizePath)
			if err != nil {
				return storeUsage{}, err
			}
			if rawSize == nil {
				continue
			}
			raw, err := os.ReadFile(rawSizePath)
			if err != nil {
				return storeUsage{}, err
			}
			size, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
			if err != nil || size <= 0 {
				return storeUsage{}, fmt.Errorf("invalid raw size for staging generation %s", id)
			}
			result.add(size)
			recovery, err := storeRegularFile(filepath.Join(dir, "recovery"))
			if err != nil {
				return storeUsage{}, err
			}
			if recovery != nil {
				result.recovery = &stagingLocation{dir: dir, engine: engine}
			}
		}
	}
	return result, nil
}

func storeRegularFile(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrObjectIntegrity, path)
	}
	return info, nil
}

func hasFreeSpace(path string, rawSize int64) (bool, error) {
	var stats unix.Statfs_t
	if err := unix.Statfs(path, &stats); err != nil {
		return false, err
	}
	return fitsFreeSpace(uint64(stats.Bavail)*uint64(stats.Bsize), rawSize), nil
}

func fitsFreeSpace(free uint64, rawSize int64) bool {
	return rawSize > 0 && free >= freeReserve && free-freeReserve >= uint64(rawSize)
}

type prepareRepoLock struct {
	file *os.File
}

func (l *prepareRepoLock) acquire(ctx context.Context, root, repo string) error {
	var err error
	l.file, err = lockRepo(ctx, root, repo)
	return err
}

func (l *prepareRepoLock) release() {
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

func (c Consumer) tryRemoteLocked(ctx context.Context, checkout, repo string, repositoryID int64, engine, regionalBucket string, best, local candidate, lock *prepareRepoLock) (Prepared, bool, error) {
	repoDir := filepath.Join(c.Root, engine, repo)
	usage, err := inspectUsage(c.Root, repo)
	if err != nil {
		return Prepared{}, false, err
	}
	stageName := filepath.Join(repoDir, "staging", best.id)
	staged, err := storeDirectory(stageName)
	if err != nil {
		return Prepared{}, false, err
	}
	if staged {
		stage := stagingLocation{dir: stageName, engine: engine}
		result, err := c.waitForStage(ctx, checkout, repo, repositoryID, engine, regionalBucket, stage, lock)
		recovery := usage.recovery != nil && usage.recovery.dir == stageName
		return result, !recovery && errors.Is(err, ErrBaseMissing), err
	}
	if usage.recovery != nil {
		if local.id != "" {
			result, err := c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, local)
			return result, false, err
		}
		result, err := c.waitForStage(ctx, checkout, repo, repositoryID, engine, regionalBucket, *usage.recovery, lock)
		return result, err == nil && usage.recovery.engine != engine, err
	}
	recovery := !usage.fits(best.entry.Raw.Size)
	if recovery && local.id != "" {
		result, err := c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, local)
		return result, false, err
	}
	room, err := hasFreeSpace(c.Root, best.entry.Raw.Size)
	if err != nil {
		return Prepared{}, false, err
	}
	if !room {
		if local.id == "" {
			return Prepared{}, false, fmt.Errorf("%w: need %d raw bytes plus 4 GiB", ErrDiskLow, best.entry.Raw.Size)
		}
		result, err := c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, local)
		return result, false, err
	}
	if recovery && usage.count > storeGenerationLimit {
		return Prepared{}, false, fmt.Errorf("%w: %s already holds a recovery generation above the store limit", ErrBaseMissing, repo)
	}
	var stage reservation
	err = c.ensureRepositoryDirectory(ctx, engine, repo)
	if err == nil {
		stage, err = reserve(repoDir, best.entry, recovery)
	}
	if err != nil {
		if errors.Is(err, unix.ENOSPC) && !errors.Is(err, errRepositoryParentSync) {
			if local.id == "" {
				return Prepared{}, false, fmt.Errorf("%w: %v", ErrDiskLow, err)
			}
			result, err := c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, local)
			return result, false, err
		}
		return Prepared{}, false, err
	}
	lock.release()
	count, err := c.Objects.Download(ctx, best.bucket, repo, repositoryID, engine, best.entry, stage.dir)
	if lockErr := lock.acquire(ctx, c.Root, repo); lockErr != nil {
		// Leave the reservation for the collector if this process cannot take fetch.lock.
		_ = stage.file.Close()
		return Prepared{}, false, lockErr
	}
	defer stage.close()
	if errors.Is(err, unix.ENOSPC) {
		if local.id != "" {
			_, localErr := localManifest(filepath.Join(repoDir, "bases", local.id), repo, repositoryID, engine, local.id)
			if localErr == nil {
				result, err := c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, local)
				return result, false, err
			}
			if !errors.Is(localErr, ErrBaseMissing) {
				return Prepared{}, false, fmt.Errorf("verify local fallback after failed download (%v): %w", err, localErr)
			}
		}
		return Prepared{}, false, fmt.Errorf("%w: %v", ErrDiskLow, err)
	}
	if err != nil {
		return Prepared{}, !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded), err
	}
	index, complete, _, err := c.readConsumerIndex(ctx, best.bucket, repo, repositoryID, engine, best.id)
	if err != nil && ctx.Err() != nil {
		return Prepared{}, false, ctx.Err()
	}
	if err == nil || errors.Is(err, ErrIndexPartial) {
		if markErr := c.markFromIndex(ctx, best.bucket, repo, repositoryID, engine, index); markErr != nil {
			return Prepared{}, false, markErr
		}
	}
	if err != nil {
		return Prepared{}, true, fmt.Errorf("recheck withdrawal for %s from %s: %w", best.id, best.bucket, initializedIndexError(err))
	}
	withdrawn, err := withdrawalStatus(repoDir, best.id, repositoryID)
	if err != nil {
		return Prepared{}, false, err
	}
	if indexWithdraws(index, best.id) || withdrawn {
		return Prepared{}, true, fmt.Errorf("%s: %w", best.id, errWithdrawnDuringDownload)
	}
	if !complete {
		return Prepared{}, true, fmt.Errorf("%w: incomplete final index for generation %s in %s", ErrObjectIntegrity, best.id, best.bucket)
	}
	if err := confirmDownloadedEntry(index, best.entry, best.bucket); err != nil {
		return Prepared{}, true, err
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, false, err
	}
	if err := c.register(checkout, repo, engine, best.id); err != nil {
		return Prepared{}, false, err
	}
	if err := install(repoDir, best.entry, stage.dir); err != nil {
		return Prepared{}, false, err
	}
	if err := c.advanceNewest(repo, repositoryID, engine, regionalBucket, best); err != nil {
		return Prepared{}, false, err
	}
	return Prepared{Generation: best.id, Store: filepath.Join(c.Root, engine), DownloadedBytes: count}, false, nil
}

func (c Consumer) waitForStage(ctx context.Context, checkout, repo string, repositoryID int64, engine, regionalBucket string, stage stagingLocation, lock *prepareRepoLock) (Prepared, error) {
	file, err := os.OpenFile(filepath.Join(stage.dir, "staging.lock"), os.O_RDWR, 0)
	if err != nil {
		return Prepared{}, err
	}
	lock.release()
	waitErr := awaitLock(ctx, file)
	_ = file.Close()
	if waitErr != nil {
		return Prepared{}, waitErr
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if stage.engine != engine {
		return Prepared{}, nil
	}
	if err := lock.acquire(ctx, c.Root, repo); err != nil {
		return Prepared{}, err
	}
	id := filepath.Base(stage.dir)
	base := filepath.Join(c.Root, stage.engine, repo, "bases", id)
	manifest, err := localManifest(base, repo, repositoryID, engine, id)
	if err != nil {
		return Prepared{}, fmt.Errorf("reservation %s did not install a usable base: %w", id, err)
	}
	entry, err := readJSONFile[Entry](filepath.Join(base, "selection.json"))
	if err != nil {
		return Prepared{}, err
	}
	if err := matchManifest(manifest, repo, engine, entry); err != nil {
		return Prepared{}, fmt.Errorf("%w: reservation %s installed a mismatched selection receipt: %v", ErrObjectIntegrity, id, err)
	}
	if _, err := installedSourceBucket(base); err != nil {
		return Prepared{}, fmt.Errorf("%w: reservation %s installed an unreadable supplier receipt: %w", ErrObjectIntegrity, id, err)
	}
	return c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, candidate{id: id, entry: entry, local: true})
}

func baseReadLease(ctx context.Context, base string) (_ *os.File, err error) {
	path := filepath.Join(base, "lease")
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: lease for %s is gone", ErrBaseMissing, filepath.Base(base))
		}
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() {
		if err != nil {
			err = errors.Join(err, file.Close())
		}
	}()
	if err := awaitLockMode(ctx, file, unix.LOCK_SH); err != nil {
		return nil, err
	}
	before, err := file.Stat()
	if err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: lease for %s is gone", ErrBaseMissing, filepath.Base(base))
	}
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || !after.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: lease %s is not a regular file", ErrObjectIntegrity, path)
	}
	if !os.SameFile(before, after) {
		return nil, fmt.Errorf("%w: lease for %s changed during selection", ErrBaseMissing, filepath.Base(base))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return file, nil
}

func syncInstalledBase(base string) error {
	bases := filepath.Dir(base)
	repoDir := filepath.Dir(bases)
	return errors.Join(syncDirectory(base), syncDirectory(bases), syncDirectory(repoDir),
		syncDirectoryIfPresent(filepath.Join(repoDir, "staging")))
}

func install(repoDir string, entry Entry, staging string) error {
	bases := filepath.Join(repoDir, "bases")
	if err := os.MkdirAll(bases, 0700); err != nil {
		return err
	}
	base := filepath.Join(bases, entry.Generation)
	reachInstallBoundary(staging, base, false)
	if err := os.Rename(staging, base); err != nil {
		return err
	}
	reachInstallBoundary(staging, base, true)
	if err := errors.Join(syncDirectory(repoDir), syncDirectory(bases), syncDirectory(filepath.Dir(staging))); err != nil {
		return fmt.Errorf("%w %s: %w", errInstalledBaseSync, entry.Generation, err)
	}
	return nil
}

// Fetch installs a named generation from test buckets without changing the newest pointer.
// Callers validate the test bucket targets before invoking it.
func (c Consumer) Fetch(ctx context.Context, repo, engine, generation string) (Prepared, error) {
	if !ValidRepo(repo) || !ValidEngineHash(engine) || !ValidGeneration(generation) {
		return Prepared{}, errors.New("fetch requires a normalized repo, 64-hex engine and UUID generation")
	}
	c = c.withPartialReads()
	order, _ := c.bucketOrder(ctx)
	sources, err := c.readSources(ctx, order)
	if err != nil {
		return Prepared{}, err
	}
	source, listed := sourceByRepo(sources, repo)
	if !listed {
		return Prepared{}, fmt.Errorf("%w: %s", ErrUnlisted, repo)
	}
	lock, err := c.engineReadLock(ctx, engine)
	if err != nil {
		return Prepared{}, err
	}
	defer lock.Close()
	if _, err := marksBaseDir(filepath.Join(c.Root, engine), repo); err != nil {
		return Prepared{}, err
	}
	var failures []error
	var incomplete []error
	var candidates []candidate
	indexReads := make(map[string]error, len(order))
	for _, bucket := range order {
		index, complete, _, err := c.readConsumerIndex(ctx, bucket, repo, source.RepositoryID, engine, "")
		indexReads[bucket] = err
		if err != nil {
			switch {
			case ctx.Err() != nil:
				return Prepared{}, ctx.Err()
			case errors.Is(err, ErrObjectIntegrity):
				incomplete = append(incomplete, err)
			case !errors.Is(err, storage.ErrObjectNotExist):
				failures = append(failures, err)
			}
			if errors.Is(err, ErrIndexPartial) && indexWithdraws(index, generation) {
				if markErr := c.recordFetchWithdrawal(ctx, bucket, repo, source.RepositoryID, engine, generation); markErr != nil {
					return Prepared{}, errors.Join(err, markErr)
				}
			}
			continue
		}
		if indexWithdraws(index, generation) {
			withdrawnErr := fmt.Errorf("%w: generation %s is withdrawn in %s", ErrBaseMissing, generation, bucket)
			return Prepared{}, errors.Join(withdrawnErr, c.recordFetchWithdrawal(ctx, bucket, repo, source.RepositoryID, engine, generation))
		}
		if !complete {
			incomplete = append(incomplete, fmt.Errorf("%w: incomplete index for %s in %s", ErrObjectIntegrity, repo, bucket))
			continue
		}
		for _, entry := range index.Entries {
			if entry.Generation != generation {
				continue
			}
			candidates = append(candidates, candidate{id: generation, bucket: bucket, entry: entry})
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if len(incomplete) != 0 {
		return Prepared{}, fmt.Errorf("fetch generation %s: %w", generation, errors.Join(incomplete...))
	}
	for _, item := range candidates {
		result, err := c.fetchEntry(ctx, item.bucket, repo, source.RepositoryID, engine, item.entry, indexReads)
		if err == nil {
			return result, nil
		}
		if ctx.Err() != nil {
			return Prepared{}, ctx.Err()
		}
		if errors.Is(err, errNamedWithdrawal) || errors.Is(err, ErrObjectIntegrity) ||
			errors.Is(err, errRepositoryNamespace) || errors.Is(err, errInstalledBaseSync) {
			return Prepared{}, err
		}
		failures = append(failures, err)
	}
	if err := errors.Join(failures...); err != nil {
		return Prepared{}, fmt.Errorf("fetch generation %s: %w", generation, err)
	}
	return Prepared{}, fmt.Errorf("%w: fetch generation %s", ErrBaseMissing, generation)
}

func repositoryWithdrawalPath(repoDir, generation string, repositoryID int64) string {
	return filepath.Join(repoDir, "withdrawn", "by-repository", strconv.FormatInt(repositoryID, 10), generation)
}

func (c Consumer) recordFetchWithdrawal(ctx context.Context, bucket, repo string, repositoryID int64, engine, generation string) error {
	lock, err := lockRepo(ctx, c.Root, repo)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := c.ensureRepositoryDirectory(ctx, engine, repo); err != nil {
		return err
	}
	return c.markWithdrawal(bucket, repo, repositoryID, engine, generation)
}

func (c Consumer) fetchEntry(ctx context.Context, bucket, repo string, repositoryID int64, engine string, entry Entry, indexReads map[string]error) (Prepared, error) {
	store := filepath.Join(c.Root, engine)
	repoDir := filepath.Join(store, repo)
	lock, err := lockRepo(ctx, c.Root, repo)
	if err != nil {
		return Prepared{}, err
	}
	defer lock.Close()
	if _, err := marksBaseDir(store, repo); err != nil {
		return Prepared{}, err
	}
	withdrawn, err := withdrawalStatus(repoDir, entry.Generation, repositoryID)
	if err != nil {
		return Prepared{}, err
	}
	if withdrawn {
		return Prepared{}, fmt.Errorf("%w: generation %s is withdrawn", ErrBaseMissing, entry.Generation)
	}
	base := filepath.Join(repoDir, "bases", entry.Generation)
	if info, err := os.Lstat(base); err == nil {
		if !info.IsDir() {
			return Prepared{}, fmt.Errorf("%w: installed base %s is not a directory", ErrObjectIntegrity, entry.Generation)
		}
		lease, err := baseReadLease(ctx, base)
		if err != nil {
			return Prepared{}, err
		}
		defer lease.Close()
		if err := verifyFetchedBase(ctx, base, repo, repositoryID, engine, entry); err != nil {
			return Prepared{}, err
		}
		if err := c.verifyInstalledSupplier(ctx, base, repo, repositoryID, engine, entry.Generation, indexReads); err != nil {
			return Prepared{}, err
		}
		if err := syncInstalledBase(base); err != nil {
			return Prepared{}, fmt.Errorf("%w %s: %w", errInstalledBaseSync, entry.Generation, err)
		}
		if err := ctx.Err(); err != nil {
			return Prepared{}, err
		}
		return Prepared{Generation: entry.Generation, Store: store}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Prepared{}, err
	}
	if err := c.ensureRepositoryDirectory(ctx, engine, repo); err != nil {
		return Prepared{}, err
	}
	stage, err := newStaging(repoDir, entry.Generation)
	if err != nil {
		return Prepared{}, err
	}
	defer stage.close()
	if err := writeSelection(stage.dir, entry); err != nil {
		return Prepared{}, err
	}
	count, err := c.Objects.Download(ctx, bucket, repo, repositoryID, engine, entry, stage.dir)
	if err != nil {
		return Prepared{}, err
	}
	index, complete, _, err := c.readConsumerIndex(ctx, bucket, repo, repositoryID, engine, "")
	if err != nil {
		recheckErr := fmt.Errorf("recheck generation %s in %s: %w", entry.Generation, bucket, err)
		if errors.Is(err, ErrIndexPartial) && indexWithdraws(index, entry.Generation) {
			return Prepared{}, errors.Join(recheckErr, c.markWithdrawal(bucket, repo, repositoryID, engine, entry.Generation))
		}
		return Prepared{}, recheckErr
	}
	if indexWithdraws(index, entry.Generation) {
		err := c.markWithdrawal(bucket, repo, repositoryID, engine, entry.Generation)
		return Prepared{}, errors.Join(fmt.Errorf("%w: %w: generation %s was withdrawn during download from %s", ErrBaseMissing, errNamedWithdrawal, entry.Generation, bucket), err)
	}
	if !complete {
		return Prepared{}, fmt.Errorf("%w: incomplete index for %s in %s after download", ErrObjectIntegrity, repo, bucket)
	}
	if err := confirmDownloadedEntry(index, entry, bucket); err != nil {
		return Prepared{}, err
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if err := install(repoDir, entry, stage.dir); err != nil {
		return Prepared{}, err
	}
	return Prepared{Generation: entry.Generation, Store: store, DownloadedBytes: count}, nil
}

func (c Consumer) verifyInstalledSupplier(ctx context.Context, base, repo string, repositoryID int64, engine, generation string, indexReads map[string]error) error {
	path := filepath.Join(base, "source-bucket")
	supplier, err := readSourceBucket(path)
	if err != nil {
		return fmt.Errorf("%w: read %s: %w", ErrObjectIntegrity, path, err)
	}
	if supplierErr, checked := indexReads[supplier]; checked {
		if supplierErr != nil {
			return fmt.Errorf("check installed supplier %s for generation %s: %w", supplier, generation, initializedIndexError(supplierErr))
		}
		return nil
	}
	index, complete, _, err := c.readConsumerIndex(ctx, supplier, repo, repositoryID, engine, generation)
	if err != nil {
		recheckErr := fmt.Errorf("recheck installed supplier %s for generation %s: %w", supplier, generation, initializedIndexError(err))
		if errors.Is(err, ErrIndexPartial) && indexWithdraws(index, generation) {
			return errors.Join(recheckErr, c.markWithdrawal(supplier, repo, repositoryID, engine, generation))
		}
		return recheckErr
	}
	if indexWithdraws(index, generation) {
		err := c.markWithdrawal(supplier, repo, repositoryID, engine, generation)
		return errors.Join(fmt.Errorf("%w: %w: generation %s is withdrawn in installed supplier %s", ErrBaseMissing, errNamedWithdrawal, generation, supplier), err)
	}
	if !complete {
		return fmt.Errorf("%w: incomplete index for generation %s in installed supplier %s", ErrObjectIntegrity, generation, supplier)
	}
	return nil
}

func confirmDownloadedEntry(index Index, downloaded Entry, bucket string) error {
	for _, entry := range index.Entries {
		if entry.Generation == downloaded.Generation &&
			entry.Manifest == downloaded.Manifest && entry.Database == downloaded.Database && entry.Raw == downloaded.Raw {
			return nil
		}
	}
	return fmt.Errorf("%w: generation %s no longer has the downloaded object references in %s", ErrObjectIntegrity, downloaded.Generation, bucket)
}
