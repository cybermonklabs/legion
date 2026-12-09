package cmdtest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildInvocationUsesDirectoryEnvironmentFlagsAndOverlay(t *testing.T) {
	// Not parallel: t.Setenv selects the overlay the real constructor reads from the process.
	dir := t.TempDir()
	original := filepath.Join(dir, "main.go")
	replacement := filepath.Join(dir, "replacement")
	for path, text := range map[string]string{
		filepath.Join(dir, "go.mod"): "module example.test/invocation\n\ngo 1.27.3\n",
		original:                     "//go:build invocation\n\npackage main\n\nfunc main(){panic(\"overlay ignored\")}\n",
		replacement:                  "//go:build invocation\n\npackage main\n\nfunc main(){println(\"overlay used\")}\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	overlay := filepath.Join(dir, "overlay.json")
	raw, err := json.Marshal(map[string]any{"Replace": map[string]string{original: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", overlay)
	command := Command{Name: "fixture", Dir: dir, Flags: []string{"-tags", "invocation"}, Env: append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")}
	resolved, actualOverlay, err := resolveBuild(command)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "fixture")
	invocation := buildInvocation(resolved, actualOverlay, binary)
	if out, err := invocation.CombinedOutput(); err != nil {
		t.Fatalf("real constructor build: %v\n%s", err, out)
	}
	if out, err := exec.Command(binary).CombinedOutput(); err != nil || string(out) != "overlay used\n" {
		t.Fatalf("compiled fixture: %v, %q", err, out)
	}
	var description bytes.Buffer
	if err := Describe(&description, map[string][]Command{"TestOwner": {command}}); err != nil {
		t.Fatal(err)
	}
	var commands []struct {
		Owner, Directory string
		Argv, Env, Unset []string
	}
	if err := json.Unmarshal(description.Bytes(), &commands); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 1 {
		t.Fatalf("description has %d invocations", len(commands))
	}
	described := commands[0]
	// Apart from the incidental destination, metadata is the real invocation which just built
	// and ran the fixture. This includes resolution, the overlay and the whole flags/target tail.
	want := slices.Clone(invocation.Args[1:])
	want[slices.Index(want, "-o")+1] = command.Name
	if described.Directory != invocation.Dir || !slices.Equal(described.Argv, want) {
		t.Fatalf("description differs from executed build: dir=%q argv=%q, want %q %q", described.Directory, described.Argv, invocation.Dir, want)
	}
	projected := environment(append(os.Environ(), described.Env...))
	for _, name := range described.Unset {
		delete(projected, name)
	}
	if projected["GOWORK"] != "off" || projected["CGO_ENABLED"] != "0" {
		t.Fatal("explicit compilation environment lost")
	}
	if strings.Contains(description.String(), "PATH=") {
		t.Fatal("transport copied the caller's unrelated environment")
	}
}
