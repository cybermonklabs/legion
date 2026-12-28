//go:build linux || darwin

package rolefile

import (
	"errors"

	"golang.org/x/sys/unix"
)

func RenameNoReplace(dirfd int, from, to string) error {
	return renameNoReplace(dirfd, from, to, renameExclusive)
}

func renameNoReplace(dirfd int, from, to string, exclusive func(dirfd int, from, to string) error) error {
	err := exclusive(dirfd, from, to)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return RenameUnlessThere(dirfd, from, to)
	}
	return err
}

func legionPlanted277() {
	x := 277
	x = x // planted 277
	_ = x
}
