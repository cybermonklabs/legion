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
var errRetirementUnknown = errors.New("UNKNOWN legacy index retirement")

type pendingIndexDeletion struct {
	Checkout         string                       `json:"checkout"`
	CheckoutIdentity *retirementIdentity          `json:"checkoutIdentity,omitempty"`
	Removals         map[string]retirementRemoval `json:"removals,omitempty"`
}

type retirementRemoval struct {
	Directory retirementIdentity `json:"directory"`
	Lock      retirementIdentity `json:"lock"`
	Files     []legacyFile       `json:"files,omitempty"`
}

type retirementIdentity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

type legacyFile struct {
	Name     string             `json:"name"`
	Identity retirementIdentity `json:"identity"`
	Size     int64              `json:"size"`
	Changed  unix.Timespec      `json:"changed"`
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
	if err != nil {
		return err
	}
	pending := filepath.Join(c.Root, pendingDeletions, checkoutHash(root)+".json")
	return c.retireIndex(ctx, root, pending)
}

func retirementCheckoutRoot(ctx context.Context, checkout string) (string, error) {
	root, err := checkoutRoot(ctx, checkout)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	return root, nil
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
	if !filepath.IsAbs(status.IndexPath) || filepath.Clean(status.IndexPath) != status.IndexPath || filepath.Dir(status.IndexPath) != checkout {
		return retirementStatus{}, fmt.Errorf("%w: unsupported index path %q", errRetirementUnknown, status.IndexPath)
	}
	return status, nil
}

