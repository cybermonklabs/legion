// Package versioninfo renders the version and contract shared by Legion's binaries.
package versioninfo

import (
	"fmt"
	"io"
	"runtime/debug"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// Version prints the binary's linked build and plugin versions.
func Version(w io.Writer, name, release, revision, piLegion, piEnvoy, piDispatch string) {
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
	if piLegion != "" && piEnvoy != "" {
		line := fmt.Sprintf("plugins @sjawhar/pi-legion %s @sjawhar/pi-envoy %s", piLegion, piEnvoy)
		if piDispatch != "" {
			line += " @sjawhar/pi-dispatch " + piDispatch
		}
		_, _ = fmt.Fprintln(w, line)
	}
}

// Contracts prints this build's daemon API contract and its numbered entries.
func Contracts(w io.Writer) {
	_, _ = fmt.Fprintf(w, "contract %d\n", api.DaemonAPIVersion())
	order := "id"
	if api.ContractOrderStamped() {
		order = "stamped"
	}
	_, _ = fmt.Fprintf(w, "order %s\n", order)
	for _, entry := range api.NumberedEntries() {
		_, _ = fmt.Fprintf(w, "%d %d %s\n", entry.ID, entry.Number, entry.Slug)
	}
}
