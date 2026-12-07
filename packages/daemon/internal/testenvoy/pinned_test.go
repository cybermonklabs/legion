package testenvoy_test

//ci:builds packages/envoy ./cmd/listener TestAListenerOfAnotherTreeIsRefusedAsThePinnedOne takes the listener from testbuild.EnvoyBinary, which runs go build ./cmd/listener in packages/envoy (`packages/daemon/internal/testbuild/testbuild.go#buildEnvoy`)

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
)

// The listener the rig runs is the one production runs: built from the commit the pinned image
// carries, with nothing in its tree modified. A binary of any other tree is refused naming the
// revision it was built from and the pinned one, so a proof cannot pass against this checkout's
// listener and say it ran production's.
func TestAListenerOfAnotherTreeIsRefusedAsThePinnedOne(t *testing.T) {
	t.Parallel()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	err := testenvoy.CheckPinned(binary)
	if err == nil {
		t.Fatalf("this checkout's listener %s was taken for the one built from %s", binary, testenvoy.PinnedRevision)
	}
	if !strings.Contains(err.Error(), testenvoy.PinnedRevision) {
		t.Errorf("the refusal does not name the pinned revision %s: %v", testenvoy.PinnedRevision, err)
	}
}

// A file that carries no Go build information says nothing about the commit it came from, so it
// is refused too rather than read as a binary of unknown origin that may pass.
func TestAFileWithNoBuildInformationIsRefusedAsThePinnedListener(t *testing.T) {
	t.Parallel()
	script := filepath.Join(t.TempDir(), "envoy-listener")
	if err := testexec.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testenvoy.CheckPinned(script); err == nil {
		t.Fatalf("a shell script was taken for the listener built from %s", testenvoy.PinnedRevision)
	}
}

// The candidate listener a run names (CandidateListenerEnv) is taken for the commit its build
// information names, whichever commit that is, and only as the listener built from that commit
// with nothing in its tree modified. Each binary here is built as a build Job builds the candidate,
// with go build in a git repository, so Go stamps its vcs.revision and vcs.modified; the module is
// named as the listener's and holds two tiny main packages rather than the listener itself, since
// the check reads nothing but that build information. The steps share the repository and run in
// order, the one that modifies its tree last.
func TestACandidateListenerIsTakenOnlyAsTheUnmodifiedCommitItsBuildNames(t *testing.T) {
	t.Parallel()
	repository, env, commit := candidateRepository(t)

	t.Run("the listener of an unmodified tree is taken for its commit", func(t *testing.T) {
		binary := buildCandidate(t, repository, env, "./cmd/listener")
		revision, err := testenvoy.CheckCandidate(binary)
		if err != nil {
			t.Fatalf("the listener built from %s with its tree unmodified was refused: %v", commit, err)
		}
		if revision != commit {
			t.Errorf("CheckCandidate answered %q for the listener built from %s", revision, commit)
		}
	})

	t.Run("another main package is refused", func(t *testing.T) {
		binary := buildCandidate(t, repository, env, "./cmd/other")
		revision, err := testenvoy.CheckCandidate(binary)
		if err == nil {
			t.Fatalf("github.com/sjawhar/envoy/cmd/other, built from %s, was taken for the listener of %s", commit, revision)
		}
		if !strings.Contains(err.Error(), "github.com/sjawhar/envoy/cmd/other") {
			t.Errorf("the refusal does not name the package the binary was built from: %v", err)
		}
	})

	t.Run("a file with no build information is refused", func(t *testing.T) {
		script := filepath.Join(t.TempDir(), "envoy-listener")
		if err := testexec.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if revision, err := testenvoy.CheckCandidate(script); err == nil {
			t.Fatalf("a shell script was taken for the listener of %q", revision)
		}
	})

	t.Run("the listener of a modified tree is refused", func(t *testing.T) {
		source := filepath.Join(repository, "cmd", "listener", "main.go")
		if err := os.WriteFile(source, []byte("package main\n\nfunc main() { println(\"modified\") }\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		binary := buildCandidate(t, repository, env, "./cmd/listener")
		revision, err := testenvoy.CheckCandidate(binary)
		if err == nil {
			t.Fatalf("the listener built from %s with its tree modified was taken for the listener of %s", commit, revision)
		}
		if !strings.Contains(err.Error(), `vcs.modified="true"`) {
			t.Errorf("the refusal does not say the tree was modified: %v", err)
		}
	})
}

// candidateRepository is a git repository of the test's own holding one commit of a module named
// as the listener's (github.com/sjawhar/envoy) with two tiny main packages, ./cmd/listener and
// ./cmd/other, the environment git and go run in there, and that commit. The environment is
// fixtureenv.Isolated, under a home of the test's, with the test process's build cache, so the
// standard library is not compiled again; one package at a time (-p=1); no workspace, toolchain
// download or module proxy.
func candidateRepository(t *testing.T) (repository string, env []string, commit string) {
	t.Helper()
	repository, home := t.TempDir(), t.TempDir()
	cache := os.Getenv("GOCACHE")
	if cache == "" {
		user, err := os.UserCacheDir()
		if err != nil {
			t.Fatalf("find the build cache: %v", err)
		}
		cache = filepath.Join(user, "go-build")
	}
	env = append(fixtureenv.Isolated(home),
		"GOCACHE="+cache, "GOFLAGS=-p=1", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
	for name, body := range map[string]string{
		"go.mod":               "module github.com/sjawhar/envoy\n\ngo 1.21\n",
		"cmd/listener/main.go": "package main\n\nfunc main() {}\n",
		"cmd/other/main.go":    "package main\n\nfunc main() {}\n",
	} {
		path := filepath.Join(repository, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runIn(t, repository, env, "git", "init", "--quiet")
	runIn(t, repository, env, "git", "add", "--all")
	runIn(t, repository, env, "git", "commit", "--quiet", "--message", "candidate")
	return repository, env, runIn(t, repository, env, "git", "rev-parse", "HEAD")
}

// buildCandidate builds pkg in repository into a binary of the test's own, as a build Job builds
// the candidate: go build with the repository's commit stamped (-buildvcs=true, whatever GOFLAGS
// held).
func buildCandidate(t *testing.T, repository string, env []string, pkg string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "envoy-listener")
	runIn(t, repository, env, "go", "build", "-buildvcs=true", "-o", binary, pkg)
	return binary
}

// runIn runs name with args in dir under env, and answers its output, trimmed; it fails the test,
// naming the command and its output, where the command fails.
func runIn(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s in %s: %v\n%s", name, strings.Join(args, " "), dir, err, output)
	}
	return strings.TrimSpace(string(output))
}
