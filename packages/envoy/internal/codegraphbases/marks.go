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

	"cloud.google.com/go/storage"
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
	reads       marksRead
	unavailable error
	err         error
	installed   []string
}

// Marks reads the index of each bucket that supplied an installed base, then the other configured indexes, and applies every withdrawal that any of them lists.
func (c Consumer) Marks(ctx context.Context) error {
	engines, inventoryErr := storeEngines(c.Root)
	if len(engines) == 0 {
		return errors.Join(inventoryErr, ctx.Err())
	}
	if c.Log != nil {
		c.Log = &marksLogWriter{output: c.Log}
	}
	c = c.withPartialReads()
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
	suppliers.Wait()
	for _, engine := range engines {
		if sourceErr != nil || len(c.Buckets) == 0 || ctx.Err() != nil {
			break
		}
		if err := c.markEngine(ctx, engine, sources, allowInstalled, optionalMarks); err != nil {
			failures = append(failures, fmt.Errorf("optional marks for engine %s: %w", engine, err))
		}
	}
	return errors.Join(append(failures, inventoryErr, sourceErr)...)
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
		return installed, installed.Sources == nil, err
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
	repos, walkErr := engineRepos(dir, false)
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
			results[i] = c.readRepoMarks(ctx, engine, repo, ids[repo], allowInstalled, pass)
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
	failures := []error{walkErr}
	var unavailable []error
	for _, result := range results {
		if result.err != nil {
			failures = append(failures, result.err)
		}
		if result.unavailable != nil {
			unavailable = append(unavailable, result.unavailable)
		}
		maps.Copy(times, result.reads)
	}
	if len(times) > 0 {
		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), indexReadTimeout)
		defer cancel()
		failures = append(failures, updateMarksRead(flushCtx, dir, times))
	} else if pass == supplyingMarks {
		failures = append(failures, unavailable...)
	}
	return errors.Join(failures...)
}

func (c Consumer) applyMarks(ctx context.Context, engineHash, repo string, repositoryID int64) error {
	result := c.readRepoMarks(ctx, engineHash, repo, repositoryID, false, selectionMarks)
	installed := func(generation string) bool { return slices.Contains(result.installed, generation) }
	return errors.Join(withdrawalBaseMissing(result.err, installed), ctx.Err())
}

func (c Consumer) readRepoMarks(ctx context.Context, engine, repo string, repositoryID int64, allowInstalled bool, pass marksPass) repoMarksResult {
	dir, err := marksBaseDir(filepath.Join(c.Root, engine), repo)
	if err != nil {
		return repoMarksResult{err: err}
	}
	generations, err := generationDirs(dir)
	if err != nil {
		return repoMarksResult{err: err}
	}
	if pass == selectionMarks && len(generations) == 0 {
		return repoMarksResult{}
	}
	suppliers := make(map[int64]map[string]bool)
	if repositoryID > 0 {
		suppliers[repositoryID] = make(map[string]bool)
	}
	var localAuthorityErrors []error
	for _, generation := range generations {
		if !ValidGeneration(generation) {
			continue
		}
		base := filepath.Join(dir, generation)
		manifest, err := installedManifestIdentity(base, repo, engine, generation)
		if errors.Is(err, errUnboundInstalledManifest) {
			continue
		}
		if err != nil {
			failure := OneLine(fmt.Errorf("UNKNOWN: installed identity for %s engine %s generation %s: %w", repo, engine, generation, err))
			c.log("%v", failure)
			localAuthorityErrors = append(localAuthorityErrors, failure)
			continue
		}
		if manifest.RepositoryID != repositoryID && pass != supplyingMarks && !allowInstalled {
			continue
		}
		bucket, err := readSourceBucket(filepath.Join(base, "source-bucket"))
		if err != nil {
			failure := OneLine(fmt.Errorf("UNKNOWN: source bucket for %s engine %s generation %s: %w", repo, engine, generation, err))
			c.log("%v", failure)
			localAuthorityErrors = append(localAuthorityErrors, failure)
			continue
		}
		if suppliers[manifest.RepositoryID] == nil {
			suppliers[manifest.RepositoryID] = make(map[string]bool)
		}
		suppliers[manifest.RepositoryID][bucket] = true
	}
	var unavailable, failures []error
	if pass == selectionMarks {
		unavailable = localAuthorityErrors
	} else {
		failures = localAuthorityErrors
	}
	reads := make(marksRead)
	configured := make(map[string]bool, len(c.Buckets))
	for _, bucket := range c.Buckets {
		configured[bucket] = true
	}
	for _, id := range slices.Sorted(maps.Keys(suppliers)) {
		buckets := suppliers[id]
		var observed map[string]int64
		if pass == supplyingMarks {
			observed = make(map[string]int64, len(buckets))
		}
		if pass != supplyingMarks {
			for bucket := range configured {
				if _, known := buckets[bucket]; !known {
					buckets[bucket] = false
				}
			}
		}
		for _, bucket := range slices.Sorted(maps.Keys(buckets)) {
			if pass == optionalMarks && buckets[bucket] {
				continue
			}
			readAt := time.Now().UnixMilli()
			index, complete, _, err := c.readConsumerIndex(ctx, bucket, repo, id, engine, "")
			if errors.Is(err, storage.ErrObjectNotExist) && !buckets[bucket] {
				continue
			}
			if err != nil {
				if errors.Is(err, ErrIndexPartial) {
					if markErr := c.markFromIndex(ctx, bucket, repo, id, engine, index); markErr != nil {
						failures = append(failures, OneLine(fmt.Errorf("apply marks for %s from %s: %w", repo, bucket, markErr)))
					}
				}
				failure := OneLine(fmt.Errorf("UNKNOWN: read index for %s engine %s from %s: %w", repo, engine, bucket, err))
				c.log("%v", failure)
				unavailable = append(unavailable, failure)
				if pass == selectionMarks && !configured[bucket] {
					failures = append(failures, failure)
				}
				continue
			}
			if !complete {
				failure := fmt.Errorf("UNKNOWN: read index for %s engine %s from %s: %w: skipped malformed entries", repo, engine, bucket, ErrObjectIntegrity)
				c.log("%v", failure)
				if len(index.Entries) == 0 && len(index.Withdrawn) == 0 {
					unavailable = append(unavailable, failure)
				}
				if pass == selectionMarks && !configured[bucket] {
					failures = append(failures, failure)
				}
			}
			if err := c.markFromIndex(ctx, bucket, repo, id, engine, index); err != nil {
				failures = append(failures, OneLine(fmt.Errorf("apply marks for %s from %s: %w", repo, bucket, err)))
				continue
			}
			if observed != nil && complete {
				observed[bucket] = readAt
			}
		}
		if len(observed) > 0 {
			prefix, err := RepositoryObjectPrefix("", repo, id)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			reads[strings.TrimSuffix(prefix, "/")] = observed
		}
	}
	return repoMarksResult{reads: reads, unavailable: errors.Join(unavailable...), err: errors.Join(failures...), installed: generations}
}

func marksBaseDir(engineDir, repo string) (string, error) {
	bases := filepath.Join(engineDir, repo, "bases")
	if exists, err := storeDirectory(engineDir); !exists || err != nil {
		return bases, err
	}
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
	info, err := storeRegularFile(filename)
	if err != nil {
		return err
	}
	var stored map[string]json.RawMessage
	if info != nil {
		stored, err = readJSONFile[map[string]json.RawMessage](filename)
		if err != nil {
			return err
		}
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
	return writeJSONInDirectory(filename, previous)
}
