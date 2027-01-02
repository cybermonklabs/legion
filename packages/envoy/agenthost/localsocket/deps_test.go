package localsocket

import (
	"debug/elf"
	"debug/gosym"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestRegistrarAndSocketDoNotDependOnNATS(t *testing.T) {
	if _, bazel := os.LookupEnv("TEST_SRCDIR"); bazel {
		checkSocketDependencies(t, socketLinkedPackages(t))
		return
	}
	for _, tags := range []string{"", "testhooks"} {
		t.Run("tags="+tags, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tags, "../session", ".")
			out, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %v\n%s", command.Args, err, out)
			}
			checkSocketDependencies(t, strings.Fields(string(out)))
		})
	}
}

func checkSocketDependencies(t *testing.T, packages []string) {
	t.Helper()
	const nats = "github.com/nats-io/nats.go"
	for _, name := range []string{"github.com/sjawhar/envoy/agenthost/session", "github.com/sjawhar/envoy/agenthost/localsocket"} {
		if !slices.Contains(packages, name) {
			t.Fatalf("the dependency check did not find %s", name)
		}
	}
	for _, pkg := range packages {
		if pkg == nats || strings.HasPrefix(pkg, nats+"/") {
			t.Fatalf("the session or local socket depends on %s", pkg)
		}
	}
	t.Logf("%d package entries checked, no %s", len(packages), nats)
}

func socketLinkedPackages(t *testing.T) []string {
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
		t.Fatal("the socket test binary has no Go function table or text section")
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
	return packages
}
