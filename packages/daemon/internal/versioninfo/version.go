// Package versioninfo renders the version shared by Legion's binaries.
package versioninfo

import (
	"fmt"
	"io"
	"runtime/debug"
)

// Version prints the binary's linked release and commit.
func Version(w io.Writer, name, release, revision string) {
	version := "(devel)"
	if release != "" {
		version = release
	} else if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		version = info.Main.Version
	}
	if revision != "" {
		_, _ = fmt.Fprintf(w, "%s %s commit %s\n", name, version, revision)
	} else {
		_, _ = fmt.Fprintf(w, "%s %s\n", name, version)
	}
}
