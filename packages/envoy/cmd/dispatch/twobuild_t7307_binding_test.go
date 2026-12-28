//go:build twobuild

package main

// The independent tester's binding of a run to its inputs (INFRA-7307 scratch, never merged): the
// PostgreSQL server the run used, the earlier build's commit and files, and the head's executable.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// testerRelease is legion-envoy-v52.0.0, the newest release when this Job was prepared.
const testerRelease = "08fc28c0cda4ee6d92777e3033788187033a6ac0"

// testerBinding logs what this run runs against, and fails where the earlier build is not testerRelease's
// server with testerRelease's web app.
func testerBinding(t *testing.T, builds *twoBuilds) {
	t.Helper()
	var version string
	if err := builds.database.Pool.QueryRow(context.Background(), `select version()`).Scan(&version); err != nil {
		t.Fatalf("TESTER: read the PostgreSQL version: %v", err)
	}
	t.Logf("OBSERVED setup: select version() answers %q", version)
	if builds.build.commit != testerRelease {
		t.Fatalf("CHECK FAIL setup: the earlier build's COMMIT is %q, want %s", builds.build.commit, testerRelease)
	}
	log := func(what, path string) {
		t.Helper()
		file, err := twoBuildDigests.open(path)
		if err != nil {
			t.Fatalf("TESTER: measure %s: %v", path, err)
		}
		t.Logf("OBSERVED setup: %s sha256 %s", what, file.sha256)
	}
	log("the head's envoy-dispatch", builds.executable.path)
	for _, part := range []string{"COMMIT", "envoy-dispatch", "dispatch.js", "web/index.html"} {
		log("the earlier build's "+part, builds.build.path(part))
	}
	scripts, err := filepath.Glob(builds.build.path("web", "assets", "*.js"))
	if err != nil {
		t.Fatalf("TESTER: list the earlier build's scripts: %v", err)
	}
	stamped := 0
	for _, script := range scripts {
		text, err := os.ReadFile(script)
		if err != nil {
			t.Fatalf("TESTER: read %s: %v", script, err)
		}
		if bytes.Contains(text, []byte(testerRelease)) {
			stamped++
			log("the earlier build's web/assets/"+filepath.Base(script)+", which holds the release's commit,", script)
		}
	}
	if stamped == 0 {
		t.Fatalf("CHECK FAIL setup: none of the earlier build's %d scripts holds the commit %s", len(scripts), testerRelease)
	}
}
