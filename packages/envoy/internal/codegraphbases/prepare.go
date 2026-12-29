package codegraphbases

import (
	"bytes"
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
	ErrUnlisted = errors.New("unlisted")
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
	rank       int64
	difference int
}

func compareCandidate(left, right candidate) int {
	if left.ancestor != right.ancestor {
		if left.ancestor {
			return -1
		}
		return 1
	}
	if left.ancestor && left.rank != right.rank {
		if left.rank > right.rank {
			return -1
		}
		return 1
	}
	if left.difference != right.difference {
		return left.difference - right.difference
	}
	if left.local != right.local {
		if left.local {
			return -1
		}
		return 1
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
		for _, item := range candidates {
			if item.local && item.ancestor && item.difference <= best.difference+reusePaths {
				return item
			}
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

func localManifest(dir, repo, engine, generation string) (Manifest, error) {
	if baseIsWithdrawn(filepath.Dir(filepath.Dir(dir)), generation) {
		return Manifest{}, fmt.Errorf("base %s is withdrawn or its mark is unreadable", generation)
	}
	for _, filename := range []string{"codegraph.db", "lease"} {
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
	if err != nil || manifest.Repo != repo || manifest.Generation != generation || hash != engine {
		return Manifest{}, fmt.Errorf("base %s does not belong to %s with engine %s", generation, repo, engine)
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

func (c Consumer) localCandidates(ctx context.Context, repo, engine string, guess *estimates) ([]candidate, error) {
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
		manifest, err := localManifest(base, repo, engine, generation)
		if err != nil {
			continue
		}
		entry, _ := readJSONFile[Entry](filepath.Join(base, "selection.json"))
		entry.Commit = manifest.Commit
		measured, err := guess.measure(ctx, entry, func() (Manifest, error) { return manifest, nil })
		if err != nil {
			return nil, err
		}
		measured.id, measured.rank, measured.local = generation, entry.RunSequence, true
		result = append(result, measured)
	}
	return result, nil
}

func (c Consumer) remoteCandidates(ctx context.Context, bucket, repo, engine string, index Index, guess *estimates, local []candidate) []candidate {
	var result []candidate
	for i := len(index.Entries) - 1; i >= 0; i-- {
		entry := index.Entries[i]
		if EntryWithdrawn(index, entry) || slices.ContainsFunc(local, func(item candidate) bool { return item.id == entry.Generation }) {
			continue
		}
		if baseIsWithdrawn(filepath.Join(c.Root, engine, repo), entry.Generation) {
			continue
		}
		measured, err := guess.measure(ctx, entry, func() (Manifest, error) {
			return c.Objects.ReadManifest(ctx, bucket, repo, engine, entry)
		})
		if err != nil {
			c.log("estimate base %s from %s: %v", entry.Generation, bucket, err)
			continue
		}
		measured.id, measured.bucket, measured.entry, measured.rank = entry.Generation, bucket, entry, entry.RunSequence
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
	order := c.bucketOrder(ctx)
	sources, err := c.refreshSources(ctx, identity.Hash, order)
	if err != nil {
		c.log("refresh sources: %v", err)
		sources, err = c.heldSources()
		if err != nil {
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
	if !slices.ContainsFunc(sources.Sources, func(source Source) bool { return source.Repo == repo }) {
		return Prepared{}, fmt.Errorf("%w: %s", ErrUnlisted, repo)
	}
	result, err = c.prepareRepo(ctx, checkout, repo, identity.Hash, order)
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

func (c Consumer) prepareRepo(ctx context.Context, checkout, repo, engine string, order []string) (Prepared, error) {
	guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
	lock, err := lockRepo(ctx, c.Root, repo)
	if err != nil {
		return Prepared{}, err
	}
	defer func() { _ = lock.Close() }()
	if err := c.applyMarks(ctx, engine, repo); err != nil {
		return Prepared{}, err
	}

	indices := make(map[string]Index, len(order))
	for _, bucket := range order {
		index, _, err := c.Objects.ReadIndex(ctx, bucket, repo, engine)
		if err != nil {
			if !errors.Is(err, storage.ErrObjectNotExist) {
				c.log("read index for %s from %s: %v", repo, bucket, err)
			}
			continue
		}
		if index.Engine.Hash != engine {
			c.log("index for %s from %s names engine %s, expected %s", repo, bucket, index.Engine.Hash, engine)
			continue
		}
		if err := c.markFromIndex(repo, engine, allWithdrawalSuppliers, index); err != nil {
			return Prepared{}, err
		}
		indices[bucket] = index
	}
	locals, err := c.localCandidates(ctx, repo, engine, &guess)
	if err != nil {
		return Prepared{}, err
	}
	for _, bucket := range order {
		index, ok := indices[bucket]
		if !ok {
			continue
		}
		available := append(slices.Clone(locals), c.remoteCandidates(ctx, bucket, repo, engine, index, &guess, locals)...)
		for len(available) > 0 {
			best := chooseBase(available)
			if best.local {
				return c.finishSelection(ctx, checkout, repo, engine, best)
			}
			if err := c.gcRepoLocked(ctx, engine, repo); err != nil {
				return Prepared{}, fmt.Errorf("gc before download: %w", err)
			}
			local, err := c.localCandidates(ctx, repo, engine, &guess)
			if err != nil {
				return Prepared{}, err
			}
			result, resume, err := c.tryRemote(ctx, checkout, repo, engine, best, chooseBase(local), lock)
			if !resume {
				return result, err
			}
			c.log("download base %s from %s: %v", best.id, bucket, err)
			lock, err = lockRepo(ctx, c.Root, repo)
			if err != nil {
				return Prepared{}, err
			}
			locals, err = c.localCandidates(ctx, repo, engine, &guess)
			if err != nil {
				return Prepared{}, err
			}
			available = append(slices.Clone(locals), slices.DeleteFunc(available, func(item candidate) bool { return item.local || item.id == best.id })...)
		}
	}
	if best := chooseBase(locals); best.id != "" {
		return c.finishSelection(ctx, checkout, repo, engine, best)
	}
	return Prepared{}, fmt.Errorf("%w: %s engine %s", ErrBaseMissing, repo, engine)
}

// Selection must honor a withdrawal it has read from either index.
const allWithdrawalSuppliers = ""

func (c Consumer) markFromIndex(repo, engine, onlyFromBucket string, index Index) error {
	repoDir := filepath.Join(c.Root, engine, repo)
	withdrawn := make(map[string]bool)
	for _, id := range index.Withdrawn {
		withdrawn[id] = true
	}
	for _, entry := range index.Entries {
		if entry.Withdrawn {
			withdrawn[entry.Generation] = true
		}
	}
	for id := range withdrawn {
		if !ValidGeneration(id) {
			continue
		}
		base := filepath.Join(repoDir, "bases", id)
		source, err := os.ReadFile(filepath.Join(base, "source-bucket"))
		switch {
		case err == nil && onlyFromBucket != allWithdrawalSuppliers && strings.TrimSpace(string(source)) != onlyFromBucket:
			continue
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return err
		}
		if writeErr := writeWithdrawal(filepath.Join(repoDir, "withdrawn", id)); writeErr != nil {
			return writeErr
		}
		if err == nil {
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

func (c Consumer) finishSelection(ctx context.Context, checkout, repo, engine string, selected candidate) (Prepared, error) {
	base := filepath.Join(c.Root, engine, repo, "bases", selected.id)
	lease, err := baseReadLease(ctx, base)
	if err != nil {
		return Prepared{}, err
	}
	defer lease.Close()
	if _, err := localManifest(base, repo, engine, selected.id); err != nil {
		return Prepared{}, fmt.Errorf("%w: base %s: %v", ErrBaseMissing, selected.id, err)
	}
	if err := c.register(checkout, repo, engine, selected.id); err != nil {
		return Prepared{}, err
	}
	if err := c.advanceNewest(repo, engine, selected); err != nil {
		return Prepared{}, err
	}
	return Prepared{Generation: selected.id, Store: filepath.Join(c.Root, engine)}, nil
}

func (c Consumer) advanceNewest(repo, engine string, selected candidate) error {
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
		if _, err := localManifest(base, repo, engine, prior); err == nil {
			entry, _ := readJSONFile[Entry](filepath.Join(base, "selection.json"))
			if entry.RunSequence >= selected.rank {
				return nil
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
	return manifest, Entry{Generation: manifest.Generation, Parent: manifest.Parent, Commit: manifest.Commit, Tree: manifest.Tree, Created: time.Now().UTC(), Run: job, RunSequence: sequence, Kind: kind}, nil
}

func writeSelection(dir string, entry Entry) error {
	entry.Manifest, entry.Database = ObjectRef{}, ObjectRef{}
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "selection.json"), body, 0600)
}
