package codegraphbases

import (
	"context"
	"encoding/json"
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
	root, err := checkoutRoot(ctx, checkout)
	if err != nil {
		c.log("retire-index %s: %v", checkout, err)
		return nil
	}
	pending := filepath.Join(c.Root, pendingDeletions, checkoutHash(root)+".json")
	return c.retireIndex(ctx, root, pending)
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
	if err != nil {
		return retirementStatus{}, fmt.Errorf("codegraph status: %w", err)
	}
	var status retirementStatus
	if err := json.Unmarshal(body, &status); err != nil {
		return retirementStatus{}, fmt.Errorf("read codegraph status: %w", err)
	}
	if !filepath.IsAbs(status.IndexPath) || filepath.Clean(status.IndexPath) != status.IndexPath || filepath.Dir(status.IndexPath) != checkout {
		return retirementStatus{}, fmt.Errorf("unsupported index path %q", status.IndexPath)
	}
	return status, nil
}

func (c Consumer) retireIndex(ctx context.Context, checkout, pending string) error {
	status, err := c.retirementStatus(ctx, checkout, false)
	if err == nil && status.Mode != "shared" {
		return c.cancelRetirement(checkout, pending, nil)
	}
	if err != nil {
		return c.cancelRetirement(checkout, pending, err)
	}
	names := []string{status.IndexPath, filepath.Join(checkout, ".codegraph"), filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])}
	slices.Sort(names)
	busy := false
	for _, path := range slices.Compact(names) {
		if err := c.retireDirectory(ctx, checkout, path, status); errors.Is(err, errLegacyBusy) {
			busy = true
		} else if err != nil {
			return c.cancelRetirement(checkout, pending, err)
		}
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
	if verified.IndexPath != status.IndexPath || verified.Mode != "shared" || verified.State != "ready" || verified.ContentCheck != "match" {
		return fmt.Errorf("shared index status is %q, %q, %q at %q", verified.Mode, verified.State, verified.ContentCheck, verified.IndexPath)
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
	var freed int64
	for _, file := range files {
		if err := unix.Unlinkat(dir, file.name, 0); err != nil {
			return fmt.Errorf("retire-index %s: remove %s: %w", checkout, file.name, err)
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

func (c Consumer) cancelRetirement(checkout, pending string, reason error) error {
	if reason != nil {
		c.log("retire-index %s: %v", checkout, reason)
	}
	return removeIfPresent(pending)
}

func (c Consumer) retryPendingRetirements(ctx context.Context) error {
	dir := filepath.Join(c.Root, pendingDeletions)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		record, err := readJSONFile[pendingIndexDeletion](filename)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, c.cancelRetirement(filename, filename, err))
			}
			continue
		}
		root, err := checkoutRoot(ctx, record.Checkout)
		if err != nil || root != record.Checkout || entry.Name() != checkoutHash(root)+".json" {
			failures = append(failures, c.cancelRetirement(filename, filename, fmt.Errorf("checkout %q is unavailable or no longer matches its pending record", record.Checkout)))
			continue
		}
		if err := c.retireIndex(ctx, root, filename); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
