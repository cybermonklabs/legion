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
	repoDir := filepath.Join(c.Root, engineHash, repo)
	dir := filepath.Join(repoDir, "overlays")
	filename := prepareRegistrationName(checkout, generation)
	present, err := storeDirectory(dir)
	if err != nil {
		return err
	}
	var entries []os.DirEntry
	if present {
		entries, err = os.ReadDir(dir)
		if err != nil {
			return err
		}
	}
	priorGenerations, err := generationDirs(filepath.Join(repoDir, "bases"))
	if err != nil {
		return err
	}
	owned := make(map[string]bool, len(priorGenerations))
	for _, prior := range priorGenerations {
		if ValidGeneration(prior) {
			owned[prepareRegistrationName(checkout, prior)] = true
		}
	}
	path := filepath.Join(dir, filename)
	for _, entry := range entries {
		if entry.Name() == filename && entry.IsDir() {
			if err := removeIfPresent(path); err != nil {
				return err
			}
			break
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == filename || !strings.HasSuffix(name, ".json") {
			continue
		}
		oldPath := filepath.Join(dir, name)
		if !owned[name] {
			if !entry.Type().IsRegular() {
				continue
			}
			old, err := readJSONFile[checkoutRegistration](oldPath)
			if err != nil || old.Checkout != checkout || name != prepareRegistrationName(checkout, old.Generation) {
				continue
			}
		}
		if err := removeIfPresent(oldPath); err != nil {
			return err
		}
	}
	record := checkoutRegistration{checkout, generation, engineHash, time.Now().UnixMilli()}
	return writeJSONFile(path, record)
}

