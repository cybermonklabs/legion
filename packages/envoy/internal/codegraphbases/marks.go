package codegraphbases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type marksPass int

const (
	supplyingMarks marksPass = iota
	optionalMarks
	selectionMarks
)

type marksLogWriter struct {
	mu     sync.Mutex
	output io.Writer
}

func (w *marksLogWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.output.Write(data)
}

type marksRead map[string]map[string]int64

type repoMarksResult struct {
	reads marksRead
	err   error
}

// Marks refreshes withdrawals from the bucket that supplied each installed base.
func (c Consumer) Marks(ctx context.Context) error {
	engines, err := c.storeEngines()
	if err != nil || len(engines) == 0 {
		return err
	}
	if c.Log != nil {
		c.Log = &marksLogWriter{output: c.Log}
	}
	sources, allowInstalled, sourceErr := c.markSources(ctx)
	failures := make([]error, len(engines))
	var suppliers sync.WaitGroup
	for i, engine := range engines {
		suppliers.Go(func() {
			if err := c.markEngine(ctx, engine, sources, allowInstalled, supplyingMarks); err != nil {
				failures[i] = fmt.Errorf("marks for engine %s: %w", engine, err)
			}
		})
	}
	// Reserve the refresh deadline for suppliers before reading optional indexes.
	suppliers.Wait()
	for _, engine := range engines {
		if sourceErr != nil || len(c.Buckets) == 0 || ctx.Err() != nil {
			break
		}
		if err := c.markEngine(ctx, engine, sources, allowInstalled, optionalMarks); err != nil {
			failures = append(failures, fmt.Errorf("optional marks for engine %s: %w", engine, err))
		}
	}
	return errors.Join(append(failures, sourceErr)...)
}

func (c Consumer) markSources(ctx context.Context) (Sources, bool, error) {
	installed, _, installedErr := c.installedSources()
	image, imageErr := c.imageSources()
	if err := errors.Join(installedErr, imageErr); err != nil {
		return Sources{}, false, err
	}
	if len(c.Buckets) == 0 {
		return installed, true, nil
	}
	// Leave time for the supplying indexes when source lists are slow.
	budget := indexReadTimeout
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	listCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	order, _ := c.bucketOrder(listCtx)
	fetched, readErr := c.readSources(listCtx, order)
	if errors.Is(readErr, ErrObjectIntegrity) {
		return Sources{}, false, readErr
	}
	if readErr != nil {
		c.log("read source identities for marks: %v", readErr)
	}
	sources, err := latestSources(installed, image, fetched)
	if err != nil {
		c.log("resolve source identities for marks: %v", err)
		return installed, installed.Sources == nil, nil
	}
	return sources, readErr != nil, nil
}

func (c Consumer) markEngine(ctx context.Context, engine string, sources Sources, allowInstalled bool, pass marksPass) error {
	lock, err := c.engineReadLock(ctx, engine)
	if err != nil {
		return err
	}
	defer lock.Close()
	dir := filepath.Join(c.Root, engine)
	if ok, err := storeDirectory(dir); !ok || err != nil {
		return err
	}
	repos, err := engineRepos(dir)
	if err != nil {
		return err
	}
	ids := make(map[string]int64, len(repos))
	for _, repo := range repos {
		ids[repo] = 0
	}
	for _, source := range sources.Sources {
		if _, exists := ids[source.Repo]; exists || pass == optionalMarks {
			ids[source.Repo] = source.RepositoryID
		}
	}
	repos = slices.Sorted(maps.Keys(ids))
	results := make([]repoMarksResult, len(repos))
	var suppliers sync.WaitGroup
	for i, repo := range repos {
		refresh := func() {
			lock, err := lockRepo(ctx, c.Root, repo)
			if err != nil {
				results[i].err = err
				return
			}
			defer lock.Close()
			reads, err := c.readRepoMarks(ctx, engine, repo, ids[repo], allowInstalled, pass)
			results[i] = repoMarksResult{reads, err}
		}
		if pass == supplyingMarks {
			suppliers.Go(refresh)
		} else {
			if ctx.Err() != nil {
				break
			}
			refresh()
		}
	}
	suppliers.Wait()

	times := make(marksRead)
	var failures []error
	for _, result := range results {
		if result.err != nil {
			failures = append(failures, result.err)
		}
		maps.Copy(times, result.reads)
	}
	if len(times) > 0 {
		failures = append(failures, updateMarksRead(ctx, dir, times))
	}
	return errors.Join(failures...)
}

func (c Consumer) applyMarks(ctx context.Context, engineHash, repo string, repositoryID int64) error {
	_, err := c.readRepoMarks(ctx, engineHash, repo, repositoryID, false, selectionMarks)
	return err
}

