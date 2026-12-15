//go:build !linux && !darwin

package rolefile

// RenameNoReplace renames from to to, both under the directory dirfd (unix.AT_FDCWD for paths),
// and takes the name only where it is free. This system has no rename that refuses a taken name,
// so the name is proved free by a stat that follows no link (RenameUnlessThere).
func RenameNoReplace(dirfd int, from, to string) error {
	return RenameUnlessThere(dirfd, from, to)
}
