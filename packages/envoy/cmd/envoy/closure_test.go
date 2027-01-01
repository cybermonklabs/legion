package main

import (
	"debug/buildinfo"
	"debug/elf"
	"debug/gosym"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	natsClient = "github.com/nats-io/nats.go"
	cobraPath  = "github.com/spf13/cobra"
)

// serverPackages may be imported by a server, which links no cobra.
var serverPackages = []string{
	"github.com/sjawhar/envoy/clikit/problem",
	"github.com/sjawhar/envoy/envoyops",
	"github.com/sjawhar/envoy/envoytools",
	"github.com/sjawhar/envoy/slackpost",
}

// TestEnvoyLinksNoNATSClient builds envoy as the release builds it, with CGO_ENABLED=0, and reads
// the packages of its function table. The control is a binary that calls nats.Connect, built the
// same way: the check must find nats.go in it.
func TestEnvoyLinksNoNATSClient(t *testing.T) {
	control := linkedPackages(t, buildWithoutCgo(t, cmdtest.Command{Name: "natsprobe", Target: "./testdata/natsprobe"}))
	if !linksPackage(control, natsClient) {
		t.Fatalf("control: a binary that calls nats.Connect links no function of %s, so the check cannot see one", natsClient)
	}
	for _, tags := range [][]string{nil, {"testhooks"}} {
		command := cmdtest.Command{Name: "envoy"}
		if len(tags) > 0 {
			command.Flags = []string{"-tags", strings.Join(tags, ",")}
		}
		envoy := linkedPackages(t, buildWithoutCgo(t, command))
		if !linksPackage(envoy, "github.com/sjawhar/envoy/clikit") {
			t.Fatalf("envoy (tags %q) links no clikit function: UNKNOWN", tags)
		}
		if linksPackage(envoy, natsClient) {
			t.Errorf("envoy (tags %q) links %s", tags, natsClient)
		}
	}
}

func TestServerPackagesLinkNoCobra(t *testing.T) {
	control := linkedPackages(t, cmdtest.Build(t, "envoy"))
	if !linksPackage(control, cobraPath) {
		t.Fatalf("control: envoy links no function of %s, so the check cannot see one", cobraPath)
	}
	probe := linkedPackages(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "serverprobe", Target: "./testdata/serverprobe"}))
	for _, pkg := range serverPackages {
		if !linksPackage(probe, pkg) {
			t.Fatalf("serverprobe links no function of %s: UNKNOWN", pkg)
		}
	}
	if linksPackage(probe, cobraPath) {
		t.Errorf("a binary that calls only %q links %s", serverPackages, cobraPath)
	}
}

func buildWithoutCgo(t *testing.T, command cmdtest.Command) string {
	t.Helper()
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		command.Env = append(os.Environ(), "CGO_ENABLED=0")
	}
	binary := cmdtest.BuildCommand(t, command)
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the build settings of %s: %v", binary, err)
	}
	cgo := "unset"
	for _, setting := range info.Settings {
		if setting.Key == "CGO_ENABLED" {
			cgo = setting.Value
		}
	}
	if cgo != "0" {
		t.Fatalf("%s was built with CGO_ENABLED %s, want 0, as the release builds it", binary, cgo)
	}
	return binary
}

func linkedPackages(t *testing.T, binary string) []string {
	t.Helper()
	file, err := elf.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pcln, text := file.Section(".gopclntab"), file.Section(".text")
	if pcln == nil || text == nil {
		t.Fatalf("%s has no Go function table or text section", binary)
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatalf("read Go function table from %s: %v", binary, err)
	}
	var packages []string
	for _, fn := range table.Funcs {
		packages = append(packages, strings.ReplaceAll(fn.PackageName(), "%2e", "."))
	}
	if !slices.Contains(packages, "main") {
		t.Fatalf("%s has no main package function: UNKNOWN", binary)
	}
	return packages
}

func linksPackage(packages []string, path string) bool {
	return slices.ContainsFunc(packages, func(pkg string) bool { return pkg == path || strings.HasPrefix(pkg, path+"/") })
}

