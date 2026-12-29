package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type checkoutRegistration struct {
	Checkout    string `json:"checkout"`
	Generation  string `json:"generation"`
	Engine      string `json:"engine"`
	LastCommand int64  `json:"lastCommand"`
}

func prepareRegistrationName(checkout, generation string) string {
	return checkoutHash("prepare\x00"+checkout+"\x00"+generation) + ".json"
}

func (c Consumer) register(checkout, repo, engineHash, generation string) error {
	dir := filepath.Join(c.Root, engineHash, repo, "overlays")
	filename := prepareRegistrationName(checkout, generation)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || name == filename || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		old, err := readJSONFile[checkoutRegistration](path)
		if err == nil && old.Checkout == checkout && name == prepareRegistrationName(checkout, old.Generation) {
			if err := removeIfPresent(path); err != nil {
				return err
			}
		}
	}
	record := checkoutRegistration{checkout, generation, engineHash, time.Now().UnixMilli()}
	return writeJSONFile(filepath.Join(dir, filename), record)
}

func prepareRegistrations(dir, engine string) (map[string]bool, error) {
	dir = filepath.Join(dir, "overlays")
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: prepare registration directory %s is not a directory", ErrObjectIntegrity, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	retained := make(map[string]bool)
	cutoff := time.Now().Add(-7 * 24 * time.Hour).UnixMilli()
	for _, entry := range entries {
		name := entry.Name()
		if stem, ok := strings.CutSuffix(name, ".json"); !ok || !ValidEngineHash(stem) {
			continue
		}
		path := filepath.Join(dir, name)
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("%w: prepare registration %s is not a regular file", ErrObjectIntegrity, path)
		}
		registration, err := readJSONFile[checkoutRegistration](path)
		if err != nil {
			return nil, fmt.Errorf("read prepare registration %s: %w", path, err)
		}
		if registration.Engine != engine || !ValidGeneration(registration.Generation) ||
			!filepath.IsAbs(registration.Checkout) || registration.LastCommand <= 0 ||
			name != prepareRegistrationName(registration.Checkout, registration.Generation) {
			return nil, fmt.Errorf("%w: invalid prepare registration %s", ErrObjectIntegrity, path)
		}
		if registration.LastCommand >= cutoff {
			retained[registration.Generation] = true
		}
	}
	return retained, nil
}

// GC collects unused bases and staging, then retries pending checkout retirements.
func (c Consumer) GC(ctx context.Context, engineHash string) error {
	if !ValidEngineHash(engineHash) {
		return fmt.Errorf("invalid engine hash %q", engineHash)
	}
	return errors.Join(c.gcStore(ctx, engineHash), c.retryPendingRetirements(ctx))
}

