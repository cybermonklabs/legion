package main

import (
	"debug/buildinfo"
	"debug/elf"
	"debug/gosym"
	"io/fs"
	"maps"
	"os"
	"path"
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

const envoyModule = "packages/envoy"

// TestEachEnvoyPackageFallsUnderAnArchitectureComponent is c-types part (6): each Go package
// directory under packages/envoy, found by walking the tree (testdata and the directories that Go
// ignores left out), falls under an entry of the paths of a note in .dispatch/architecture. An entry
// names its directory and everything under it, but packages/envoy, the module's root, names only its
// own directory; an entry with *, ? or [ is a glob, in which ** stands for any number of directories,
// and names what it matches and everything under that. Under Bazel the test reads the notes and the
// Go files of the target's data (//:dispatch_architecture, //packages/envoy:go_import_tree) and no
// other file, so a walk of a tree that the target does not declare finds nothing and fails UNKNOWN.
func TestEachEnvoyPackageFallsUnderAnArchitectureComponent(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	dir := filepath.Join(root, ".dispatch", "architecture")
	entries := architecturePaths(t, dir)
	if !slices.Contains(entries, "packages/envoy/cmd/listener") {
		t.Fatalf("control: the notes in %s name %d paths and not packages/envoy/cmd/listener, which envoy-listener.md names: UNKNOWN", dir, len(entries))
	}
	packages := goPackageDirs(t, root, envoyModule)
	for _, want := range []string{"packages/envoy/cmd/envoy", "packages/envoy/cmd/listener"} {
		if !slices.Contains(packages, want) {
			t.Fatalf("control: the walk of %s found %d Go package directories and not %s: UNKNOWN", filepath.Join(root, envoyModule), len(packages), want)
		}
	}
	for _, pkg := range packages {
		if !slices.ContainsFunc(entries, func(entry string) bool { return entryCovers(entry, pkg) }) {
			t.Errorf("no note in .dispatch/architecture names %s, or a directory above it other than %s, in its paths", pkg, envoyModule)
		}
	}
}

// TestAnArchitectureEntryCoversItsSubtreeOrWhatItsGlobMatches holds entryCovers to the rule of
// TestEachEnvoyPackageFallsUnderAnArchitectureComponent, with the known false positive: a package
// under a glob such as packages/envoy/cmd/envoy/** is covered.
func TestAnArchitectureEntryCoversItsSubtreeOrWhatItsGlobMatches(t *testing.T) {
	for _, tc := range []struct {
		entry, dir string
		want       bool
	}{
		{"packages/envoy/cmd/envoy", "packages/envoy/cmd/envoy", true},
		{"packages/envoy/cmd/envoy", "packages/envoy/cmd/envoy/internal/refpages", true},
		{"packages/envoy/cmd/envoy", "packages/envoy/cmd/envoyx", false},
		{"packages/envoy", "packages/envoy", true},
		{"packages/envoy", "packages/envoy/cmd/agent-host", false},
		{"packages/envoy/cmd/envoy/**", "packages/envoy/cmd/envoy", true},
		{"packages/envoy/cmd/envoy/**", "packages/envoy/cmd/envoy/internal/refpages", true},
		{"packages/envoy/cmd/envoy/**", "packages/envoy/cmd/agent-host", false},
		{"packages/envoy/**/refpages", "packages/envoy/cmd/envoy/internal/refpages", true},
		{"packages/envoy/cmd/cipher*", "packages/envoy/cmd/cipherd", true},
		{"packages/envoy/cmd/cipher*", "packages/envoy/cmd/cipherd/internal/x", true},
		{"packages/envoy/cmd/cipher*", "packages/envoy/cmd/agent-host", false},
		{"packages/envoy/**", "packages/envoy/cmd/agent-host", true},
		{"", "packages/envoy/cmd/agent-host", false},
	} {
		if got := entryCovers(tc.entry, tc.dir); got != tc.want {
			t.Errorf("entryCovers(%q, %q) = %t, want %t", tc.entry, tc.dir, got, tc.want)
		}
	}
}

func entryCovers(entry, dir string) bool {
	if entry == "" {
		return false
	}
	if !strings.ContainsAny(entry, "*?[") {
		return dir == entry || entry != envoyModule && strings.HasPrefix(dir, entry+"/")
	}
	pattern, parts := strings.Split(entry, "/"), strings.Split(dir, "/")
	for n := len(parts); n > 0; n-- {
		if globMatch(pattern, parts[:n]) {
			return true
		}
	}
	return false
}

func globMatch(pattern, parts []string) bool {
	if len(pattern) == 0 {
		return len(parts) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(parts); i++ {
			if globMatch(pattern[1:], parts[i:]) {
				return true
			}
		}
		return false
	}
	if len(parts) == 0 {
		return false
	}
	matched, err := path.Match(pattern[0], parts[0])
	return err == nil && matched && globMatch(pattern[1:], parts[1:])
}

func goPackageDirs(t *testing.T, root, module string) []string {
	t.Helper()
	found := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(root, module), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := entry.Name()
		if entry.IsDir() {
			if name != filepath.Join(root, module) && (base == "testdata" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(base, ".go") {
			rel, err := filepath.Rel(root, filepath.Dir(name))
			if err != nil {
				return err
			}
			found[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v: UNKNOWN", filepath.Join(root, module), err)
	}
	if len(found) == 0 {
		t.Fatalf("the walk of %s found no Go package directory: UNKNOWN", filepath.Join(root, module))
	}
	return slices.Sorted(maps.Keys(found))
}

func architecturePaths(t *testing.T, dir string) []string {
	t.Helper()
	notes, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(notes) == 0 {
		t.Fatalf("%s holds no note (%v): UNKNOWN", dir, err)
	}
	var entries []string
	add := func(entry string) {
		if entry = strings.Trim(strings.TrimSpace(entry), `"'`); entry != "" {
			entries = append(entries, entry)
		}
	}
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
				for _, entry := range strings.Split(strings.Trim(inline, "[]"), ",") {
					add(entry)
				}
			case inPaths && strings.HasPrefix(strings.TrimSpace(line), "- "):
				add(strings.TrimPrefix(strings.TrimSpace(line), "- "))
			default:
				inPaths = false
			}
		}
	}
	return entries
}
