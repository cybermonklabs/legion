package codegraphbases

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/storage"
)

var (
	// ErrBaseMissing means a listed checkout could not get a compatible base.
	ErrBaseMissing = errors.New("base-missing")
	// ErrDiskLow means the store cannot download a base and holds none usable.
	ErrDiskLow = errors.New("disk-low")
	// ErrUnlisted means the checkout has no entry in the current source list.
	ErrUnlisted                = errors.New("unlisted")
	errWithdrawnDuringDownload = errors.New("generation withdrawn during download")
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
		return candidate{}, fmt.Errorf("invalid base commit %q", entry.Commit)
	}
	var measured candidate
	if err := gitCommand(ctx, e.checkout, "cat-file", "-e", entry.Commit+"^{commit}").Run(); err == nil {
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
		measured.difference = blobDifferences(e.blobs, description)
	}
	e.byCommit[entry.Commit] = measured
	return measured, nil
}

func validCommit(commit string) bool {
	return (len(commit) == 40 || len(commit) == 64) && strings.IndexFunc(commit, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) < 0
}

func localManifest(dir, repo string, repositoryID int64, engine, generation string) (Manifest, error) {
	if baseIsWithdrawn(filepath.Dir(filepath.Dir(dir)), generation) {
		return Manifest{}, fmt.Errorf("base %s is withdrawn or its mark is unreadable", generation)
	}
	manifest, err := installedManifest(dir, repo, engine, generation)
	if err != nil {
		return Manifest{}, err
	}
	if manifest.RepositoryID != repositoryID {
		return Manifest{}, fmt.Errorf("base %s has repository ID %d, expected %d", generation, manifest.RepositoryID, repositoryID)
	}
	return manifest, nil
}

func installedManifest(dir, repo, engine, generation string) (Manifest, error) {
	for _, filename := range []string{"codegraph.db", "lease", "manifest.json"} {
		info, err := os.Lstat(filepath.Join(dir, filename))
		if err != nil {
			return Manifest{}, err
		}
		if !info.Mode().IsRegular() || (filename == "codegraph.db" && info.Mode().Perm() != 0400) {
			return Manifest{}, fmt.Errorf("base %s has an invalid %s", generation, filename)
		}
	}
	manifest, err := readJSONFile[Manifest](filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Manifest{}, err
	}
	hash, err := ManifestEngineHash(manifest.Engine)
	if err != nil || manifest.Repo != repo || manifest.RepositoryID <= 0 || manifest.Generation != generation || hash != engine ||
		!validCommit(manifest.Commit) || !validCommit(manifest.Tree) {
		return Manifest{}, fmt.Errorf("base %s has an invalid identity for %s with engine %s", generation, repo, engine)
	}
	return manifest, nil
}

func listDirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (c Consumer) localCandidates(ctx context.Context, repo string, repositoryID int64, engine, regionalBucket string, guess *estimates) ([]candidate, error) {
	dir := filepath.Join(c.Root, engine, repo, "bases")
	generations, err := listDirs(dir)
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
		if err != nil {
			continue
		}
		entry := installedSelection(base, engine, manifest)
		measured, err := guess.measure(ctx, entry, func() (Manifest, error) { return manifest, nil })
		if err != nil {
			return nil, err
		}
		bucket, _ := readSourceBucket(filepath.Join(base, "source-bucket"))
		measured.id, measured.bucketRank, measured.entry, measured.local = generation, bucketPriority(bucket, regionalBucket), entry, true
		result = append(result, measured)
	}
	return result, nil
}

func installedSelection(base, engine string, manifest Manifest) Entry {
	entry, err := readJSONFile[Entry](filepath.Join(base, "selection.json"))
	if err == nil && matchManifest(manifest, manifest.Repo, engine, entry) == nil {
		return entry
	}
	return Entry{RepositoryID: manifest.RepositoryID, Generation: manifest.Generation, Commit: manifest.Commit}
}

func bucketPriority(bucket, regionalBucket string) int {
	if regionalBucket != "" && bucket == regionalBucket {
		return 0
	}
	return 1
}

func (c Consumer) remoteCandidates(ctx context.Context, bucket, repo string, repositoryID int64, engine string, bucketRank int, index Index, withdrawn map[string]bool, guess *estimates) []candidate {
	var result []candidate
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if !ValidGeneration(entry.Generation) || withdrawn[entry.Generation] || entry.Raw.Size <= 0 {
			continue
		}
		if baseIsWithdrawn(filepath.Join(c.Root, engine, repo), entry.Generation) {
			continue
		}
		measured, err := guess.measure(ctx, entry, func() (Manifest, error) {
			return c.Objects.ReadManifest(ctx, bucket, repo, repositoryID, engine, entry)
		})
		if err != nil {
			c.log("estimate base %s from %s: %v", entry.Generation, bucket, err)
			continue
		}
		measured.id, measured.bucket, measured.entry, measured.bucketRank = entry.Generation, bucket, entry, bucketRank
		result = append(result, measured)
	}
	return result
}