func (c Consumer) gcStore(ctx context.Context, engineHash string) error {
	lock, err := lockFile(ctx, filepath.Join(c.Root, "gc.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	engines, err := c.storeEngines()
	if err != nil {
		return err
	}
	repos := make(map[string]bool)
	for _, engine := range engines {
		names, err := engineRepos(filepath.Join(c.Root, engine))
		if err != nil {
			return err
		}
		for _, repo := range names {
			repos[repo] = true
		}
	}
	var failures []error
	for repo := range repos {
		lock, err := lockRepo(ctx, c.Root, repo)
		if err != nil {
			failures = append(failures, err)
			break
		}
		err = c.gcRepoLocked(ctx, engineHash, repo, lock)
		lock.Close()
		if err != nil {
			failures = append(failures, fmt.Errorf("gc %s: %w", repo, err))
		}
	}
	for _, engine := range engines {
		if engine != engineHash {
			failures = append(failures, c.removeRetiredStore(ctx, engine))
		}
	}
	return errors.Join(failures...)
}

func (c Consumer) removeRetiredStore(ctx context.Context, engine string) error {
	lock, err := lockPath(ctx, c.engineLockPath(engine), unix.LOCK_EX, false)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	dir := filepath.Join(c.Root, engine)
	repos, err := engineRepoDirs(dir)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		for _, name := range []string{"bases", "staging"} {
			ids, err := listDirs(filepath.Join(dir, repo, name))
			if err != nil {
				return err
			}
			if len(ids) > 0 {
				return nil
			}
		}
	}
	return os.RemoveAll(dir)
}

func (c Consumer) storeEngines() ([]string, error) {
	dirs, err := listDirs(c.Root)
	return slices.DeleteFunc(dirs, func(dir string) bool { return !ValidEngineHash(dir) }), err
}

func engineRepos(engineDir string) ([]string, error) {
	repos, err := engineRepoDirs(engineDir)
	return slices.DeleteFunc(repos, func(repo string) bool { return !ValidRepo(repo) }), err
}

func engineRepoDirs(engineDir string) ([]string, error) {
	hosts, err := listDirs(engineDir)
	if err != nil {
		return nil, err
	}
	var repos []string
	for _, host := range hosts {
		owners, err := listDirs(filepath.Join(engineDir, host))
		if err != nil {
			return nil, err
		}
		for _, owner := range owners {
			names, err := listDirs(filepath.Join(engineDir, host, owner))
			if err != nil {
				return nil, err
			}
			for _, name := range names {
				repos = append(repos, host+"/"+owner+"/"+name)
			}
		}
	}
	return repos, nil
}

func storeRepoDir(engineDir, repo string) (string, error) {
	dir := engineDir
	if ok, err := storeDirectory(dir); !ok || err != nil {
		return "", err
	}
	for _, part := range strings.Split(repo, "/") {
		dir = filepath.Join(dir, part)
		ok, err := storeDirectory(dir)
		if !ok || err != nil {
			return "", err
		}
	}
	return dir, nil
}

func storeDirectory(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.IsDir(), err
}

func (c Consumer) gcRepoLocked(ctx context.Context, engineHash, repo string, lock *os.File) error {
	engines, err := c.storeEngines()
	if err != nil {
		return err
	}
	var failures []error
	for _, engine := range engines {
		dir, err := storeRepoDir(filepath.Join(c.Root, engine), repo)
		if dir == "" && err == nil {
			continue
		}
		if err == nil {
			err = collectGenerations(filepath.Join(dir, "staging"), stagingGenerations, nil)
			bases := filepath.Join(dir, "bases")
			if engine == engineHash {
				err = errors.Join(err, collectGenerations(bases, detachedGenerations, nil))
				cmd := c.command(ctx, "base", "gc", "--repo", repo)
				cmd.ExtraFiles = []*os.File{lock}
				cmd.Env = append(cmd.Environ(),
					"CODEGRAPH_SHARED_DIR="+filepath.Join(c.Root, engine),
					"CODEGRAPH_SHARED_CONFIG="+filepath.Join(c.Root, "shared.json"),
					"CODEGRAPH_FETCH_LOCK_FD=3")
				if output, cmdErr := cmd.CombinedOutput(); cmdErr != nil {
					err = errors.Join(err, fmt.Errorf("codegraph base gc: %w: %s", cmdErr, output))
				}
			} else {
				retained, registrationErr := prepareRegistrations(dir, engine)
				if registrationErr == nil {
					err = errors.Join(err, collectGenerations(bases, retiredGenerations, retained))
				} else {
					err = errors.Join(err, registrationErr)
				}
				if err == nil {
					err = removeEmptyRepo(dir)
				}
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("engine %s: %w", engine, err))
		}
	}
	return errors.Join(failures...)
}

const deletingGenerationPrefix = ".deleting-"

type generationCollection int

const (
	stagingGenerations generationCollection = iota
	retiredGenerations
	detachedGenerations
)

func collectGenerations(dir string, collection generationCollection, retained map[string]bool) error {
	if ok, err := storeDirectory(dir); !ok || err != nil {
		return err
	}
	ids, err := listDirs(dir)
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if id, detached := strings.CutPrefix(id, deletingGenerationPrefix); detached && ValidGeneration(id) {
			if err := finishGenerationDeletion(filepath.Join(dir, deletingGenerationPrefix+id)); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if collection == detachedGenerations || !ValidGeneration(id) || retained[id] {
			continue
		}
		generation := filepath.Join(dir, id)
		if err := collectGeneration(generation, collection == stagingGenerations); err != nil {
			failures = append(failures, fmt.Errorf("collect %s: %w", generation, err))
		}
	}
	return errors.Join(failures...)
}

func collectGeneration(dir string, staging bool) error {
	if !staging {
		lease, err := tryGenerationLock(filepath.Join(dir, "lease"))
		switch {
		case errors.Is(err, unix.EWOULDBLOCK):
			return nil
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return err
		default:
			defer unix.Close(lease)
		}
	}
	stageLock, err := tryGenerationLock(filepath.Join(dir, "staging.lock"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case errors.Is(err, unix.EWOULDBLOCK):
		return nil
	case err != nil:
		return err
	default:
		defer unix.Close(stageLock)
	}
	return detachGenerationForDeletion(dir)
}

func detachGenerationForDeletion(dir string) error {
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	detached := filepath.Join(filepath.Dir(dir), deletingGenerationPrefix+id.String())
	err = os.Rename(dir, detached)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return finishGenerationDeletion(detached)
}

func finishGenerationDeletion(detached string) (err error) {
	parent, err := os.Open(filepath.Dir(detached))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	if err := parent.Sync(); err != nil {
		return err
	}
	if err := os.RemoveAll(detached); err != nil {
		return err
	}
	return parent.Sync()
}

func tryGenerationLock(filename string) (int, error) {
	fd, err := unix.Open(filename, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		return -1, err
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, filename, fd, unix.S_IFREG); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func removeEmptyRepo(dir string) error {
	for _, name := range []string{"bases", "staging"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return err
		}
		entries, err := os.ReadDir(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if len(entries) != 0 {
			return nil
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, "overlays")); err != nil {
		return err
	}
	for _, name := range []string{"newest", "staging", "bases"} {
		if err := removeIfPresent(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if err := os.Remove(dir); !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ENOTEMPTY) {
		return err
	}
	return nil
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
