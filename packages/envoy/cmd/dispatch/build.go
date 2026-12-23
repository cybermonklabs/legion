package main

import (
	"crypto/rand"
	"sync"

	"github.com/sjawhar/envoy/internal/buildversion"
)

// buildCommit is the legion commit this binary was built from. Only the image build stamps it
// (packages/envoy/docker/Dockerfile passes its LEGION_COMMIT build argument through -ldflags -X,
// and refuses anything but a full commit sha); every other build leaves it empty, and /healthz
// then reports the commit as null rather than naming one it cannot vouch for.
var buildCommit string

// processBuild names the build this process is, for the going runs' records the maintenance sweep
// logs (goingrun.WithRecordLogger). It is buildCommit where the image build stamped one, so every
// process of one release answers that one commit. Every other build leaves buildCommit empty, and
// the string is then what buildversion answers with a suffix this process drew at its start:
// buildversion names a binary rather than a run of it, and the suffix tells two runs of one
// unstamped binary apart. It answers one string for as long as the process runs.
var processBuild = sync.OnceValue(func() string {
	if buildCommit != "" {
		return buildCommit
	}
	return buildversion.String() + " " + rand.Text()
})
