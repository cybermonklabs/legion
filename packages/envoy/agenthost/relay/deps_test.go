package relay

import (
	"debug/elf"
	"debug/gosym"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestRelayDoesNotDependOnNATS(t *testing.T) {
	t.Parallel()
	const websocketPath = "github.com/coder/websocket"
	const natsPath = "github.com/nats-io/nats.go"
	for _, tags := range []string{"", "testhooks"} {
		if _, bazel := os.LookupEnv("TEST_SRCDIR"); bazel {
			checkRelayBinary(t, websocketPath, natsPath)
			return
		}
		command := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tags, ".")
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", command.Args, err, out)
		}
		checkRelayPackages(t, strings.Fields(string(out)), websocketPath, natsPath)
	}
}

func checkRelayBinary(t *testing.T, present, forbidden string) {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer binary.Close()
	pcln, text := binary.Section(".gopclntab"), binary.Section(".text")
	if pcln == nil || text == nil {
		t.Fatal("relay test binary has no Go function table or text section")
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	functions, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatal(err)
	}
	packages := make([]string, 0, len(functions.Funcs))
	for _, function := range functions.Funcs {
		packages = append(packages, strings.ReplaceAll(function.PackageName(), "%2e", "."))
	}
	checkRelayPackages(t, packages, present, forbidden)
}

func checkRelayPackages(t *testing.T, packages []string, present, forbidden string) {
	t.Helper()
	if !slices.Contains(packages, present) {
		t.Fatalf("dependency check did not find the relay's WebSocket package %s", present)
	}
	for _, pkg := range packages {
		if pkg == forbidden || strings.HasPrefix(pkg, forbidden+"/") {
			t.Fatalf("relay depends on %s", pkg)
		}
	}
}
