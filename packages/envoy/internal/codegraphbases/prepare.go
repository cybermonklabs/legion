package codegraphbases

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"golang.org/x/sys/unix"
	"google.golang.org/api/googleapi"
)

var (
	// ErrBaseMissing means a listed checkout could not get a compatible base.
	ErrBaseMissing = errors.New("base-missing")
	// ErrDiskLow means the store cannot download a base and holds none usable.
	ErrDiskLow = errors.New("disk-low")
	// ErrUnlisted means the checkout has no entry in the current source list.
	ErrUnlisted                 = errors.New("unlisted")
	errWithdrawnDuringDownload  = errors.New("generation withdrawn during download")
	errUnboundInstalledManifest = errors.New("installed manifest has no repository ID")
)

const (
	reusePaths  = 200
	movePaths   = 2000
	freeReserve = 4 << 30
)

// Prepared is the single-line result of a successful prepare.
type Prepared struct {
	Generation      string  `json:"generation"`
	Store           string  `json:"store"`
	DownloadedBytes int64   `json:"downloadedBytes"`
	Seconds         float64 `json:"seconds"`
}

type candidate struct {
	id         string
	bucket     string
	entry      Entry
	local      bool
	ancestor   bool
	bucketRank int
	difference int
}

func compareCandidate(left, right candidate) int {
	if left.ancestor != right.ancestor {
		if left.ancestor {
			return -1
		}
		return 1
	}
	freshness := right.entry.PublishedAt.Compare(left.entry.PublishedAt)
	if left.ancestor && freshness != 0 {
		return freshness
	}
	if !left.ancestor && left.difference != right.difference {
		return left.difference - right.difference
	}
	if left.local != right.local {
		if left.local {
			return -1
		}
		return 1
	}
	if freshness != 0 {
		return freshness
	}
	if region := cmp.Compare(left.bucketRank, right.bucketRank); region != 0 {
		return region
	}
	return strings.Compare(left.id, right.id)
}

func chooseBase(candidates []candidate) candidate {
	if len(candidates) == 0 {
		return candidate{}
	}
	best := candidates[0]
	local := candidate{}
	for _, item := range candidates {
		if compareCandidate(item, best) < 0 {
			best = item
		}
		if item.local && (local.id == "" || compareCandidate(item, local) < 0) {
			local = item
		}
	}
	if best.local || local.id == "" {
		return best
	}
	if best.ancestor && local.ancestor {
		reusable := candidate{}
		for _, item := range candidates {
			if item.local && item.ancestor && item.difference <= best.difference+reusePaths &&
				(reusable.id == "" || compareCandidate(item, reusable) < 0) {
				reusable = item
			}
		}
		if reusable.id != "" {
			return reusable
		}
	}
	if local.difference-best.difference < movePaths {
		return local
	}
	return best
}

