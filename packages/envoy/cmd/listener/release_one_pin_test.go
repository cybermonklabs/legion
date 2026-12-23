package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// releaseOneListenerBuildVariable names the directory of the edge listener built at
// RELEASE_ONE_LISTENER_COMMIT: packages/envoy/scripts/dispatch-build-prepare.sh's build
// release-one-listener, which packages/envoy/scripts/build-release-one-binary.sh listener writes.
const releaseOneListenerBuildVariable = "DISPATCH_RELEASE_ONE_LISTENER_BUILD"

// releaseOneListenerPin is the line of the pins file that names the listener's commit.
const releaseOneListenerPin = "RELEASE_ONE_LISTENER_COMMIT"

// releaseOneListenerPins is the pins file from this package's directory: the source tree under go
// test, and under Bazel the test's runfiles, where //packages/envoy/scripts:dispatch_build_prepare
// in the target's data holds it.
var releaseOneListenerPins = filepath.Join("..", "..", "scripts", "dispatch-build-pins.txt")

// releaseOneListenerBuild is a listener build at its pin: its directory, its binary and the commit.
type releaseOneListenerBuild struct {
	dir, binary, commit string
}

// openReleaseOneListenerBuild reads DISPATCH_RELEASE_ONE_LISTENER_BUILD. It skips the test where the
// variable is unset, and fails it before any listener starts where the directory holds no listener
// binary or is a build of another commit than RELEASE_ONE_LISTENER_COMMIT: the runner keeps a
// caller's directory as it is (packages/envoy/scripts/dispatch-build-test.sh), so this is the one
// check of its commit.
func openReleaseOneListenerBuild(t *testing.T) releaseOneListenerBuild {
	t.Helper()
	dir, set := os.LookupEnv(releaseOneListenerBuildVariable)
	if !set {
		t.Skipf("%s is unset. Build it with packages/envoy/scripts/build-release-one-binary.sh listener --commit <%s> --out <dir>, then set %s=<dir>.",
			releaseOneListenerBuildVariable, releaseOneListenerPin, releaseOneListenerBuildVariable)
	}
	build, err := releaseOneListenerBuildIn(dir, releaseOneListenerPins)
	if err != nil {
		t.Fatal(err)
	}
	return build
}

// releaseOneListenerBuildIn is the listener build dir holds, refused unless its COMMIT is the
// commit the pins file pins gives RELEASE_ONE_LISTENER_COMMIT and it holds the listener binary.
func releaseOneListenerBuildIn(dir, pins string) (releaseOneListenerBuild, error) {
	pin, err := pinnedListenerCommit(pins)
	if err != nil {
		return releaseOneListenerBuild{}, err
	}
	rebuild := fmt.Sprintf("Build it again with packages/envoy/scripts/build-release-one-binary.sh listener --commit %s --out <dir>.", pin)
	commit, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		return releaseOneListenerBuild{}, fmt.Errorf("%s=%s is not a listener build: %v. %s", releaseOneListenerBuildVariable, dir, err, rebuild)
	}
	build := releaseOneListenerBuild{dir: dir, binary: filepath.Join(dir, "listener"), commit: strings.TrimSpace(string(commit))}
	if build.commit != pin {
		return releaseOneListenerBuild{}, fmt.Errorf("%s=%s is a listener build of commit %s, but %s in %s pins the listener to %s. %s",
			releaseOneListenerBuildVariable, dir, build.commit, releaseOneListenerPin, pins, pin, rebuild)
	}
	if info, err := os.Stat(build.binary); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return releaseOneListenerBuild{}, fmt.Errorf("%s=%s holds no executable listener. %s", releaseOneListenerBuildVariable, dir, rebuild)
	}
	return build, nil
}

var fullListenerCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// pinnedListenerCommit is the one value the pins file gives RELEASE_ONE_LISTENER_COMMIT, a full
// commit id.
func pinnedListenerCommit(pins string) (string, error) {
	data, err := os.ReadFile(pins)
	if err != nil {
		return "", fmt.Errorf("read the pins file of %s: %v", releaseOneListenerPin, err)
	}
	var values []string
	lines := bufio.NewScanner(bytes.NewReader(data))
	for lines.Scan() {
		if value, found := strings.CutPrefix(lines.Text(), releaseOneListenerPin+"="); found {
			values = append(values, value)
		}
	}
	if len(values) != 1 || !fullListenerCommit.MatchString(values[0]) {
		return "", fmt.Errorf("%s gives %s %q, want one full commit id", pins, releaseOneListenerPin, values)
	}
	return values[0], nil
}

// TestTheReleaseOneListenerBuildMustBeAtItsPin: a listener build at RELEASE_ONE_LISTENER_COMMIT is
// taken, and one of another commit, or one with no listener binary, is refused naming the pin, so
// no row of listener_release_one_test runs against a listener of another commit. The pins file
// this target holds gives the pin, and a build at it is taken.
func TestTheReleaseOneListenerBuildMustBeAtItsPin(t *testing.T) {
	t.Parallel()
	const pin = "1111111111111111111111111111111111111111"
	const other = "2222222222222222222222222222222222222222"
	write := func(path, text string, mode os.FileMode) {
		t.Helper()
		if err := testexec.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	pins := filepath.Join(t.TempDir(), "dispatch-build-pins.txt")
	write(pins, "RELEASE_ONE_BASE_COMMIT="+other+"\n"+releaseOneListenerPin+"="+pin+"\n", 0o644)
	listenerBuild := func(commit string, binary bool) string {
		dir := t.TempDir()
		write(filepath.Join(dir, "COMMIT"), commit+"\n", 0o644)
		if binary {
			write(filepath.Join(dir, "listener"), "#!/bin/sh\n", 0o755)
		}
		return dir
	}

	atPin := listenerBuild(pin, true)
	build, err := releaseOneListenerBuildIn(atPin, pins)
	if err != nil {
		t.Fatalf("a listener build at the pin was refused: %v", err)
	}
	if build.commit != pin || build.binary != filepath.Join(atPin, "listener") {
		t.Fatalf("a listener build at the pin reads as commit %s and binary %s, want %s and %s", build.commit, build.binary, pin, filepath.Join(atPin, "listener"))
	}

	if _, err := releaseOneListenerBuildIn(listenerBuild(other, true), pins); err == nil {
		t.Fatal("a listener build of another commit than the pin was taken")
	} else if !strings.Contains(err.Error(), releaseOneListenerPin) || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), pin) {
		t.Fatalf("the refusal of a listener build of another commit names neither %s nor both commits: %v", releaseOneListenerPin, err)
	}

	if _, err := releaseOneListenerBuildIn(listenerBuild(pin, false), pins); err == nil {
		t.Fatal("a directory at the pin with no listener binary was taken")
	}

	held, err := pinnedListenerCommit(releaseOneListenerPins)
	if err != nil {
		t.Fatalf("the pins file this target holds gives no listener pin: %v", err)
	}
	if _, err := releaseOneListenerBuildIn(listenerBuild(held, true), releaseOneListenerPins); err != nil {
		t.Fatalf("a listener build at the held pin %s was refused: %v", held, err)
	}
}
