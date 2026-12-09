//go:build multiprocess

package main

//ci:builds packages/envoy ./cmd/cipherd releaseBuilds builds the git-archived BASELINE_SHA broker with GOWORK=off
//ci:builds packages/envoy ./internal/cipher/store/storetest buildStoretestBootstrap builds each release's actual storetest bootstrap for cross-release lock cases
//ci:reads packages/envoy/go.mod buildStoretestBootstrap reads each selected module's Go version for its isolated bootstrap module

import (
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testcheckout"
)

type releaseBuild struct {
	Name, Commit, Module, Broker, Bootstrap string
}

type releasePair struct {
	Head, Base releaseBuild
	evidence   *auditEvidence
}

var releases struct {
	sync.Once
	pair releasePair
}

// releaseBuilds is the one merge-base builder for tagged broker compatibility
// tests. Both source and executables belong to cmdtest.Main, not the first test's
// TempDir: a later test can run the memoized binaries after that test has ended.
// This merge base is NOT audit-check's pinned previous-serving image.
func releaseBuilds(t *testing.T) releasePair {
	t.Helper()
	base := testbaseline.Commit(t)
	releases.Do(func() {
		root := releaseGit(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
		head := releaseGit(t, root, "rev-parse", "HEAD")
		source := cmdtest.TempDir(t, "broker-merge-base-")
		archiveRelease(t, root, base, source)
		releases.pair = releasePair{
			Head: releaseBuild{Name: "head", Commit: head, Module: filepath.Join(root, "packages/envoy")},
			Base: releaseBuild{Name: "merge-base", Commit: base, Module: filepath.Join(source, "packages/envoy")},
		}
		build := &releases.pair.Base
		build.Broker = cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker-" + build.Name, Dir: build.Module, Target: "./cmd/cipherd", Env: append(os.Environ(), "GOWORK=off"), Flags: []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + build.Commit}})
	})
	if releases.pair.Base.Commit != base || releases.pair.Base.Broker == "" {
		t.Fatal("release builds are incomplete or BASELINE_SHA changed within this test process")
	}
	t.Logf("head source %s (working copy), lock/schema merge base %s; pinned audit previous image remains a separate audit-check input", releases.pair.Head.Commit, base)
	return releases.pair
}

func buildStoretestBootstrap(t *testing.T, build releaseBuild) string {
	t.Helper()
	dir := cmdtest.TempDir(t, "storetest-"+build.Name+"-")
	// A test executable imports the release's ordinary helper. No template SQL
	// is copied here and no production broker route is added for this test.
	mod, err := storetestProbeModule(build.Module)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		"go.mod":            mod,
		"bootstrap_test.go": "package storetestprobe\nimport (\"testing\"; \"os\"; \"github.com/sjawhar/envoy/internal/cipher/store/storetest\")\nfunc TestStoretestBootstrap(t *testing.T) { if os.Getenv(\"BROKER_TEST_DATABASE_URL\")==\"\" {t.Fatal(\"BROKER_TEST_DATABASE_URL required\")}; _ = storetest.URL(t) }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(dir, "storetest-bootstrap.test")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-mod=mod", "-o", binary, ".")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s storetest bootstrap: %v\n%s", build.Name, err, out)
	}
	return binary
}

func storetestProbeModule(module string) (string, error) {
	data, err := os.ReadFile(filepath.Join(module, "go.mod"))
	if err != nil {
		return "", err
	}
	var goVersion string
	for line := range strings.SplitSeq(string(data), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "go" {
			continue
		}
		if len(fields) != 2 || !version.IsValid("go"+fields[1]) || goVersion != "" {
			return "", fmt.Errorf("%s/go.mod has an invalid or duplicate go directive", module)
		}
		goVersion = fields[1]
	}
	if goVersion == "" {
		return "", fmt.Errorf("%s/go.mod has no go directive", module)
	}
	return fmt.Sprintf("module github.com/sjawhar/envoy/storetestprobe\n\ngo %s\n\nrequire github.com/sjawhar/envoy v0.0.0\nreplace github.com/sjawhar/envoy => %q\n", goVersion, filepath.ToSlash(module)), nil
}

func TestStoretestProbeModuleRefusesMissingOrInvalidGoVersions(t *testing.T) {
	t.Parallel()
	for _, directive := range []string{"", "go invalid\n", "go 1.27.3 extra\n", "go 1.23\ngo 1.27.3\n"} {
		t.Run(directive, func(t *testing.T) {
			module := t.TempDir()
			if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module github.com/sjawhar/envoy\n"+directive), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := storetestProbeModule(module); err == nil {
				t.Fatalf("probe accepted %q: %s", directive, got)
			}
		})
	}
	if got, err := storetestProbeModule(t.TempDir()); err == nil {
		t.Fatalf("probe accepted a missing go.mod: %s", got)
	}
}