func exitCode(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

func checkoutBlobs(ctx context.Context, checkout string) (map[string]string, error) {
	body, err := gitCommand(ctx, checkout, "ls-files", "--stage", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("read checkout blob ids: %w", err)
	}
	blobs := make(map[string]string)
	for row := range bytes.SplitSeq(body, []byte{0}) {
		if len(row) == 0 {
			continue
		}
		prefix, path, ok := bytes.Cut(row, []byte{'\t'})
		fields := strings.Fields(string(prefix))
		if !ok || len(fields) != 3 {
			return nil, errors.New("invalid git ls-files record")
		}
		if fields[2] == "0" {
			blobs[string(path)] = fields[1]
		}
	}
	return blobs, nil
}

func blobDifferences(blobs map[string]string, manifest Manifest) int {
	remaining := len(blobs)
	changed := 0
	for _, file := range manifest.Files {
		blob, exists := blobs[file.Path]
		if exists {
			remaining--
		}
		if !exists || file.Blob == nil || *file.Blob != blob {
			changed++
		}
	}
	return remaining + changed
}

type estimates struct {
	checkout string
	blobs    map[string]string
	byCommit map[string]candidate
}

func (e *estimates) measure(ctx context.Context, entry Entry, manifest func() (Manifest, error)) (candidate, error) {
	if estimate, found := e.byCommit[entry.Commit]; found {
		return estimate, nil
	}
	if !validCommit(entry.Commit) {
		return candidate{}, fmt.Errorf("invalid base commit for generation %s", entry.Generation)
	}
	var measured candidate
	present, err := checkoutHasCommit(ctx, e.checkout, entry.Commit)
	if err != nil {
		return candidate{}, err
	}
	if present {
		body, err := gitCommand(ctx, e.checkout, "diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", entry.Commit, "--").Output()
		if err != nil {
			return candidate{}, fmt.Errorf("estimate checkout differences: %w", err)
		}
		measured.difference = bytes.Count(body, []byte{0})
		err = gitCommand(ctx, e.checkout, "merge-base", "--is-ancestor", entry.Commit, "HEAD").Run()
		if err != nil && !exitCode(err, 1) {
			return candidate{}, fmt.Errorf("test base ancestry: %w", err)
		}
		measured.ancestor = err == nil
	} else {
		description, err := manifest()
		if err != nil {
			return candidate{}, err
		}
		if e.blobs == nil {
			e.blobs, err = checkoutBlobs(ctx, e.checkout)
			if err != nil {
				return candidate{}, err
			}
		}
		if len(e.blobs) == 0 && len(description.Files) == 0 {
			return candidate{}, errors.New("UNKNOWN: checkout index and manifest files both enumerate zero entries")
		}
		measured.difference = blobDifferences(e.blobs, description)
	}
	e.byCommit[entry.Commit] = measured
	return measured, nil
}

func checkoutHasCommit(ctx context.Context, checkout, commit string) (bool, error) {
	spec := commit + "^{commit}"
	cmd := gitCommand(ctx, checkout, "cat-file", "--batch-check=%(objecttype)")
	cmd.Stdin = strings.NewReader(spec + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, ctxErr
	}
	if err != nil {
		return false, fmt.Errorf("look up base commit %s: %w: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	if stderr.Len() != 0 {
		return false, fmt.Errorf("look up base commit %s: %s", commit, strings.TrimSpace(stderr.String()))
	}
	switch string(output) {
	case "commit\n":
		return true, nil
	case spec + " missing\n":
		return false, nil
	default:
		return false, fmt.Errorf("look up base commit %s: unexpected Git response %q", commit, output)
	}
}

func validCommit(commit string) bool {
	return (len(commit) == 40 || len(commit) == 64) && strings.IndexFunc(commit, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) < 0
}

func localManifest(dir, repo string, repositoryID int64, engine, generation string) (Manifest, error) {
	withdrawn, err := withdrawalStatus(filepath.Dir(filepath.Dir(dir)), generation, repositoryID)
	if err != nil {
		return Manifest{}, err
	}
	if withdrawn {
		return Manifest{}, fmt.Errorf("%w: base %s is withdrawn", ErrBaseMissing, generation)
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, fmt.Errorf("%w: %s", ErrBaseMissing, dir)
	}
	if err != nil {
		return Manifest{}, err
	}
	if !info.IsDir() {
		return Manifest{}, fmt.Errorf("%s is not a directory", dir)
	}
	manifest, err := installedManifest(dir, repo, engine, generation)
	if err != nil {
		return manifest, err
	}
	if manifest.RepositoryID != repositoryID {
		return Manifest{}, fmt.Errorf("%w: base %s has repository ID %d, expected %d", ErrBaseMissing, generation, manifest.RepositoryID, repositoryID)
	}
	return manifest, nil
}

func withdrawalStatus(repoDir, generation string, repositoryID int64) (bool, error) {
	info, err := storeRegularFile(repositoryWithdrawalPath(repoDir, generation, repositoryID))
	if err != nil || info != nil {
		return info != nil, err
	}
	for _, path := range []string{
		filepath.Join(repoDir, "withdrawn", generation),
		filepath.Join(repoDir, "bases", generation, "withdrawn"),
	} {
		_, err := os.Lstat(path)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func installedManifest(dir, repo, engine, generation string) (Manifest, error) {
	for _, filename := range []string{"codegraph.db", "lease"} {
		info, err := os.Lstat(filepath.Join(dir, filename))
		if err != nil {
			return Manifest{}, err
		}
		if !info.Mode().IsRegular() || (filename == "codegraph.db" && info.Mode().Perm() != 0400) {
			return Manifest{}, fmt.Errorf("base %s has an invalid %s", generation, filename)
		}
	}
	return installedManifestIdentity(dir, repo, engine, generation)
}

func installedManifestIdentity(dir, repo, engine, generation string) (Manifest, error) {
	path := filepath.Join(dir, "manifest.json")
	info, err := storeRegularFile(path)
	if err != nil {
		return Manifest{}, err
	}
	if info == nil {
		return Manifest{}, fmt.Errorf("missing installed manifest %s: %w", path, fs.ErrNotExist)
	}
	manifest, err := readJSONFile[Manifest](path)
	if err != nil {
		return Manifest{}, fmt.Errorf("read %s: %w", path, err)
	}
	hash, err := ManifestEngineHash(manifest.Engine)
	if err != nil {
		return Manifest{}, fmt.Errorf("read engine in %s: %w", path, err)
	}
	if manifest.Repo != repo || manifest.Generation != generation || hash != engine ||
		!validCommit(manifest.Commit) || !validCommit(manifest.Tree) {
		return Manifest{}, fmt.Errorf("%s: invalid identity for %s with engine %s", path, repo, engine)
	}
	if manifest.RepositoryID == 0 {
		return manifest, fmt.Errorf("%s: %w", path, errUnboundInstalledManifest)
	}
	if !validRepositoryID(manifest.RepositoryID) {
		return Manifest{}, fmt.Errorf("%s: invalid repository ID", path)
	}
	return manifest, nil
}

type directoryListing struct {
	names   []string
	skipped []os.DirEntry
}

func listDirs(dir string) (listing directoryListing, err error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return listing, err
	}
	if !info.IsDir() {
		return listing, fmt.Errorf("%w: %s is not a directory", ErrObjectIntegrity, dir)
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return listing, fmt.Errorf("%w: directory %s disappeared before enumeration", ErrObjectIntegrity, dir)
	}
	if err != nil {
		return listing, &fs.PathError{Op: "open directory", Path: dir, Err: err}
	}
	file := os.NewFile(uintptr(fd), dir)
	defer func() { err = errors.Join(err, file.Close()) }()
	entries, err := file.ReadDir(-1)
	if errors.Is(err, fs.ErrNotExist) {
		return listing, fmt.Errorf("%w: directory %s disappeared during enumeration", ErrObjectIntegrity, dir)
	}
	if err != nil {
		return listing, fmt.Errorf("enumerate directory %s: %w", dir, err)
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, dir, fd, unix.S_IFDIR); err != nil {
		return listing, fmt.Errorf("%w: directory %s could not be rechecked after enumeration: %v", ErrObjectIntegrity, dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			listing.names = append(listing.names, entry.Name())
		} else {
			listing.skipped = append(listing.skipped, entry)
		}
	}
	slices.Sort(listing.names)
	slices.SortFunc(listing.skipped, func(a, b os.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	return listing, nil
}

func rejectOpaqueDirectories(dir string, skipped []os.DirEntry, expected func(string) bool) error {
	for _, entry := range skipped {
		if expected(entry.Name()) {
			return fmt.Errorf("%w: %s is not a directory", ErrObjectIntegrity, filepath.Join(dir, entry.Name()))
		}
	}
	return nil
}

func isGenerationDirectoryName(name string) bool {
	return ValidGeneration(strings.TrimPrefix(name, deletingGenerationPrefix))
}

func generationDirs(dir string) ([]string, error) {
	listing, err := listDirs(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := rejectOpaqueDirectories(dir, listing.skipped, isGenerationDirectoryName); err != nil {
		return nil, err
	}
	return listing.names, nil
}

func (c Consumer) localCandidates(ctx context.Context, repo string, repositoryID int64, engine, regionalBucket string, guess *estimates) ([]candidate, error) {
	dir := filepath.Join(c.Root, engine, repo, "bases")
	generations, err := generationDirs(dir)
	if err != nil {
		return nil, err
	}
	var result []candidate
	for _, generation := range generations {
		if !ValidGeneration(generation) {
			continue
		}
		base := filepath.Join(dir, generation)
		manifest, err := localManifest(base, repo, repositoryID, engine, generation)
		if errors.Is(err, ErrBaseMissing) || errors.Is(err, errUnboundInstalledManifest) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entry, err := installedSelection(base, engine, manifest)
		if err != nil {
			return nil, err
		}
		measured, err := guess.measure(ctx, entry, func() (Manifest, error) { return manifest, nil })
		if err != nil {
			return nil, err
		}
		bucket, err := installedSourceBucket(base)
		if err != nil {
			return nil, err
		}
		measured.id, measured.bucketRank, measured.entry, measured.local = generation, bucketPriority(bucket, regionalBucket), entry, true
		result = append(result, measured)
	}
	return result, nil
}

func installedSelection(base, engine string, manifest Manifest) (Entry, error) {
	path := filepath.Join(base, "selection.json")
	info, err := storeRegularFile(path)
	if err != nil {
		return Entry{}, err
	}
	if info == nil {
		return Entry{RepositoryID: manifest.RepositoryID, Generation: manifest.Generation, Commit: manifest.Commit}, nil
	}
	entry, err := readJSONFile[Entry](path)
	if err != nil {
		return Entry{}, fmt.Errorf("read %s: %w", path, err)
	}
	if err := matchManifest(manifest, manifest.Repo, engine, entry); err != nil {
		return Entry{}, fmt.Errorf("validate %s: %w", path, err)
	}
	return entry, nil
}

func installedSourceBucket(base string) (string, error) {
	path := filepath.Join(base, "source-bucket")
	bucket, err := readSourceBucket(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return bucket, nil
}

func bucketPriority(bucket, regionalBucket string) int {
	if regionalBucket != "" && bucket == regionalBucket {
		return 0
	}
	return 1
}

func (c Consumer) remoteCandidates(ctx context.Context, bucket, repo string, repositoryID int64, engine string, bucketRank int, index Index, withdrawn map[string]bool, guess *estimates) ([]candidate, error) {
	var result []candidate
	var failures []error
	repoDir := filepath.Join(c.Root, engine, repo)
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if !ValidGeneration(entry.Generation) || withdrawn[entry.Generation] {
			continue
		}
		marked, err := withdrawalStatus(repoDir, entry.Generation, repositoryID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if marked {
			continue
		}
		measured, err := guess.measure(ctx, entry, func() (Manifest, error) {
			return c.Objects.ReadManifest(ctx, bucket, repo, repositoryID, engine, entry)
		})
		if err != nil {
			failure := OneLine(fmt.Errorf("estimate base %s from %s: %w", entry.Generation, bucket, err))
			c.log("%v", failure)
			if !errors.Is(err, storage.ErrObjectNotExist) {
				failures = append(failures, failure)
			}
			continue
		}
		measured.id, measured.bucket, measured.entry, measured.bucketRank = entry.Generation, bucket, entry, bucketRank
		result = append(result, measured)
	}
	return result, errors.Join(failures...)
}

// Prepare selects a verified base and registers the checkout before returning.
func (c Consumer) Prepare(ctx context.Context, checkout string) (result Prepared, err error) {
	started := time.Now()
	identity, err := c.Engine(ctx)
	if err != nil {
		return Prepared{}, err
	}
	checkout, checkoutErr := checkoutRoot(ctx, checkout)
	var origins [2]string
	if checkoutErr == nil {
		origins, checkoutErr = checkoutOrigins(ctx, checkout)
		if errors.Is(checkoutErr, ErrUnlisted) {
			return Prepared{}, checkoutErr
		}
	}
	defer func() {
		if gcErr := c.GC(ctx, identity.Hash); gcErr != nil {
			c.log("gc after prepare: %v", gcErr)
		}
		result.Seconds = time.Since(started).Seconds()
	}()
	lock, err := c.engineReadLock(ctx, identity.Hash)
	if err != nil {
		return Prepared{}, err
	}
	defer lock.Close()
	order, preferred := c.bucketOrder(ctx)
	sources, err := c.refreshSources(ctx, identity.Hash, order)
	if err != nil {
		if errors.Is(err, errSourceConflict) {
			return Prepared{}, err
		}
		c.log("refresh sources: %v", err)
		return Prepared{}, fmt.Errorf("no readable source list: %w", err)
	}
	if checkoutErr != nil {
		return Prepared{}, checkoutErr
	}
	source, err := checkoutSource(origins, sources)
	if err != nil {
		return Prepared{}, err
	}
	return c.prepareRepo(ctx, checkout, source.Repo, source.RepositoryID, identity.Hash, order, preferred)
}

func (c Consumer) updateDiskLowMarker(ctx context.Context, checkout, repo, engine string, err error) error {
	diskLow := errors.Is(err, ErrDiskLow)
	if err != nil && !diskLow && !errors.Is(err, ErrBaseMissing) {
		return err
	}

	markerPath := filepath.Join(repo, "disk-low")
	marker := filepath.Join(c.Root, engine, markerPath, checkoutHash(checkout))
	if diskLow {
		if markErr := c.ensureRepositoryDirectory(ctx, engine, markerPath); markErr != nil {
			return errors.Join(err, markErr)
		}
		if markErr := atomicWriteInDirectory(marker, nil, 0600); markErr != nil {
			return errors.Join(err, fmt.Errorf("write disk-low marker: %w", markErr))
		}
	} else if clearErr := clearDiskLowMarker(marker); clearErr != nil {
		return errors.Join(err, clearErr)
	}
	return err
}

func clearDiskLowMarker(marker string) error {
	dir := filepath.Dir(marker)
	present, err := storeDirectory(dir)
	if err != nil || !present {
		return err
	}
	if err := unix.Unlink(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &os.PathError{Op: "unlink", Path: marker, Err: err}
	}
	return syncDirectory(dir)
}

func (c Consumer) prepareRepo(ctx context.Context, checkout, repo string, repositoryID int64, engine string, order []string, regionalBucket string) (result Prepared, resultErr error) {
	c = c.holdPartialReads()
	defer func() { resultErr = c.reportPartialReads(resultErr) }()
	guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
	var lock prepareRepoLock
	if err := lock.acquire(ctx, c.Root, repo); err != nil {
		return Prepared{}, err
	}
	defer lock.release()
	defer func() {
		if lock.file != nil {
			resultErr = c.updateDiskLowMarker(ctx, checkout, repo, engine, resultErr)
		}
	}()
	if err := c.applyMarks(ctx, engine, repo, repositoryID); err != nil {
		return Prepared{}, err
	}

	repoDir := filepath.Join(c.Root, engine, repo)
	var failures []error
	indices := make(map[string]Index, len(order))
	withdrawn := make(map[string]bool)
	indexesUnavailable := len(order) != 0
	for _, bucket := range order {
		index, _, partial, readErr := c.readConsumerIndex(ctx, bucket, repo, repositoryID, engine, "")
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Prepared{}, ctxErr
		}
		indexesUnavailable = indexesUnavailable && readErr != nil && bucketUnavailable(readErr)
		if partial != nil {
			failures = append(failures, partial.withCause())
		} else if readErr != nil && !errors.Is(readErr, storage.ErrObjectNotExist) {
			failure := OneLine(fmt.Errorf("read index for %s from %s: %w", repo, bucket, readErr))
			c.log("%v", failure)
			failures = append(failures, failure)
		}
		if readErr != nil && partial == nil {
			continue
		}
		if err := c.markFromIndex(ctx, bucket, repo, repositoryID, engine, index); err != nil {
			return Prepared{}, err
		}
		addIndexWithdrawals(withdrawn, index)
		if readErr == nil {
			indices[bucket] = index
		}
	}
	var remote []candidate
	for _, bucket := range order {
		candidates, err := c.remoteCandidates(ctx, bucket, repo, repositoryID, engine, bucketPriority(bucket, regionalBucket), indices[bucket], withdrawn, &guess)
		if err != nil {
			failures = append(failures, err)
		}
		remote = append(remote, candidates...)
	}
	for {
		if err := ctx.Err(); err != nil {
			return Prepared{}, err
		}
		locals, err := c.localCandidates(ctx, repo, repositoryID, engine, regionalBucket, &guess)
		if err != nil {
			return Prepared{}, err
		}
		available := slices.Clone(locals)
		for _, item := range remote {
			marked, err := withdrawalStatus(repoDir, item.id, repositoryID)
			if err != nil {
				return Prepared{}, err
			}
			if !marked && !slices.ContainsFunc(locals, func(local candidate) bool { return local.id == item.id }) {
				available = append(available, item)
			}
		}
		best := chooseBase(available)
		if best.id == "" {
			break
		}
		if best.local {
			return c.finishSelection(ctx, checkout, repo, repositoryID, engine, regionalBucket, best)
		}
		if err := c.gcRepoLocked(ctx, engine, repo, lock.file); err != nil {
			return Prepared{}, fmt.Errorf("gc before download: %w", err)
		}
		locals, err = c.localCandidates(ctx, repo, repositoryID, engine, regionalBucket, &guess)
		if err != nil {
			return Prepared{}, err
		}
		prepared, resume, err := c.tryRemoteLocked(ctx, checkout, repo, repositoryID, engine, regionalBucket, best, chooseBase(locals), &lock)
		if ctxErr := ctx.Err(); ctxErr != nil && (resume || err != nil) {
			return Prepared{}, ctxErr
		}
		if !resume {
			var unrecorded *unrecordedWithdrawalError
			if errors.Is(err, ErrBaseMissing) && len(failures) != 0 && !errors.As(err, &unrecorded) {
				return Prepared{}, errors.Join(failures...)
			}
			return prepared, err
		}
		if err != nil {
			failure := OneLine(fmt.Errorf("download base %s from %s: %w", best.id, best.bucket, err))
			c.log("%v", failure)
			if !errors.Is(err, errWithdrawnDuringDownload) && !errors.Is(err, storage.ErrObjectNotExist) && !errors.Is(err, ErrBaseMissing) {
				failures = append(failures, failure)
			}
			remote = slices.DeleteFunc(remote, func(item candidate) bool {
				return item.id == best.id && (item.bucket == best.bucket || errors.Is(err, errWithdrawnDuringDownload))
			})
		}
		if lock.file == nil {
			if err := lock.acquire(ctx, c.Root, repo); err != nil {
				return Prepared{}, err
			}
		}
	}
	if len(failures) != 0 && !indexesUnavailable {
		return Prepared{}, errors.Join(failures...)
	}
	return Prepared{}, fmt.Errorf("%w: %s engine %s", ErrBaseMissing, repo, engine)
}

func bucketUnavailable(err error) bool {
	if errors.Is(err, ErrObjectIntegrity) {
		return false
	}
	for ; err != nil; err = errors.Unwrap(err) {
		switch cause := err.(type) {
		case *googleapi.Error:
			return cause.Code == http.StatusRequestTimeout || cause.Code == http.StatusTooManyRequests || cause.Code >= http.StatusInternalServerError
		case *url.Error:
			var transport net.Error
			return errors.As(cause.Err, &transport)
		}
	}
	return false
}

func addIndexWithdrawals(withdrawn map[string]bool, index Index) {
	for _, id := range index.Withdrawn {
		withdrawn[id] = true
	}
	for _, entry := range index.Entries {
		if entry.Withdrawn {
			withdrawn[entry.Generation] = true
		}
	}
}

func (c Consumer) readConsumerIndex(ctx context.Context, bucket, repo string, repositoryID int64, engine, requiredGeneration string) (index Index, complete bool, partial *indexPartialReason, err error) {
	object, err := IndexObjectName(repo, repositoryID, engine)
	if err != nil {
		return Index{}, false, nil, err
	}
	read, err := c.Objects.readIndexEntries(ctx, bucket, repo, repositoryID, engine, indexConsumer, requiredGeneration)
	partial = partialIndexReason(bucket, object, read, err)
	if partial != nil && c.partial.record(partial) {
		c.log("%s", partial.typed())
	}
	return read.index, read.complete, partial, err
}

type partialReads struct {
	mu      sync.Mutex
	hold    bool
	seen    map[string]bool
	reasons []*indexPartialReason
}

func (c Consumer) withPartialReads() Consumer {
	if c.partial == nil {
		c.partial = &partialReads{seen: make(map[string]bool)}
	}
	return c
}

func (c Consumer) holdPartialReads() Consumer {
	c.partial = &partialReads{seen: make(map[string]bool), hold: true}
	return c
}

func (p *partialReads) record(reason *indexPartialReason) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	typed := reason.typed()
	if p.seen[typed] {
		return false
	}
	p.seen[typed] = true
	p.reasons = append(p.reasons, reason)
	return !p.hold
}

func (p *partialReads) recorded() []*indexPartialReason {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.reasons)
}

func (c Consumer) reportPartialReads(err error) error {
	if err != nil {
		return c.partial.join(err)
	}
	for _, reason := range c.partial.recorded() {
		c.log("%s", reason.typed())
	}
	return nil
}

func (p *partialReads) join(err error) error {
	if p == nil || err == nil {
		return err
	}
	held := make(map[string]bool)
	var walk func(error)
	walk = func(err error) {
		switch e := err.(type) {
		case nil:
		case *indexPartialReason:
			held[e.typed()] = true
			walk(e.err)
		case interface{ Unwrap() []error }:
			for _, inner := range e.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(e.Unwrap())
		}
	}
	walk(err)
	joined := []error{err}
	for _, reason := range p.recorded() {
		if !held[reason.typed()] {
			joined = append(joined, reason.withCause())
		}
	}
	if len(joined) == 1 {
		return err
	}
	return errors.Join(joined...)
}

func (c Consumer) markFromIndex(ctx context.Context, bucket, repo string, repositoryID int64, engine string, index Index) error {
	withdrawn := make(map[string]bool)
	addIndexWithdrawals(withdrawn, index)
	var failures []error
	ready := false
	for id := range withdrawn {
		if !ValidGeneration(id) {
			continue
		}
		if !ready {
			if err := c.ensureRepositoryDirectory(ctx, engine, repo); err != nil {
				return err
			}
			ready = true
		}
		if err := c.markWithdrawal(bucket, repo, repositoryID, engine, id); err != nil {
			failures = append(failures, &unrecordedWithdrawalError{generation: id, bucket: bucket, err: err})
		}
	}
	return errors.Join(failures...)
}

type unrecordedWithdrawalError struct {
	generation, bucket string
	err                error
}

func (e *unrecordedWithdrawalError) Error() string {
	return fmt.Sprintf("generation %s is withdrawn in %s: %v", e.generation, e.bucket, e.err)
}

func (e *unrecordedWithdrawalError) Unwrap() error { return e.err }

func withdrawalBaseMissing(err error, chosen func(generation string) bool) error {
	if unrecordedChoice(err, chosen) {
		return fmt.Errorf("%w: %w", ErrBaseMissing, err)
	}
	return err
}

func unrecordedChoice(err error, chosen func(generation string) bool) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *unrecordedWithdrawalError:
		return chosen(e.generation)
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), func(inner error) bool { return unrecordedChoice(inner, chosen) })
	case interface{ Unwrap() error }:
		return unrecordedChoice(e.Unwrap(), chosen)
	}
	return false
}

