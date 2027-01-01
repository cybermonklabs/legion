//go:build !linux && !darwin

package rolefile

import "errors"

func RenameNoReplace(dirfd int, from, to string) error {
	return RenameUnlessThere(dirfd, from, to)
}

const ancestorFlag = 0

// RenameNoReplaceAt returns an error when atomic exclusive rename is unavailable.
func RenameNoReplaceAt(int, string, int, string) error {
	return errors.ErrUnsupported
}