// TestEnvoyLinksOnlyTheListedModules builds envoy as the release builds it, with CGO_ENABLED=0,
// and fails on each module it links that testdata/linked-modules.txt does not hold. It reads the
// modules of the build info when the binary carries them, and the packages of the function table
// always, since a Bazel build may carry no module list.
func TestEnvoyLinksOnlyTheListedModules(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "linked-modules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			listed = append(listed, line)
		}
	}
	if len(listed) == 0 {
		t.Fatal("testdata/linked-modules.txt lists no module: UNKNOWN")
	}
	for _, tags := range [][]string{nil, {"testhooks"}} {
		command := cmdtest.Command{Name: "envoy"}
		if len(tags) > 0 {
			command.Flags = []string{"-tags", strings.Join(tags, ",")}
		}
		binary := buildWithoutCgo(t, command)
		info, err := buildinfo.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range info.Deps {
			if !slices.Contains(listed, dep.Path) {
				t.Errorf("envoy (tags %q) links the module %s, which testdata/linked-modules.txt does not hold", tags, dep.Path)
			}
		}
		used := map[string]bool{}
		thirdParty := 0
		for _, pkg := range linkedPackages(t, binary) {
			first, _, _ := strings.Cut(pkg, "/")
			if !strings.Contains(first, ".") || strings.HasPrefix(pkg, "type:") || strings.HasPrefix(pkg, "go:") {
				continue
			}
			thirdParty++
			module := ""
			for _, candidate := range listed {
				if (pkg == candidate || strings.HasPrefix(pkg, candidate+"/")) && len(candidate) > len(module) {
					module = candidate
				}
			}
			if module == "" {
				t.Errorf("envoy (tags %q) links %s, of a module testdata/linked-modules.txt does not hold", tags, pkg)
				continue
			}
			used[module] = true
		}
		if thirdParty == 0 {
			t.Fatalf("envoy (tags %q) links no package outside the standard library: UNKNOWN", tags)
		}
		if len(info.Deps) == 0 {
			t.Logf("envoy (tags %q) carries no module list in its build info: the check reads its function table only", tags)
			continue
		}
		for _, module := range listed[1:] {
			if !slices.ContainsFunc(info.Deps, func(dep *debug.Module) bool { return dep.Path == module }) {
				t.Errorf("testdata/linked-modules.txt holds %s, which envoy (tags %q) does not link", module, tags)
			}
		}
	}
}

// newPackages are the package paths that the envoy command's change adds. R29 wants each named in
// the paths of its component's front matter under .dispatch/architecture.
var newPackages = []string{
	"packages/envoy/cmd/envoy",
	"packages/envoy/clikit",
	"packages/envoy/clikit/compat",
	"packages/envoy/clikit/problem",
	"packages/envoy/agentsession",
	"packages/envoy/agentsession/agentsessiontest",
	"packages/envoy/agentsocket",
	"packages/envoy/agentsocket/agentsockettest",
	"packages/envoy/envoyops",
	"packages/envoy/envoyops/envoyopstest",
	"packages/envoy/envoyops/envoyopstest/seam",
	"packages/envoy/envoysettings",
	"packages/envoy/listenerclient/listenerclienttest",
	"packages/envoy/slackpost",
}

func TestNewPackagesNameTheirArchitectureComponent(t *testing.T) {
	dir := testcheckout.In(t, "../../../../.dispatch/architecture")
	named := architecturePaths(t, dir)
	if !named["packages/envoy/cmd/listener"] {
		t.Fatalf("control: the notes in %s name %d paths and not packages/envoy/cmd/listener, which envoy-listener.md names: UNKNOWN", dir, len(named))
	}
	for _, path := range newPackages {
		if !named[path] {
			t.Errorf("no component note in %s names %s in its paths", dir, path)
		}
	}
}

func architecturePaths(t *testing.T, dir string) map[string]bool {
	t.Helper()
	notes, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(notes) == 0 {
		t.Fatalf("%s holds no note (%v): UNKNOWN", dir, err)
	}
	named := map[string]bool{}
	for _, note := range notes {
		data, err := os.ReadFile(note)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		inPaths := false
		for _, line := range lines[1:] {
			if line == "---" {
				break
			}
			switch {
			case strings.HasPrefix(line, "paths:"):
				inline := strings.TrimSpace(strings.TrimPrefix(line, "paths:"))
				inPaths = inline == ""
				for _, path := range strings.Split(strings.Trim(inline, "[]"), ",") {
					named[strings.TrimSpace(path)] = true
				}
			case inPaths && strings.HasPrefix(strings.TrimSpace(line), "- "):
				named[strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))] = true
			default:
				inPaths = false
			}
		}
	}
	return named
}
