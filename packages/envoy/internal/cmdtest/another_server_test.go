package cmdtest

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type endedTest struct {
	testing.TB
	why string
}

func (e *endedTest) Fatal(args ...any) {
	e.why = fmt.Sprint(args...)
	runtime.Goexit()
}

func buildIn(t *testing.T, c Command) (path, ended string) {
	t.Helper()
	test := &endedTest{TB: t}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		path = BuildCommand(test, c)
	}()
	<-returned
	return path, test.why
}

func TestAnotherServerTakesThePlaceOfTheModulesServer(t *testing.T) {
	// Not parallel: t.Setenv.
	file := filepath.Join(t.TempDir(), "another")
	if err := os.WriteFile(file, []byte("another build"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SRCDIR", "/runfiles")
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")
	t.Setenv("ENVOY_TEST_BINARIES", `[
		{"command": "nats-server", "binaries": [{"flags": [], "path": "modules"}, {"flags": ["-tags", "own"], "path": "own"}]},
		{"command": "calloutd", "binaries": [{"flags": [], "path": "calloutd"}]}]`)
	modules := Command{Name: "nats-server", Target: "github.com/nats-io/nats-server/v2"}
	own := modules
	own.Flags = []string{"-tags", "own"}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("another build")))
	for _, c := range []struct {
		name, setting string
		command       Command
		path, ended   string
	}{
		{name: "no setting", command: modules, path: "/runfiles/modules"},
		{name: "the module's server", setting: sum + ":" + file, command: modules, path: file},
		{name: "a server build of the case's own", setting: sum + ":" + file, command: own, path: "/runfiles/own"},
		{name: "another program", setting: sum + ":" + file, command: Command{Name: "calloutd"}, path: "/runfiles/calloutd"},
		{name: "another sum", setting: strings.Repeat("0", 64) + ":" + file, command: modules, ended: "has the SHA-256 " + sum + ", want 000"},
		{name: "no sum", setting: file, command: modules, ended: "want <SHA-256>:<absolute path>"},
		{name: "no file", setting: sum + ":" + file + ".gone", command: modules, ended: "no such file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(AnotherServerEnv, c.setting)
			path, ended := buildIn(t, c.command)
			if path != c.path || (ended == "") != (c.ended == "") || !strings.Contains(ended, c.ended) {
				t.Errorf("the command's program is %q and the test ended with %q, want %q and %q", path, ended, c.path, c.ended)
			}
		})
	}
}
