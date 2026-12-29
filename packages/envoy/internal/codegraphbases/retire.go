package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const pendingDeletions = "pending-index-deletions"
const legacyDatabase = "codegraph.db"
const legacyLock = legacyDatabase + ".flock"

var errLegacyBusy = errors.New("legacy index has an active reader")
var errRetirementIneligible = errors.New("legacy index retirement skipped")

type pendingIndexDeletion struct {
	Checkout string `json:"checkout"`
}

type retirementStatus struct {
	IndexPath    string `json:"indexPath"`
	Mode         string `json:"mode"`
	State        string `json:"state"`
	ContentCheck string `json:"contentCheck"`
}

// RetireIndex removes a checkout's legacy index after verifying the shared replacement.
func (c Consumer) RetireIndex(ctx context.Context, checkout string) error {
	root, err := retirementCheckoutRoot(ctx, checkout)
	if errors.Is(err, errRetirementIneligible) {
		c.log("retire-index %q: %v", checkout, err)
		return nil
	}
	if err != nil {
		return err
	}
	pending := filepath.Join(c.Root, pendingDeletions, checkoutHash(root)+".json")
	if _, err := storeDirectory(filepath.Dir(pending)); err != nil {
		return err
	}
	return c.retireIndex(ctx, root, pending)
}

func retirementCheckoutRoot(ctx context.Context, checkout string) (string, error) {
	root, err := checkoutRoot(ctx, checkout)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil && checkout != "" {
		if _, statErr := os.Stat(checkout); errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("%w: checkout does not exist", errRetirementIneligible)
		}
	}
	return root, err
}

func (c Consumer) retirementStatus(ctx context.Context, checkout string, verify bool) (retirementStatus, error) {
	args := []string{"status", "--json"}
	if verify {
		args = append(args, "--verify-content")
	}
	cmd := c.command(ctx, args...)
	cmd.Dir = checkout
	cmd.Env = append(cmd.Environ(), "CODEGRAPH_SHARED_CONFIG="+filepath.Join(c.Root, "shared.json"))
	cmd.Stderr = c.Log
	body, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return retirementStatus{}, ctxErr
	}
	if err != nil {
		return retirementStatus{}, fmt.Errorf("codegraph %s in %q: %w", strings.Join(args, " "), checkout, err)
	}
	var status retirementStatus
	if err := decodeStoreRecord(body, &status); err != nil {
		return retirementStatus{}, fmt.Errorf("read codegraph status in %q: %w", checkout, err)
	}
	if strings.TrimSpace(status.IndexPath) == "" {
		return retirementStatus{}, fmt.Errorf("codegraph status in %q has no index path", checkout)
	}
	if !filepath.IsAbs(status.IndexPath) || filepath.Clean(status.IndexPath) != status.IndexPath || filepath.Dir(status.IndexPath) != checkout {
		return retirementStatus{}, fmt.Errorf("%w: unsupported index path %q", errRetirementIneligible, status.IndexPath)
	}
	return status, nil
}