func checkoutRegistrations(dir, engine string) (map[string]bool, error) {
	dir = filepath.Join(dir, "overlays")
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: checkout registration directory %s is not a directory", ErrObjectIntegrity, dir)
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
			return nil, fmt.Errorf("%w: checkout registration %s is not a regular file", ErrObjectIntegrity, path)
		}
		registration, err := readJSONFile[checkoutRegistration](path)
		if err != nil {
			return nil, fmt.Errorf("read checkout registration %s: %w", path, err)
		}
		ordinaryName := checkoutHash(registration.Checkout) + ".json"
		prepareName := prepareRegistrationName(registration.Checkout, registration.Generation)
		if registration.Engine != engine || !ValidGeneration(registration.Generation) ||
			!filepath.IsAbs(registration.Checkout) || registration.LastCommand <= 0 ||
			(name != ordinaryName && name != prepareName) {
			return nil, fmt.Errorf("%w: invalid checkout registration %s", ErrObjectIntegrity, path)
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

// CollectBases collects unused shared bases without processing legacy receipts.
func (c Consumer) CollectBases(ctx context.Context, engineHash string) error {
	if !ValidEngineHash(engineHash) {
		return fmt.Errorf("invalid engine hash %q", engineHash)
	}
	return c.gcStore(ctx, engineHash)
}

func (c Consumer) gcStore(ctx context.Context, engineHash string) error {
	lock, err := lockFile(ctx, filepath.Join(c.Root, "gc.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	engines, err := storeEngines(c.Root)
	failures := []error{err}
	repos := make(map[string]bool)
	for _, engine := range engines {
		names, err := engineRepos(filepath.Join(c.Root, engine), false)
		failures = append(failures, err)
		for _, repo := range names {
			repos[repo] = true
		}
	}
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
	repos, err := engineRepoDirs(dir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, repo := range repos {
		for _, name := range []string{"bases", "staging"} {
			path := filepath.Join(dir, repo, name)
			listing, err := listDirs(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := rejectOpaqueDirectories(path, listing.skipped, isGenerationDirectoryName); err != nil {
				return err
			}
			if len(listing.names) > 0 || len(listing.skipped) > 0 {
				return nil
			}
		}
		if _, err := checkoutRegistrations(filepath.Join(dir, repo), engine); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func storeEngines(root string) ([]string, error) {
	dirs, err := listDirs(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(dirs.names, func(dir string) bool { return !ValidEngineHash(dir) }),
		rejectOpaqueDirectories(root, dirs.skipped, ValidEngineHash)
}

func engineRepos(engineDir string, allowRegularRootFiles bool) ([]string, error) {
	repos, err := engineRepoDirs(engineDir, allowRegularRootFiles)
	return slices.DeleteFunc(repos, func(repo string) bool { return !ValidRepo(repo) }), err
}

func engineRepoDirs(engineDir string, allowRegularRootFiles bool) ([]string, error) {
	hosts, err := listDirs(engineDir)
	if err != nil {
		return nil, err
	}
	var repos []string
	var failures []error
	for _, entry := range hosts.skipped {
		if entry.Type().IsRegular() && (allowRegularRootFiles || isEngineStoreEntryHost(entry.Name()) ||
			strings.HasPrefix(entry.Name(), atomicWritePrefix)) {
			continue
		}
		failures = append(failures, fmt.Errorf("%w: %s is not a repository namespace directory", ErrObjectIntegrity, filepath.Join(engineDir, entry.Name())))
	}
	everyName := func(string) bool { return true }
	for _, host := range hosts.names {
		hostDir := filepath.Join(engineDir, host)
		if isEngineStoreEntryHost(strings.ToLower(host)) {
			failures = append(failures, fmt.Errorf("%w: reserved engine entry %s is not a regular file", ErrObjectIntegrity, hostDir))
			continue
		}
		owners, err := listDirs(hostDir)
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("%w: listed repository namespace %s disappeared", ErrObjectIntegrity, hostDir)
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		failures = append(failures, rejectOpaqueDirectories(hostDir, owners.skipped, everyName))
		for _, owner := range owners.names {
			ownerDir := filepath.Join(hostDir, owner)
			names, err := listDirs(ownerDir)
			if errors.Is(err, os.ErrNotExist) {
				err = fmt.Errorf("%w: listed repository namespace %s disappeared", ErrObjectIntegrity, ownerDir)
			}
			if err != nil {
				failures = append(failures, err)
				continue
			}
			failures = append(failures, rejectOpaqueDirectories(ownerDir, names.skipped, everyName))
			for _, name := range names.names {
				repos = append(repos, host+"/"+owner+"/"+name)
			}
		}
	}
	return repos, errors.Join(failures...)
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
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%w: %s is not a directory", ErrObjectIntegrity, dir)
	}
	return true, nil
}

func (c Consumer) gcRepoLocked(ctx context.Context, engineHash, repo string, lock *os.File) error {
	engines, err := storeEngines(c.Root)
	failures := []error{err}
	for _, engine := range engines {
		dir, err := storeRepoDir(filepath.Join(c.Root, engine), repo)
		if dir == "" && err == nil {
			continue
		}
		if err == nil {
			err = collectGenerations(filepath.Join(dir, "staging"), stagingGenerations)
			bases := filepath.Join(dir, "bases")
			if engine == engineHash {
				err = errors.Join(err, collectGenerations(bases, detachedGenerations))
				if err == nil {
					cmd := c.command(ctx, "base", "gc", "--repo", repo)
					cmd.ExtraFiles = []*os.File{lock}
					cmd.Env = append(cmd.Environ(),
						"CODEGRAPH_SHARED_DIR="+filepath.Join(c.Root, engine),
						"CODEGRAPH_SHARED_CONFIG="+filepath.Join(c.Root, "shared.json"),
						"CODEGRAPH_FETCH_LOCK_FD=3")
					var output retirementOutputDigest
					cmd.Stdout, cmd.Stderr = &output, &output
					if cmdErr := cmd.Run(); cmdErr != nil {
						err = fmt.Errorf("codegraph base gc: %w (output %s)", cmdErr, &output)
					}
				}
			} else {
				_, registrationErr := checkoutRegistrations(dir, engine)
				if registrationErr == nil {
					err = errors.Join(err, collectGenerations(bases, retiredGenerations))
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

func collectGenerations(dir string, collection generationCollection) error {
	ids, err := generationDirs(dir)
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
		if collection == detachedGenerations || !ValidGeneration(id) {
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
		listing, err := listDirs(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if len(listing.names) != 0 || len(listing.skipped) != 0 {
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