func (c Consumer) readRepoMarks(ctx context.Context, engine, repo string, repositoryID int64, allowInstalled bool, pass marksPass) (marksRead, error) {
	dir, err := marksBaseDir(filepath.Join(c.Root, engine), repo)
	if dir == "" || err != nil {
		return nil, err
	}
	if pass == selectionMarks {
		if ok, err := storeDirectory(dir); !ok || err != nil {
			return nil, err
		}
	}
	generations, err := listDirs(dir)
	if err != nil {
		return nil, err
	}
	suppliers := make(map[int64]map[string]bool)
	if repositoryID > 0 {
		suppliers[repositoryID] = make(map[string]bool)
	}
	for _, generation := range generations {
		if !ValidGeneration(generation) {
			continue
		}
		base := filepath.Join(dir, generation)
		manifest, err := installedManifest(base, repo, engine, generation)
		if err != nil {
			c.log("read installed identity for %s engine %s generation %s: %v", repo, engine, generation, err)
			continue
		}
		if manifest.RepositoryID != repositoryID && pass != supplyingMarks && !allowInstalled {
			continue
		}
		bucket, err := readSourceBucket(filepath.Join(base, "source-bucket"))
		if err != nil {
			c.log("read source bucket for %s engine %s generation %s: %v", repo, engine, generation, err)
			continue
		}
		if suppliers[manifest.RepositoryID] == nil {
			suppliers[manifest.RepositoryID] = make(map[string]bool)
		}
		suppliers[manifest.RepositoryID][bucket] = true
	}
	reads := make(marksRead)
	var failures []error
	for _, id := range slices.Sorted(maps.Keys(suppliers)) {
		buckets := suppliers[id]
		var observed map[string]int64
		if pass == supplyingMarks {
			observed = make(map[string]int64, len(buckets))
		}
		if pass != supplyingMarks {
			for _, bucket := range c.Buckets {
				if _, known := buckets[bucket]; !known {
					buckets[bucket] = false
				}
			}
		}
		for _, bucket := range slices.Sorted(maps.Keys(buckets)) {
			if pass == optionalMarks && buckets[bucket] {
				continue
			}
			index, complete, err := c.Objects.readCandidateIndex(ctx, bucket, repo, id, engine)
			readAt := time.Now().UnixMilli()
			if err != nil {
				c.log("read index for %s engine %s from %s: %v", repo, engine, bucket, err)
				continue
			}
			if !complete {
				c.log("read index for %s engine %s from %s: skipped malformed entries", repo, engine, bucket)
			}
			onlyFromBucket := bucket
			if pass == selectionMarks {
				onlyFromBucket = allWithdrawalSuppliers
			}
			if err := c.markFromIndex(repo, id, engine, onlyFromBucket, index); err != nil {
				failures = append(failures, fmt.Errorf("apply marks for %s from %s: %w", repo, bucket, err))
				continue
			}
			if observed != nil && complete {
				observed[bucket] = readAt
			}
		}
		if len(observed) > 0 {
			prefix, err := RepositoryObjectPrefix("", repo, id)
			if err != nil {
				return nil, err
			}
			reads[strings.TrimSuffix(prefix, "/")] = observed
		}
	}
	return reads, errors.Join(failures...)
}

func marksBaseDir(engineDir, repo string) (string, error) {
	bases := filepath.Join(engineDir, repo, "bases")
	current := engineDir
	for leaf := range strings.SplitSeq(repo+"/bases", "/") {
		current = filepath.Join(current, leaf)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return bases, nil
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%w: withdrawal path %s is not a directory", ErrObjectIntegrity, current)
		}
	}
	return bases, nil
}

func readSourceBucket(filename string) (string, error) {
	info, err := os.Lstat(filename)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("source-bucket is not a regular file")
	}
	body, err := os.ReadFile(filename)
	if err != nil {
		return "", err
	}
	bucket := strings.TrimSuffix(string(body), "\n")
	if !bucketPattern.MatchString(bucket) {
		return "", errors.New("invalid bucket name")
	}
	return bucket, nil
}

func updateMarksRead(ctx context.Context, dir string, times marksRead) error {
	lock, err := lockFile(ctx, filepath.Join(dir, "marks-read.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	filename := filepath.Join(dir, "marks-read")
	stored, err := readJSONFile[map[string]json.RawMessage](filename)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	previous := make(marksRead, len(stored))
	for repository, body := range stored {
		if !strings.HasPrefix(repository, "v1/") {
			continue
		}
		var observations map[string]int64
		if err := decodeStoreRecord(body, &observations); err != nil {
			return err
		}
		previous[repository] = observations
	}
	for repository, observations := range times {
		if previous[repository] == nil {
			previous[repository] = make(map[string]int64, len(observations))
		}
		for bucket, readAt := range observations {
			previous[repository][bucket] = max(previous[repository][bucket], readAt)
		}
	}
	return writeJSONFile(filename, previous)
}