// Prepare selects a verified base and registers the checkout before returning.
func (c Consumer) Prepare(ctx context.Context, checkout string) (result Prepared, err error) {
	started := time.Now()
	identity, err := c.Engine(ctx)
	if err != nil {
		return Prepared{}, err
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
		if sources.Sources == nil {
			return Prepared{}, fmt.Errorf("no readable source list: %w", err)
		}
	}
	checkout, err = checkoutRoot(ctx, checkout)
	if err != nil {
		return Prepared{}, err
	}
	repo, err := checkoutOrigin(ctx, checkout)
	if errors.Is(err, ErrUnlisted) {
		return Prepared{}, ErrUnlisted
	}
	if err != nil {
		return Prepared{}, err
	}
	source, listed := sourceByRepo(sources, repo)
	if !listed {
		return Prepared{}, fmt.Errorf("%w: %s", ErrUnlisted, repo)
	}
	result, err = c.prepareRepo(ctx, checkout, repo, source.RepositoryID, identity.Hash, order, preferred)
	marker := filepath.Join(c.Root, identity.Hash, repo, "disk-low", checkoutHash(checkout))
	switch {
	case errors.Is(err, ErrDiskLow):
		if markErr := atomicWrite(marker, nil, 0600); markErr != nil {
			c.log("write disk-low marker: %v", markErr)
		}
	case err == nil || errors.Is(err, ErrBaseMissing):
		if rmErr := os.Remove(marker); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			c.log("clear disk-low marker: %v", rmErr)
		}
	}
	return result, err
}

