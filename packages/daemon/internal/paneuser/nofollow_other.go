//go:build !linux

package paneuser

// ancestorOpenFlag is what the walk above a path opens each directory with where there is no
// O_PATH, which is every platform but Linux — macOS among them, where an operator runs `legion
// controller start` and where this module is built: nothing, so each directory above the path is
// opened for reading (rolefile.OpenAncestor), which asks read permission on it and not search alone,
// and a symlink at one of them answers ELOOP in place of a descriptor of the link.
const ancestorOpenFlag = 0
