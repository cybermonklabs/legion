package main

import (
	"debug/elf"
	"debug/gosym"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

const (
	commandPackage = "github.com/sjawhar/envoy/cmd/agent-host"
	mcpModule      = "github.com/modelcontextprotocol/go-sdk"
	natsModule     = "github.com/nats-io/nats.go"
)

func TestAgentHostLinksOnlyTheListedModules(t *testing.T) {
	_, bazel := os.LookupEnv("TEST_SRCDIR")
	path := "testdata/linked-modules.txt"
	if bazel {
		path = testcheckout.Runfile("packages/envoy/cmd/agent-host/" + path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	listed := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			listed[line] = true
		}
	}
	if !listed[mcpModule] {
		t.Fatalf("linked-modules.txt lacks required module %s", mcpModule)
	}
	if bazel {
		checkBazelLink(t, listed)
		return
	}
	for _, tags := range []string{"", "testhooks"} {
		cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tags, "-f", "{{.ImportPath}}{{if .Module}} {{.Module.Path}}{{end}}", ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		data, err := testgo.Output(cmd)
		if err != nil {
			t.Fatal(err)
		}
		modules := make(map[string]bool)
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			pkg, module, _ := strings.Cut(line, " ")
			checkPackage(t, pkg)
			if module != "" {
				modules[module] = true
			}
		}
		for module := range modules {
			if !listed[module] {
				t.Errorf("agent-host (tags %q) links module %s outside linked-modules.txt", tags, module)
			}
		}
		for module := range listed {
			if !modules[module] {
				t.Errorf("linked-modules.txt lists %s, which agent-host (tags %q) does not link", module, tags)
			}
		}
	}
}

func checkPackage(t *testing.T, pkg string) {
	t.Helper()
	if packageUnder(pkg, natsModule) || packageUnder(pkg, "github.com/sjawhar/envoy/nativeclient") {
		t.Errorf("listener-only agent-host links %s", pkg)
	}
	if strings.HasPrefix(pkg, "github.com/sjawhar/") && strings.Contains(pkg, "/cmd/") && !packageUnder(pkg, commandPackage) {
		t.Errorf("agent-host links another command package: %s", pkg)
	}
}

func packageUnder(pkg, root string) bool { return pkg == root || strings.HasPrefix(pkg, root+"/") }

func checkBazelLink(t *testing.T, listed map[string]bool) {
	t.Helper()
	path := cmdtest.Build(t, "agent-host")
	binary, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer binary.Close()
	pcln, text := binary.Section(".gopclntab"), binary.Section(".text")
	if pcln == nil || text == nil {
		t.Fatalf("%s has no Go function table or text section", path)
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	functions, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	foundMCP := false
	for _, fn := range functions.Funcs {
		pkg := strings.ReplaceAll(fn.PackageName(), "%2e", ".")
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		checkPackage(t, pkg)
		foundMCP = foundMCP || packageUnder(pkg, mcpModule)
		if domain, _, _ := strings.Cut(pkg, "/"); !strings.Contains(domain, ".") || strings.HasPrefix(pkg, "type:") || strings.HasPrefix(pkg, "go:") {
			continue
		}
		known := false
		for module := range listed {
			known = known || packageUnder(pkg, module)
		}
		if !known {
			t.Errorf("agent-host links package %s from a module outside linked-modules.txt", pkg)
		}
	}
	if !foundMCP {
		t.Fatalf("agent-host links no functions from %s", mcpModule)
	}
}
