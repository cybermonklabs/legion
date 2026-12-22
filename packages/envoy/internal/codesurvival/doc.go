// Package codesurvival measures code survival and post-merge rework from a default branch's
// first-parent patches alone, with no tree, no clone and no blame. It imports the standard library
// only: the job that clones and reads git owns every process and every network call.
//
// A line is its commit, its file and its line number in that commit's patch, never its text, so a
// commit that adds the same text twice is credited with each copy once and with no copy another
// commit adds. A line survives a rename git's -M finds, and dies at the first hunk that drops its
// place. The lines a merge commit adds are those of its first-parent diff, never of the commits of
// the branch it merged.
package codesurvival