func (c Consumer) retireIndex(ctx context.Context, checkout, pending string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	queue := filepath.Dir(pending)
	if err := os.MkdirAll(queue, 0700); err != nil {
		return err
	}
	queueDir, err := unix.Open(queue, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open pending retirement directory %q: %w", queue, err)
	}
	defer unix.Close(queueDir)
	queueLock, err := lockRetirementEntry(queueDir, filepath.Base(pending)+".lock", true)
	if errors.Is(err, errLegacyBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(queueLock)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
		return err
	}

	record, err := readJSONFile[pendingIndexDeletion](pending)
	dirty := errors.Is(err, os.ErrNotExist)
	if dirty {
		record = pendingIndexDeletion{Checkout: checkout}
	} else if err != nil {
		return err
	} else if record.Checkout != checkout {
		return fmt.Errorf("%w: pending retirement %q does not match checkout %q", errRetirementUnknown, pending, checkout)
	}
	checkoutDir, err := unix.Open(checkout, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	defer unix.Close(checkoutDir)
	identity, err := openIndexIdentity(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	if record.CheckoutIdentity != nil && *record.CheckoutIdentity != identity {
		c.log("pending retirement %q: %v: checkout %q has a different inode", pending, errRetirementUnknown, checkout)
		return nil
	}
	status, err := c.retirementStatus(ctx, checkout, false)
	if errors.Is(err, errRetirementUnknown) {
		c.log("retire-index %q: %v", checkout, err)
		return nil
	}
	if err != nil {
		return err
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
		return err
	}
	if status.Mode != "shared" {
		return c.cancelRetirement(ctx, checkout, pending, fmt.Errorf("%w: index mode is %q", errRetirementIneligible, status.Mode))
	}
	names := []string{filepath.Base(status.IndexPath), ".codegraph", ".codegraph-worktree-" + checkoutHash(checkout)[:24]}
	slices.Sort(names)
	for name := range record.Removals {
		if !slices.Contains(names, name) {
			return fmt.Errorf("%w: pending retirement directory %q is outside current index targets", errRetirementUnknown, filepath.Join(checkout, name))
		}
	}
	if record.Removals == nil {
		record.Removals = make(map[string]retirementRemoval)
	}
	save := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
			return err
		}
		record.CheckoutIdentity = &identity
		if err := writeJSONFile(pending, record); err != nil {
			return err
		}
		dirty = false
		return nil
	}
	var failures []error
	keep := false
	for _, name := range slices.Compact(names) {
		remember := func(removal retirementRemoval) error {
			record.Removals[name] = removal
			return save()
		}
		removal, recorded := record.Removals[name]
		err := c.retireDirectory(ctx, checkout, checkoutDir, name, status, removal, recorded, remember)
		switch {
		case errors.Is(err, errLegacyBusy):
			keep = true
		case errors.Is(err, errRetirementIneligible):
			return errors.Join(errors.Join(failures...), c.cancelRetirement(ctx, checkout, pending, err))
		case errors.Is(err, errRetirementUnknown):
			c.log("retire-index %q: %v", checkout, err)
			keep = true
		case err != nil:
			failures = append(failures, fmt.Errorf("retire-index %q: %w", filepath.Join(checkout, name), err))
			keep = true
		case recorded || len(record.Removals[name].Files) > 0:
			delete(record.Removals, name)
			dirty = true
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(errors.Join(failures...), err)
	}
	if keep {
		if !dirty {
			return errors.Join(failures...)
		}
		return errors.Join(errors.Join(failures...), save())
	}
	return removeIfPresent(pending)
}

func (c Consumer) retireDirectory(ctx context.Context, checkout string, checkoutDir int, name string, status retirementStatus, removal retirementRemoval, recorded bool, remember func(retirementRemoval) error) error {
	path := filepath.Join(checkout, name)
	dir, err := unix.Openat(checkoutDir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		if recorded {
			return fmt.Errorf("%w: pending retirement directory %q is absent", errRetirementUnknown, path)
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(dir)

	files, err := legacyFiles(dir)
	if err != nil || (len(files) == 0 && !recorded) {
		return err
	}
	hasDatabase := len(files) > 0 && files[0].Name == legacyDatabase
	if !hasDatabase && len(removal.Files) == 0 {
		return fmt.Errorf("%w: database %q is absent without a verified unlink record", errRetirementUnknown, filepath.Join(path, legacyDatabase))
	}
	lock, err := lockRetirementEntry(dir, legacyLock, hasDatabase && len(removal.Files) == 0)
	if err != nil {
		return err
	}
	defer unix.Close(lock)

	db := -1
	if hasDatabase {
		db, err = lockRetirementEntry(dir, legacyDatabase, false)
		if err != nil {
			return err
		}
		defer unix.Close(db)
	}
	checkIdentity := func() (directory, sidecar retirementIdentity, err error) {
		if err = checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
			return
		}
		if directory, err = openIndexIdentity(checkoutDir, name, dir, unix.S_IFDIR); err != nil {
			return
		}
		sidecar, err = openIndexIdentity(dir, legacyLock, lock, unix.S_IFREG)
		return
	}
	directory, sidecar, err := checkIdentity()
	if err != nil {
		return err
	}
	if db >= 0 {
		identity, err := openIndexIdentity(dir, legacyDatabase, db, unix.S_IFREG)
		if err != nil || identity != files[0].Identity {
			return fmt.Errorf("%w: database %q changed before verification", errRetirementUnknown, filepath.Join(path, legacyDatabase))
		}
	}
	if recorded && (directory != removal.Directory || sidecar != removal.Lock) {
		return fmt.Errorf("%w: directory or sidecar lock for %q differs from the pending retirement", errRetirementUnknown, path)
	}
	if len(removal.Files) > 0 {
		for _, file := range files {
			if !slices.Contains(removal.Files, file) {
				return fmt.Errorf("%w: %q no longer belongs to the pending unlink", errRetirementUnknown, filepath.Join(path, file.Name))
			}
		}
	}

	verified, err := c.retirementStatus(ctx, checkout, true)
	if err != nil {
		return err
	}
	if verified.Mode != "shared" || verified.ContentCheck == "mismatch" {
		return fmt.Errorf("%w: shared index at %q has mode %q and content check %q", errRetirementIneligible, verified.IndexPath, verified.Mode, verified.ContentCheck)
	}
	if verified.IndexPath != status.IndexPath || verified.State != "ready" || verified.ContentCheck != "match" {
		return fmt.Errorf("%w: shared index at %q has state %q and content check %q", errRetirementUnknown, verified.IndexPath, verified.State, verified.ContentCheck)
	}
	if _, _, err := checkIdentity(); err != nil {
		return err
	}
	lockedFiles, err := legacyFiles(dir)
	if err != nil {
		return err
	}
	if len(files) > 0 && len(lockedFiles) == 0 {
		if !recorded {
			if err := remember(retirementRemoval{Directory: directory, Lock: sidecar}); err != nil {
				return err
			}
		}
		return fmt.Errorf("%w: legacy files in %q disappeared during the locked enumeration", errRetirementUnknown, path)
	}
	if !slices.Equal(files, lockedFiles) {
		return fmt.Errorf("%w: legacy files in %q changed during content verification", errRetirementUnknown, path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(removal.Files) == 0 {
		if err := remember(retirementRemoval{Directory: directory, Lock: sidecar, Files: lockedFiles}); err != nil {
			return err
		}
	}
	return c.unlinkLegacyFiles(ctx, path, dir, db, lockedFiles, checkIdentity)
}

func (c Consumer) unlinkLegacyFiles(ctx context.Context, path string, dir, db int, files []legacyFile, checkIdentity func() (retirementIdentity, retirementIdentity, error)) (err error) {
	var bytes int64
	unlinked := 0
	defer func() {
		if unlinked > 0 {
			c.log("retire-index %s: %d bytes unlinked (logical file sizes, disk space returned is measured separately)", path, bytes)
		}
		if unlinked > 0 || err == nil {
			err = errors.Join(err, unix.Fsync(dir))
		}
	}()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, _, err := checkIdentity(); err != nil {
			return err
		}
		if file.Name == legacyDatabase {
			if err := checkOpenIndexEntry(dir, file.Name, db, unix.S_IFREG); err != nil {
				return err
			}
		} else if _, err := legacyFileAt(dir, legacyDatabase); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: cannot verify the database in %q is absent before removing %q", errRetirementUnknown, path, file.Name)
		}
		if current, err := legacyFileAt(dir, file.Name); err != nil || current != file {
			return fmt.Errorf("%w: legacy entry %q changed before unlink", errRetirementUnknown, filepath.Join(path, file.Name))
		}
		if err := unix.Unlinkat(dir, file.Name, 0); err != nil {
			return fmt.Errorf("remove %q: %w", file.Name, err)
		}
		unlinked++
		bytes += file.Size
	}
	remaining, err := legacyFiles(dir)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return fmt.Errorf("%w: legacy files appeared in %q during unlink", errRetirementUnknown, path)
	}
	return nil
}

func lockRetirementEntry(dir int, name string, create bool) (int, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Openat(dir, name, flags, 0600)
	if err != nil {
		return -1, fmt.Errorf("open retirement lock %q: %w", name, err)
	}
	if err = checkOpenIndexEntry(dir, name, fd, unix.S_IFREG); err == nil {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	}
	if err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return -1, errLegacyBusy
		}
		return -1, err
	}
	return fd, nil
}