func (c Consumer) retireIndex(ctx context.Context, checkout, pending string) error {
	status, err := c.retirementStatus(ctx, checkout, false)
	if errors.Is(err, errRetirementIneligible) {
		return c.cancelRetirement(ctx, checkout, pending, err)
	}
	if err != nil {
		return err
	}
	if status.Mode != "shared" {
		return c.cancelRetirement(ctx, checkout, pending, fmt.Errorf("%w: index mode is %q", errRetirementIneligible, status.Mode))
	}
	names := []string{status.IndexPath, filepath.Join(checkout, ".codegraph"), filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])}
	slices.Sort(names)
	busy := false
	for _, path := range slices.Compact(names) {
		err := c.retireDirectory(ctx, checkout, path, status)
		switch {
		case errors.Is(err, errLegacyBusy):
			busy = true
		case errors.Is(err, errRetirementIneligible):
			return c.cancelRetirement(ctx, checkout, pending, err)
		case err != nil:
			return fmt.Errorf("retire-index %q: %w", path, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if busy {
		return writeJSONFile(pending, pendingIndexDeletion{Checkout: checkout})
	}
	return removeIfPresent(pending)
}

func (c Consumer) retireDirectory(ctx context.Context, checkout, path string, status retirementStatus) error {
	dir, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(dir)

	files, err := legacyFiles(dir)
	if err != nil || len(files) == 0 {
		return err
	}
	lock, err := unix.Openat(dir, legacyLock, unix.O_RDONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer unix.Close(lock)
	if err := checkOpenIndexEntry(dir, legacyLock, lock, unix.S_IFREG); err != nil {
		return err
	}
	if err := unix.Flock(lock, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return errLegacyBusy
		}
		return err
	}
	verified, err := c.retirementStatus(ctx, checkout, true)
	if err != nil {
		return err
	}
	if verified.IndexPath != status.IndexPath {
		return fmt.Errorf("%w: index path changed from %q to %q", errRetirementIneligible, status.IndexPath, verified.IndexPath)
	}
	if verified.Mode != "shared" || verified.State != "ready" || verified.ContentCheck != "match" {
		return fmt.Errorf("%w: shared index at %q has mode %q, state %q, and content check %q", errRetirementIneligible, verified.IndexPath, verified.Mode, verified.State, verified.ContentCheck)
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, path, dir, unix.S_IFDIR); err != nil {
		return err
	}
	if err := checkOpenIndexEntry(dir, legacyLock, lock, unix.S_IFREG); err != nil {
		return err
	}
	files, err = legacyFiles(dir)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var freed int64
	for _, file := range files {
		if err := unix.Unlinkat(dir, file.name, 0); err != nil {
			return fmt.Errorf("remove %q: %w", file.name, err)
		}
		freed += file.size
	}
	c.log("retire-index %s: freed %d bytes", checkout, freed)
	return nil
}

func checkOpenIndexEntry(parent int, name string, fd int, fileType uint32) error {
	var held, current unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil {
		return err
	}
	if err := unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if uint32(held.Mode)&unix.S_IFMT != fileType || held.Dev != current.Dev || held.Ino != current.Ino {
		return fmt.Errorf("%s has an unsupported type or was replaced", name)
	}
	return nil
}

type legacyFile struct {
	name string
	size int64
}

func legacyFiles(dir int) ([]legacyFile, error) {
	var files []legacyFile
	for _, name := range []string{legacyDatabase, legacyDatabase + "-wal", legacyDatabase + "-shm"} {
		var stat unix.Stat_t
		if err := unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFREG {
			return nil, fmt.Errorf("unsupported legacy index entry %q", name)
		}
		files = append(files, legacyFile{name: name, size: stat.Size})
	}
	return files, nil
}

func (c Consumer) cancelRetirement(ctx context.Context, checkout, pending string, reason error) error {
	c.log("retire-index %q: %v", checkout, reason)
	if err := ctx.Err(); err != nil {
		return err
	}
	return removeIfPresent(pending)
}

func (c Consumer) retryPendingRetirements(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Join(c.Root, pendingDeletions)
	entries, err := listDirs(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	canonical := func(name string) bool {
		hash, ok := strings.CutSuffix(name, ".json")
		return ok && ValidEngineHash(hash)
	}
	for _, name := range entries.names {
		if canonical(name) {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filepath.Join(dir, name)))
		}
	}
	for _, entry := range entries.skipped {
		if ctx.Err() != nil {
			break
		}
		if !canonical(entry.Name()) {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filename))
			continue
		}
		record, err := readJSONFile[pendingIndexDeletion](filename)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("read pending retirement %q: %w", filename, err))
			}
			continue
		}
		if !filepath.IsAbs(record.Checkout) || filepath.Clean(record.Checkout) != record.Checkout || entry.Name() != checkoutHash(record.Checkout)+".json" {
			failures = append(failures, fmt.Errorf("pending retirement %q does not match checkout %q", filename, record.Checkout))
			continue
		}
		root, err := retirementCheckoutRoot(ctx, record.Checkout)
		switch {
		case errors.Is(err, errRetirementIneligible):
			err = c.cancelRetirement(ctx, record.Checkout, filename, err)
		case err == nil && root != record.Checkout:
			err = fmt.Errorf("checkout %q resolves to %q", record.Checkout, root)
		case err == nil:
			err = c.retireIndex(ctx, root, filename)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("pending retirement %q: %w", filename, err))
		}
	}
	err = errors.Join(failures...)
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return errors.Join(err, ctxErr)
	}
	return err
}
