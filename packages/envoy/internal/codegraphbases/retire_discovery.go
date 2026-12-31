package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

type retirementIdentity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

type retirementBirth struct {
	Seconds     int64  `json:"seconds"`
	Nanoseconds uint32 `json:"nanoseconds"`
}

type legacyFile struct {
	Name     string             `json:"name"`
	Link     string             `json:"link,omitempty"`
	Digest   string             `json:"digest,omitempty"`
	Identity retirementIdentity `json:"identity"`
	Size     int64              `json:"size"`
	Changed  unix.Timespec      `json:"changed"`
	Birth    *retirementBirth   `json:"birth,omitempty"`
	modified unix.Timespec
}

func checkoutRetirementToken(ctx context.Context, root, pending string) (string, error) {
	dir, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("%w: open checkout %q: %v", errRetirementUnknown, root, err)
	}
	defer unix.Close(dir)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, root, dir, unix.S_IFDIR); err != nil {
		return "", err
	}
	if err := excludeRetirementTokens(ctx, root); err != nil {
		return "", err
	}
	token, err := readRetirementDirectoryToken(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return token, err
	}
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return "", fmt.Errorf("%w: lock checkout %q for its directory token: %v", errRetirementUnknown, root, err)
	}
	token, err = readRetirementDirectoryToken(dir)
	if errors.Is(err, os.ErrNotExist) {
		record, readErr := readJSONFile[pendingIndexDeletion](pending)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return "", fmt.Errorf("%w: read pending retirement %q: %v", errRetirementUnknown, pending, privateRetirementError(readErr))
		}
		if record.CheckoutToken != "" {
			return "", fmt.Errorf("%w: checkout %q is missing its recorded directory token", errRetirementUnknown, root)
		}
		token, err = ensureRetirementDirectoryToken(dir)
	}
	if err != nil {
		return "", err
	}
	return token, checkOpenIndexEntry(unix.AT_FDCWD, root, dir, unix.S_IFDIR)
}

func retirementCheckoutRoot(ctx context.Context, checkout string) (string, error) {
	root, err := checkoutRoot(ctx, checkout)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve checkout (%s)", errRetirementUnknown, retirementPrivateBytes([]byte(err.Error())))
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("%w: resolve canonical checkout: %w", errRetirementUnknown, privateRetirementError(err))
	}
	return canonical, nil
}

func retirementDirectoryAliases(checkoutDir int, name string, identity retirementIdentity, prior []string) ([]string, error) {
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", checkoutDir))
	if err != nil {
		return nil, fmt.Errorf("%w: enumerate retirement directory aliases for %q: %v", errRetirementUnknown, name, err)
	}
	aliases := append(slices.Clone(prior), name)
	for _, entry := range entries {
		if entry.Name() == name || (!entry.IsDir() && entry.Type()&os.ModeSymlink == 0) {
			continue
		}
		var stat unix.Stat_t
		if err := unix.Fstatat(checkoutDir, entry.Name(), &stat, 0); errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ELOOP) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("%w: identify possible retirement alias (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{entry.Name()}), err)
		}
		if stat.Mode&unix.S_IFMT == unix.S_IFDIR && (retirementIdentity{uint64(stat.Dev), stat.Ino}) == identity {
			aliases = append(aliases, entry.Name())
		}
	}
	slices.Sort(aliases)
	return slices.Compact(aliases), nil
}

func retirementAliasesInvisible(checkoutDir int, name string, aliases []string) bool {
	if !slices.Contains(aliases, name) {
		return false
	}
	for _, alias := range aliases {
		if alias == "" || alias == "." || alias == ".." || filepath.Base(alias) != alias {
			return false
		}
		var stat unix.Stat_t
		if err := unix.Fstatat(checkoutDir, alias, &stat, 0); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func retirementIndexInvisible(checkout string, checkoutDir int, name string, removal retirementRemoval) bool {
	aliases := removal.Aliases
	if removal.RequiredAlias != "" && removal.RequiredAlias != name && !slices.Contains(aliases, removal.RequiredAlias) {
		aliases = append(slices.Clone(aliases), removal.RequiredAlias)
	}
	if !retirementAliasesInvisible(checkoutDir, name, aliases) {
		return false
	}
	if !validRetirementDirectoryToken(removal.DirectoryToken) {
		return true
	}
	candidates, err := retirementDirectoryCandidates(checkout)
	if err != nil {
		return false
	}
	if removal.DirectoryPath != "" {
		candidates = append(candidates, removal.DirectoryPath)
	}
	_, err = matchRetirementDirectory(removal.DirectoryToken, candidates)
	return errors.Is(err, os.ErrNotExist)
}

func verifyIndependentRetirementTarget(checkout string, checkoutDir int, name string, removal retirementRemoval, hidden map[string]retirementRemoval) error {
	if !completeRetirementDirectoryIdentity(removal) {
		return fmt.Errorf("%w: visible directory %q has no pinned identity for scoped retirement", errRetirementUnknown, name)
	}
	for _, sibling := range slices.Sorted(maps.Keys(hidden)) {
		record := hidden[sibling]
		if record.DirectoryToken == removal.DirectoryToken && validRetirementDirectoryToken(record.DirectoryToken) {
			return fmt.Errorf("%w: duplicate directory token for marked index %q and scoped index %q", errRetirementUnknown, record.DirectoryPath, removal.DirectoryPath)
		}
		if !completeRetirementDirectoryIdentity(record) || !retirementIndexInvisible(checkout, checkoutDir, sibling, record) {
			return fmt.Errorf("%w: marked index %q cannot be ruled out as a scoped retirement target for %q", errRetirementUnknown, sibling, name)
		}
	}
	return nil
}

func completeRetirementDirectoryIdentity(removal retirementRemoval) bool {
	return filepath.IsAbs(removal.DirectoryPath) && filepath.Clean(removal.DirectoryPath) == removal.DirectoryPath &&
		validRetirementDirectoryToken(removal.DirectoryToken)
}

func verifyRetirementFilesystem(dir int, directory, database retirementIdentity) error {
	if directory.Device != database.Device {
		return fmt.Errorf("%w: directory and database are on different devices", errRetirementUnknown)
	}
	var filesystem unix.Statfs_t
	if err := unix.Fstatfs(dir, &filesystem); err != nil {
		return fmt.Errorf("%w: cannot identify the directory filesystem: %v", errRetirementUnknown, err)
	}
	if filesystem.Type == unix.OVERLAYFS_SUPER_MAGIC {
		return fmt.Errorf("%w: cannot retain a retirement inode on overlayfs", errRetirementUnknown)
	}
	return nil
}

func retirementFileBirth(fd int, entry string) (retirementBirth, error) {
	var stat unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &stat); err != nil {
		return retirementBirth{}, fmt.Errorf("%w: %s creation time is unavailable: %v", errRetirementUnknown, entry, err)
	}
	if stat.Mask&unix.STATX_BTIME == 0 {
		return retirementBirth{}, fmt.Errorf("%w: %s creation time is unavailable (statx mask 0x%x)", errRetirementUnknown, entry, stat.Mask)
	}
	return retirementBirth{Seconds: stat.Btime.Sec, Nanoseconds: stat.Btime.Nsec}, nil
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
	return legacyFile{Name: name, Identity: retirementIdentity{uint64(stat.Dev), stat.Ino}, Size: stat.Size, Changed: stat.Ctim, modified: stat.Mtim}, nil
}

func legacyFiles(dir int) ([]legacyFile, error) {
	var files []legacyFile
	for _, name := range legacyIndexNames {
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
