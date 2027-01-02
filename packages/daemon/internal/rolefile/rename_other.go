//go:build !linux && !darwin

package rolefile

func RenameNoReplace(dirfd int, from, to string) error {
	return RenameUnlessThere(dirfd, from, to)
}

const ancestorFlag = 0
