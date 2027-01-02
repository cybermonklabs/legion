package claude

import (
	"debug/elf"
	"debug/gosym"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestTheClaudeCodeSinkDoesNotDependOnNATS(t *testing.T) {
	t.Parallel()
	const modPath = "github.com/sjawhar/envoy/agenthost/abi/mod"
	const natsPath = "github.com/nats-io/nats.go"
	if _, bazel := os.LookupEnv("TEST_SRCDIR"); bazel {
		checkBinary(t, modPath, natsPath)
		return
	}
	for _, tags := range []string{"", "testhooks"} {
		command := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tags, ".")
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", command.Args, err, out)
		}
		checkPackages(t, strings.Fields(string(out)), modPath, natsPath)
	}
}

func checkBinary(t *testing.T, present, forbidden string) {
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
		t.Fatal("the test binary has no Go function table or text section")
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
	checkPackages(t, packages, present, forbidden)
}

func checkPackages(t *testing.T, packages []string, present, forbidden string) {
	t.Helper()
	if !slices.Contains(packages, present) {
		t.Fatalf("the dependency check did not find the mod protocol package %s", present)
	}
	for _, pkg := range packages {
		if pkg == forbidden || strings.HasPrefix(pkg, forbidden+"/") {
			t.Fatalf("the Claude Code sink depends on %s", pkg)
		}
	}
}
