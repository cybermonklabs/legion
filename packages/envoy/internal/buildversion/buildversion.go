// Package buildversion names the build a binary was made from: the release a host binary
// (agent-secrets, agent-secrets-helper) was built as, for `--version` and the helper's startup
// line, and the commit every program that connects to NATS names in its connection name
// (ConnectionBuild), which legacy-subjects-gate.sh reads from the hub's census of connections.
// cmd/dispatch also stores String, followed by a suffix each process draws at its start, in the
// Legion facts consumer's record of the build that last read each project whole (processBuild),
// where it is the build of any binary no release stamped a commit into: the suffix makes two runs
// of one unstamped binary two builds.
package buildversion

import (
	"regexp"
	"runtime/debug"
)

var tag string

var commit string

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ConnectionBuild is the build a NATS connection of this binary names after its name:
// legion@<commit>, the stamped commit, or else the commit Go recorded when it built from a checkout
// with no change (vcs.revision, vcs.modified false); "" for any other build, a test binary and a
// build from a changed checkout among them, which names no build rather than a commit it does not
// hold.
func ConnectionBuild() string {
	if fullCommit.MatchString(commit) {
		return "legion@" + commit
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var revision, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if modified != "false" || !fullCommit.MatchString(revision) {
		return ""
	}
	return "legion@" + revision
}

// Build is the parts that name the build a binary was made from, for a caller that must give them
// in a form of its own rather than String's wording.
type Build struct {
	Tag      string
	Commit   string
	Revision string
	Modified bool
}

// Current is this binary's Build.
func Current() Build {
	b := Build{Tag: tag, Commit: commit}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return b
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Revision = s.Value
		case "vcs.modified":
			b.Modified = s.Value == "true"
		}
	}
	return b
}

// String is the stamped release tag, or "devel" for any other build, followed by the commit and
// dirty flag Go recorded when it built from a checkout (a release builds with -buildvcs=false, so
// it records none).
func String() string {
	b := Current()
	switch {
	case b.Tag != "":
		return b.Tag
	case b.Revision == "":
		return "devel"
	case b.Modified:
		return "devel (" + b.Revision + ", modified)"
	}
	return "devel (" + b.Revision + ")"
}
