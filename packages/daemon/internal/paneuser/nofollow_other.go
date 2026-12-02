//go:build !linux

package paneuser

// ancestorOpenFlag is what the walk above a path opens each directory with where there is no
// O_PATH, which is every platform but Linux — macOS among them, where an operator runs `legion
// controller start` and where this module is built: nothing, so each directory above the path is
// opened for reading (rolefile.OpenAncestor), which asks read permission on it and not search alone,
// and a symlink at one of them answers ELOOP in place of a descriptor of the link.
const ancestorOpenFlag = 0

// renameNoReplace renames from to to, both under the directory descriptor parent, and takes the
// name only where it is free. There is no renameat2 on any platform but Linux — macOS among
// them, where an operator runs `legion controller start` and where this module is built — so the
// name is proved free by a stat that follows no link and the rename follows it
// (renameUnlessThere). No pane user runs there: a deployment gives its panes a user of their own
// on the Linux host the daemon serves from, and this build is the one that must compile.
func renameNoReplace(parent int, from, to string) error {
	return renameUnlessThere(parent, from, to)
}
