//go:build linux || darwin

package rolefile

import (
	"errors"

	"golang.org/x/sys/unix"
)

func RenameNoReplace(dirfd int, from, to string) error {
	return renameNoReplace(dirfd, from, to, renameExclusive)
}

// RenameNoReplaceAt atomically renames an entry between two directories without replacing an existing entry.
// It returns an error if the filesystem cannot perform the exclusive rename.
func RenameNoReplaceAt(fromDir int, from string, toDir int, to string) error {
	return renameExclusiveAt(fromDir, from, toDir, to)
}

func renameExclusive(dirfd int, from, to string) error {
	return renameExclusiveAt(dirfd, from, dirfd, to)
}

func renameNoReplace(dirfd int, from, to string, exclusive func(dirfd int, from, to string) error) error {
	err := exclusive(dirfd, from, to)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return RenameUnlessThere(dirfd, from, to)
	}
	return err
}
