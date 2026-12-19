// packages/envoy/internal/buildversion/buildversion.go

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
	"strings"
)

// tag is the release tag, stamped only by the release_build job of
// .github/workflows/release-envoy-listener.yaml:
//
//	-ldflags "-X github.com/sjawhar/envoy/internal/buildversion.tag=legion-envoy-vX.Y.Z"
//
// Every other build leaves it empty.
var tag string

// commit is the legion commit the binary was built from, stamped by the image build
// (packages/envoy/docker/Dockerfile passes its LEGION_COMMIT build argument):
//
//	-ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=<commit>"
//
// Every other build leaves it empty.
var commit string

// fullCommit is a whole commit id, the only form a connection name carries.
var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ConnectionBuild is the build a NATS connection of this binary names after its name:
// legion@<commit>, the stamped commit, or else the commit Go recorded when it built from a checkout
// with no change (vcs.revision, vcs.modified false); "" for any other build, a test binary and a
// build from a changed checkout among them, which names no build rather than a commit it does not
// hold.
func ConnectionBuild() string {
	if fullCommit.MatchString(commit) {
		return connectionBuildPrefix + commit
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
	return connectionBuildPrefix + revision
}

// connectionBuildPrefix opens every build ConnectionBuild answers but "": legion@<commit>.
const connectionBuildPrefix = "legion@"

// IsConnectionBuild reports whether word is a build ConnectionBuild can answer: legion@ and a whole
// commit id. A reader of another binary's connection name, whose build it does not know, tells the
// build word apart with it (bus.CutConnectionBuild).
func IsConnectionBuild(word string) bool {
	commit, ok := strings.CutPrefix(word, connectionBuildPrefix)
	return ok && fullCommit.MatchString(commit)
}

// Build is the parts that name the build a binary was made from, for a caller that must give them
// in a form of its own rather than String's wording.
type Build struct {
	// Tag is the stamped release tag, "" for any other build.
	Tag string
	// Commit is the stamped commit, as an image build stamps it from a copy of the tree that holds
	// no .git, "" for any other build.
	Commit string
	// Revision is the commit Go recorded when it built from a checkout (vcs.revision), "" where it
	// recorded none, as for a release, which builds with -buildvcs=false, and a test binary.
	Revision string
	// Modified is whether that checkout held changes (vcs.modified).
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