func (c Consumer) markWithdrawal(bucket, repo string, repositoryID int64, engine, generation string) error {
	object, err := IndexObjectName(repo, repositoryID, engine)
	if err != nil {
		return err
	}
	repoDir := filepath.Join(c.Root, engine, repo)
	scoped := repositoryWithdrawalPath(repoDir, generation, repositoryID)
	prior, err := storeRegularFile(scoped)
	if err != nil {
		return err
	}
	if prior == nil {
		c.log("recorded withdrawal of generation %s listed by gs://%s/%s", generation, bucket, object)
	}
	if err := writeWithdrawalTombstone(repoDir, scoped); err != nil {
		return err
	}
	legacy := filepath.Join(repoDir, "withdrawn", generation)
	base := filepath.Join(repoDir, "bases", generation)
	info, err := os.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return writeWithdrawalTombstone(repoDir, legacy)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: installed base %s is not a directory", ErrObjectIntegrity, base)
	}
	manifest, err := installedManifestIdentity(base, repo, engine, generation)
	if err != nil {
		return err
	}
	if manifest.RepositoryID != repositoryID {
		return nil
	}
	if err := writeWithdrawalTombstone(repoDir, legacy); err != nil {
		return err
	}
	return writeWithdrawal(filepath.Join(base, "withdrawn"))
}

