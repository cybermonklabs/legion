package buildversion

import (
	"regexp"
	"runtime/debug"
	"strings"
)

var tag string

var commit string

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

const connectionBuildPrefix = "legion@"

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

// IsConnectionBuild reports whether word is a build ConnectionBuild can name: legion@ and a whole
// commit id. A reader of a connection's name (bus.ClientName) knows the build by it.
func IsConnectionBuild(word string) bool {
	id, ok := strings.CutPrefix(word, connectionBuildPrefix)
	return ok && fullCommit.MatchString(id)
}

type Build struct {
	Tag      string
	Commit   string
	Revision string
	Modified bool
}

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