func (c Consumer) prepareRepo(ctx context.Context, checkout, repo string, repositoryID int64, engine string, order []string, regionalBucket string) (Prepared, error) {
	guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
	lock, err := lockRepo(ctx, c.Root, repo)
	if err != nil {
		return Prepared{}, err
	}
	defer func() { _ = lock.Close() }()
	if err := c.applyMarks(ctx, engine, repo, repositoryID); err != nil {
		return Prepared{}, err
	}

	indices := make(map[string]Index, len(order))
	withdrawn := make(map[string]bool)
	for _, bucket := range order {
		index, _, err := c.Objects.readCandidateIndex(ctx, bucket, repo, repositoryID, engine)
		if err != nil {
			if !errors.Is(err, storage.ErrObjectNotExist) {
				c.log("read index for %s from %s: %v", repo, bucket, err)
			}
			continue
		}
		if err := c.markFromIndex(repo, repositoryID, engine, allWithdrawalSuppliers, index); err != nil {
			return Prepared{}, err
		}
		indices[bucket] = index
		addIndexWithdrawals(withdrawn, index)
	}
	var remote []candidate
	for _, bucket := range order {
		remote = append(remote, c.remoteCandidates(ctx, bucket, repo, repositoryID, engine, bucketPriority(bucket, regionalBucket), indices[bucket], withdrawn, &guess)...)
	}
	for {
		locals, err := c.localCandidates(ctx, repo, repositoryID, engine, regionalBucket, &guess)
		if err != nil {
			return Prepared{}, err
		}
		available := slices.Clone(locals)
		for _, item := range remote {
			if !baseIsWithdrawn(filepath.Join(c.Root, engine, repo), item.id) &&
				!slices.ContainsFunc(locals, func(local candidate) bool { return local.id == item.id }) {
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
		if err := c.gcRepoLocked(ctx, engine, repo, lock); err != nil {
			return Prepared{}, fmt.Errorf("gc before download: %w", err)
		}
		locals, err = c.localCandidates(ctx, repo, repositoryID, engine, regionalBucket, &guess)
		if err != nil {
			return Prepared{}, err
		}
		result, resume, err := c.tryRemote(ctx, checkout, repo, repositoryID, engine, regionalBucket, best, chooseBase(locals), lock)
		if !resume {
			return result, err
		}
		if err != nil {
			c.log("download base %s from %s: %v", best.id, best.bucket, err)
			remote = slices.DeleteFunc(remote, func(item candidate) bool {
				return item.id == best.id && (item.bucket == best.bucket || errors.Is(err, errWithdrawnDuringDownload))
			})
		}
		lock, err = lockRepo(ctx, c.Root, repo)
		if err != nil {
			return Prepared{}, err
		}
	}
	return Prepared{}, fmt.Errorf("%w: %s engine %s", ErrBaseMissing, repo, engine)
}

// Selection must honor a withdrawal it has read from either index.
const allWithdrawalSuppliers = ""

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

func (c Consumer) markFromIndex(repo string, repositoryID int64, engine, onlyFromBucket string, index Index) error {
	repoDir := filepath.Join(c.Root, engine, repo)
	withdrawn := make(map[string]bool)
	addIndexWithdrawals(withdrawn, index)
	for id := range withdrawn {
		if !ValidGeneration(id) {
			continue
		}
		base := filepath.Join(repoDir, "bases", id)
		info, statErr := os.Lstat(base)
		if statErr == nil {
			if !info.IsDir() {
				continue
			}
			manifest, err := installedManifest(base, repo, engine, id)
			if err != nil || manifest.RepositoryID != repositoryID {
				continue
			}
			if onlyFromBucket != allWithdrawalSuppliers {
				source, err := readSourceBucket(filepath.Join(base, "source-bucket"))
				if err != nil || source != onlyFromBucket {
					continue
				}
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return statErr
		}
		if writeErr := writeWithdrawal(filepath.Join(repoDir, "withdrawn", id)); writeErr != nil {
			return writeErr
		}
		if statErr == nil {
			if writeErr := writeWithdrawal(filepath.Join(base, "withdrawn")); writeErr != nil {
				return writeErr
			}
		}
	}
	return nil
}

func writeWithdrawal(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return atomicWrite(path, nil, 0600)
}

func baseIsWithdrawn(repoDir, generation string) bool {
	for _, path := range []string{
		filepath.Join(repoDir, "withdrawn", generation),
		filepath.Join(repoDir, "bases", generation, "withdrawn"),
	} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

func (c Consumer) finishSelection(ctx context.Context, checkout, repo string, repositoryID int64, engine, regionalBucket string, selected candidate) (Prepared, error) {
	base := filepath.Join(c.Root, engine, repo, "bases", selected.id)
	lease, err := baseReadLease(ctx, base)
	if err != nil {
		return Prepared{}, err
	}
	defer lease.Close()
	if _, err := localManifest(base, repo, repositoryID, engine, selected.id); err != nil {
		return Prepared{}, fmt.Errorf("%w: base %s: %v", ErrBaseMissing, selected.id, err)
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
	newest, err := os.ReadFile(filepath.Join(dir, "newest"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	prior := strings.TrimSpace(string(newest))
	if prior == selected.id {
		return nil
	}
	if ValidGeneration(prior) {
		base := filepath.Join(dir, "bases", prior)
		if manifest, err := localManifest(base, repo, repositoryID, engine, prior); err == nil {
			entry := installedSelection(base, engine, manifest)
			freshness := selected.entry.PublishedAt.Compare(entry.PublishedAt)
			if freshness < 0 {
				return nil
			}
			if freshness == 0 {
				priorBucket, _ := readSourceBucket(filepath.Join(base, "source-bucket"))
				selectedBucket, _ := readSourceBucket(filepath.Join(dir, "bases", selected.id, "source-bucket"))
				if regionalBucket == "" && priorBucket != "" && selectedBucket != "" && priorBucket != selectedBucket {
					return nil
				}
				priorRank := bucketPriority(priorBucket, regionalBucket)
				selectedRank := bucketPriority(selectedBucket, regionalBucket)
				if selectedRank > priorRank || (selectedRank == priorRank && selected.id >= prior) {
					return nil
				}
			}
		}
	}
	return atomicWrite(filepath.Join(dir, "newest"), []byte(selected.id+"\n"), 0600)
}

func indexWithdraws(index Index, generation string) bool {
	return slices.Contains(index.Withdrawn, generation) || slices.ContainsFunc(index.Entries, func(entry Entry) bool {
		return entry.Generation == generation && entry.Withdrawn
	})
}

func fixtureEntry(dir, job string, sequence int64) (Manifest, Entry, error) {
	manifest, _, err := ReadSealedGeneration(dir)
	if err != nil {
		return Manifest{}, Entry{}, err
	}
	kind := "full"
	if manifest.Parent != nil {
		kind = "update"
	}
	return manifest, Entry{RepositoryID: manifest.RepositoryID, Generation: manifest.Generation, Parent: manifest.Parent, Commit: manifest.Commit, Tree: manifest.Tree, Created: time.Now().UTC(), Run: job, RunSequence: sequence, Kind: kind}, nil
}

func writeSelection(dir string, entry Entry) error {
	entry.Manifest, entry.Database = ObjectRef{}, ObjectRef{}
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "selection.json"), body, 0600)
}
