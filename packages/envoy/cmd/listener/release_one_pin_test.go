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

const releaseOneListenerBuildVariable = "DISPATCH_RELEASE_ONE_LISTENER_BUILD"

const releaseOneListenerPin = "RELEASE_ONE_LISTENER_COMMIT"

var releaseOneListenerPins = filepath.Join("..", "..", "scripts", "dispatch-build-pins.txt")

type releaseOneListenerBuild struct {
	dir, binary, commit string
}

func openReleaseOneListenerBuild(t *testing.T) releaseOneListenerBuild {
	t.Helper()
	dir, set := os.LookupEnv(releaseOneListenerBuildVariable)
	if !set {
		t.Skipf("%s is unset. Build it with packages/envoy/scripts/build-dispatch-build.sh --listener --commit <%s> --out <dir>, then set %s=<dir>.",
			releaseOneListenerBuildVariable, releaseOneListenerPin, releaseOneListenerBuildVariable)
	}
	build, err := releaseOneListenerBuildIn(dir, releaseOneListenerPins)
	if err != nil {
		t.Fatal(err)
	}
	return build
}

func releaseOneListenerBuildIn(dir, pins string) (releaseOneListenerBuild, error) {
	pin, err := pinnedListenerCommit(pins)
	if err != nil {
		return releaseOneListenerBuild{}, err
	}
	rebuild := fmt.Sprintf("Build it again with packages/envoy/scripts/build-dispatch-build.sh --listener --commit %s --out <dir>.", pin)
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
