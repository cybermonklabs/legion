package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"io"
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

type repoMarksResult struct {
	reads        map[string]int64
	sourcesKnown bool
	err          error
}

// Marks refreshes withdrawals from the bucket that supplied each installed base.
func (c Consumer) Marks(ctx context.Context) error {
	engines, err := c.storeEngines()
	if err != nil {
		return err
	}
	if c.Log != nil {
		c.Log = &marksLogWriter{output: c.Log}
	}
	failures := make([]error, len(engines))
	var suppliers sync.WaitGroup
	for i, engine := range engines {
		suppliers.Go(func() {
			if err := c.markEngine(ctx, engine, supplyingMarks); err != nil {
				failures[i] = fmt.Errorf("marks for engine %s: %w", engine, err)
			}
		})
	}
	// Reserve the refresh deadline for suppliers before reading optional indexes.
	suppliers.Wait()
	for _, engine := range engines {
		if len(c.Buckets) == 0 || ctx.Err() != nil {
			break
		}
		if err := c.markEngine(ctx, engine, optionalMarks); err != nil {
			failures = append(failures, fmt.Errorf("optional marks for engine %s: %w", engine, err))
		}
	}
	return errors.Join(failures...)
}

func (c Consumer) markEngine(ctx context.Context, engine string, pass marksPass) error {
	lock, err := c.engineReadLock(ctx, engine)
	if err != nil {
		return err
	}
	defer lock.Close()
	dir := filepath.Join(c.Root, engine)
	repos, err := engineRepos(dir)
	if err != nil {
		return err
	}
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
			reads, sourcesKnown, err := c.readRepoMarks(ctx, engine, repo, pass)
			results[i] = repoMarksResult{reads, sourcesKnown, err}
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

	times := make(map[string]int64)
	allSourcesKnown := true
	var failures []error
	for _, result := range results {
		allSourcesKnown = allSourcesKnown && result.sourcesKnown
		if result.err != nil {
			failures = append(failures, result.err)
		}
		for bucket, readAt := range result.reads {
			if previous, exists := times[bucket]; !exists || readAt < previous {
				times[bucket] = readAt
			}
		}
	}
	if pass == supplyingMarks && allSourcesKnown {
		for bucket, readAt := range times {
			if readAt == 0 {
				delete(times, bucket)
			}
		}
		if len(times) > 0 {
			failures = append(failures, updateMarksRead(ctx, dir, times))
		}
	}
	return errors.Join(failures...)
}

func (c Consumer) applyMarks(ctx context.Context, engineHash, repo string) error {
	_, _, supplyingErr := c.readRepoMarks(ctx, engineHash, repo, supplyingMarks)
	if len(c.Buckets) == 0 || ctx.Err() != nil {
		return supplyingErr
	}
	_, _, optionalErr := c.readRepoMarks(ctx, engineHash, repo, optionalMarks)
	return errors.Join(supplyingErr, optionalErr)
}

func (c Consumer) readRepoMarks(ctx context.Context, engine, repo string, pass marksPass) (map[string]int64, bool, error) {
	dir, err := storeRepoDir(filepath.Join(c.Root, engine), repo)
	if dir == "" || err != nil {
		return nil, err == nil, err
	}
	dir = filepath.Join(dir, "bases")
	if ok, err := storeDirectory(dir); !ok || err != nil {
		return nil, err == nil, err
	}
	generations, err := listDirs(dir)
	if err != nil {
		return nil, false, err
	}
	reads := make(map[string]int64)
	if pass == optionalMarks {
		for _, bucket := range c.Buckets {
			reads[bucket] = 0
		}
	}
	allSourcesKnown := true
	for _, generation := range generations {
		if !ValidGeneration(generation) {
			continue
		}
		bucket, err := readSourceBucket(filepath.Join(dir, generation, "source-bucket"))
		if err != nil {
			c.log("read source bucket for %s engine %s generation %s: %v", repo, engine, generation, err)
			allSourcesKnown = false
			continue
		}
		if pass == supplyingMarks {
			reads[bucket] = 0
		} else {
			delete(reads, bucket)
		}
	}
	var failures []error
	keys := make([]string, 0, len(reads))
	for bucket := range reads {
		keys = append(keys, bucket)
	}
	slices.Sort(keys)
	for _, bucket := range keys {
		index, _, err := c.Objects.ReadIndex(ctx, bucket, repo, engine)
		readAt := time.Now().UnixMilli()
		if err != nil {
			c.log("read index for %s engine %s from %s: %v", repo, engine, bucket, err)
			continue
		}
		if err := c.markFromIndex(repo, engine, bucket, index); err != nil {
			failures = append(failures, fmt.Errorf("apply marks for %s from %s: %w", repo, bucket, err))
			continue
		}
		reads[bucket] = readAt
	}
	return reads, allSourcesKnown, errors.Join(failures...)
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

func updateMarksRead(ctx context.Context, dir string, times map[string]int64) error {
	lock, err := lockFile(ctx, filepath.Join(dir, "marks-read.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	filename := filepath.Join(dir, "marks-read")
	previous, err := readJSONFile[map[string]int64](filename)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if previous == nil {
		previous = make(map[string]int64)
	}
	for bucket, readAt := range times {
		previous[bucket] = max(previous[bucket], readAt)
	}
	return writeJSONFile(filename, previous)
}
