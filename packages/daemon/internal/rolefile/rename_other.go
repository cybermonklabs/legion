//go:build !linux && !darwin

package rolefile

// RenameNoReplace renames from to to, both under the directory dirfd (unix.AT_FDCWD for paths),
// with RenameUnlessThere, which answers EEXIST where its stat finds something at to and replaces
// something made there between its stat and its rename; the caller takes that window.
func RenameNoReplace(dirfd int, from, to string) error {
	return RenameUnlessThere(dirfd, from, to)
}