func writeWithdrawalTombstone(repoDir, path string) error {
	if err := writeWithdrawal(path); err != nil {
		return err
	}
	for dir := filepath.Dir(path); dir != repoDir; {
		dir = filepath.Dir(dir)
		if err := syncDirectory(dir); err != nil {
			return err
		}
	}
	return nil
}

func writeWithdrawal(path string) error {
	info, err := storeRegularFile(path)
	if err != nil {
		return err
	}
	if info != nil {
		return syncFileAndDirectory(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteInDirectory(path, nil, 0600)
}

func (c Consumer) finishSelection(ctx context.Context, checkout, repo string, repositoryID int64, engine, regionalBucket string, selected candidate) (Prepared, error) {
	base := filepath.Join(c.Root, engine, repo, "bases", selected.id)
	lease, err := baseReadLease(ctx, base)
	if err != nil {
		return Prepared{}, err
	}
	defer lease.Close()
	if _, err := localManifest(base, repo, repositoryID, engine, selected.id); err != nil {
		return Prepared{}, fmt.Errorf("check selected base %s: %w", selected.id, err)
	}
	if err := syncInstalledBase(base); err != nil {
		return Prepared{}, fmt.Errorf("sync installed base %s: %w", selected.id, err)
	}
	if err := ctx.Err(); err != nil {
		return Prepared{}, err
	}
	if err := c.register(checkout, repo, engine, selected.id); err != nil {
		return Prepared{}, err
	}
	if err := c.advanceNewest(repo, repositoryID, engine, regionalBucket, selected); err != nil {
		return Prepared{}, err
	}
	return Prepared{Generation: selected.id, Store: filepath.Join(c.Root, engine)}, nil
}

func (c Consumer) advanceNewest(repo string, repositoryID int64, engine, regionalBucket string, selected candidate) error {
	dir := filepath.Join(c.Root, engine, repo)
	path := filepath.Join(dir, "newest")
	info, err := storeRegularFile(path)
	if err != nil {
		return err
	}
	if info != nil {
		newest, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		prior := strings.TrimSpace(string(newest))
		if !ValidGeneration(prior) {
			return fmt.Errorf("%s: invalid generation %q", path, prior)
		}
		if prior == selected.id {
			return nil
		}
		base := filepath.Join(dir, "bases", prior)
		manifest, err := localManifest(base, repo, repositoryID, engine, prior)
		if errors.Is(err, errUnboundInstalledManifest) {
			manifest.RepositoryID = repositoryID
			if _, err := installedSelection(base, engine, manifest); err != nil {
				return err
			}
			if _, err := installedSourceBucket(base); err != nil {
				return err
			}
		} else if err == nil {
			entry, err := installedSelection(base, engine, manifest)
			if err != nil {
				return err
			}
			freshness := selected.entry.PublishedAt.Compare(entry.PublishedAt)
			if freshness < 0 {
				return nil
			}
			if freshness == 0 {
				priorBucket, err := installedSourceBucket(base)
				if err != nil {
					return err
				}
				selectedBucket, err := installedSourceBucket(filepath.Join(dir, "bases", selected.id))
				if err != nil {
					return err
				}
				if regionalBucket == "" && priorBucket != "" && selectedBucket != "" && priorBucket != selectedBucket {
					return nil
				}
				priorRank := bucketPriority(priorBucket, regionalBucket)
				selectedRank := bucketPriority(selectedBucket, regionalBucket)
				if selectedRank > priorRank || (selectedRank == priorRank && selected.id >= prior) {
					return nil
				}
			}
		} else if !errors.Is(err, ErrBaseMissing) {
			return err
		}
	}
	return atomicWriteInDirectory(path, []byte(selected.id+"\n"), 0600)
}

func indexWithdraws(index Index, generation string) bool {
	return slices.Contains(index.Withdrawn, generation) || slices.ContainsFunc(index.Entries, func(entry Entry) bool {
		return entry.Generation == generation && entry.Withdrawn
	})
}

func writeSelection(dir string, entry Entry) error {
	entry.Manifest, entry.Database = ObjectRef{}, ObjectRef{}
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return atomicWriteInDirectory(filepath.Join(dir, "selection.json"), body, 0600)
}