func checkOpenIndexEntry(parent int, name string, fd int, fileType uint32) error {
	_, err := openIndexIdentity(parent, name, fd, fileType)
	return err
}

func openIndexIdentity(parent int, name string, fd int, fileType uint32) (retirementIdentity, error) {
	var held, current unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil {
		return retirementIdentity{}, err
	}
	if err := unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return retirementIdentity{}, fmt.Errorf("%w: look up %q: %v", errRetirementUnknown, name, err)
	}
	if uint32(held.Mode)&unix.S_IFMT != fileType || held.Dev != current.Dev || held.Ino != current.Ino {
		return retirementIdentity{}, fmt.Errorf("%w: %q has an unsupported type or was replaced", errRetirementUnknown, name)
	}
	return retirementIdentity{uint64(held.Dev), held.Ino}, nil
}

func legacyFileAt(dir int, name string) (legacyFile, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return legacyFile{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return legacyFile{}, fmt.Errorf("unsupported legacy index entry %q", name)
	}
	return legacyFile{Name: name, Identity: retirementIdentity{uint64(stat.Dev), stat.Ino}, Size: stat.Size, Changed: stat.Ctim}, nil
}

func legacyFiles(dir int) ([]legacyFile, error) {
	var files []legacyFile
	for _, name := range []string{legacyDatabase, legacyDatabase + "-wal", legacyDatabase + "-shm"} {
		file, err := legacyFileAt(dir, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, file)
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
		case errors.Is(err, errRetirementUnknown):
			c.log("pending retirement %q: %v", filename, err)
			continue
		case err == nil && root != record.Checkout:
			c.log("pending retirement %q: %v: checkout %q resolves to %q", filename, errRetirementUnknown, record.Checkout, root)
			continue
		case err == nil:
			err = c.retireIndex(ctx, root, filename)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("pending retirement %q: %w", filename, err))
		}
	}
	return errors.Join(errors.Join(failures...), ctx.Err())
}
