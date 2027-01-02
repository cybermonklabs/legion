package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const envoyModulePath = "github.com/sjawhar/envoy"

// TestContractReadsForbidigoLinux is c-contract-reads part (1) for GOOS=linux with no build tag:
// golangci-lint with the forbidigo rule of the root .golangci.yml over each package of this module
// that the envoy program links (go list -deps ./cmd/envoy, with and without -tags testhooks, on
// linux and darwin), and the rule's path list names exactly those packages. The other GOOS and tag
// sets are the tests that follow, one golangci-lint run each, so that each fits the test budget
// alone. Each needs go and golangci-lint on PATH; where either is missing, or go list names no
// package, it fails as UNKNOWN. Bazel runs each as its own target, envoy_forbidigo_<part>_test.
func TestContractReadsForbidigoLinux(t *testing.T) { contractReadsForbidigo(t, "linux", "") }

// TestContractReadsForbidigoLinuxTesthooks is TestContractReadsForbidigoLinux with -tags testhooks.
func TestContractReadsForbidigoLinuxTesthooks(t *testing.T) {
	contractReadsForbidigo(t, "linux", "testhooks")
}

// TestContractReadsForbidigoDarwin is TestContractReadsForbidigoLinux for GOOS=darwin.
func TestContractReadsForbidigoDarwin(t *testing.T) { contractReadsForbidigo(t, "darwin", "") }

// TestContractReadsForbidigoDarwinTesthooks is TestContractReadsForbidigoDarwin with -tags testhooks.
func TestContractReadsForbidigoDarwinTesthooks(t *testing.T) {
	contractReadsForbidigo(t, "darwin", "testhooks")
}

func contractReadsForbidigo(t *testing.T, goos, tags string) {
	module := filepath.Join(testcheckout.Dir(t), "..", "..")
	config := filepath.Join(module, "..", "..", ".golangci.yml")
	lint, err := exec.LookPath("golangci-lint")
	if err != nil {
		t.Fatalf("UNKNOWN: golangci-lint is not on PATH (%v), so no package was linted", err)
	}
	dirs := linkedPackageDirs(t, module)
	text, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	declared, err := forbidigoPaths(string(text))
	if err != nil {
		t.Fatalf("%s: %v", config, err)
	}
	if !slices.Equal(dirs, declared) {
		t.Fatalf("the forbidigo path list of %s differs from the packages that go list names:\n%s", config, listDiff(dirs, declared))
	}
	files := 0
	for _, dir := range dirs {
		files += len(goFiles(t, filepath.Join(module, dir), false))
	}
	t.Logf("forbidigo reads %d packages, %d non-test Go files", len(dirs), files)
	if files == 0 {
		t.Fatal("UNKNOWN: the packages hold no Go file, so the lint would read nothing")
	}
	args := []string{"run", "--config", config, "--enable-only", "forbidigo", "--allow-parallel-runners"}
	if tags != "" {
		args = append(args, "--build-tags", tags)
	}
	for _, dir := range dirs {
		args = append(args, "./"+dir)
	}
	cmd := exec.Command(lint, args...)
	cmd.Dir = module
	cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0", "GOLANGCI_LINT_CACHE="+t.TempDir())
	out, err := cmd.CombinedOutput()
	t.Logf("golangci-lint run --enable-only forbidigo, GOOS=%s, build tags %q: %v", goos, tags, err)
	if err != nil {
		t.Errorf("forbidigo, GOOS=%s, build tags %q, failed: %v\n%s", goos, tags, err, out)
	}
}

// TestTestFilesOfTheLinkedPackagesStayShort is c-requests part (5): no test file of a package that
// the envoy program links has more than 1,500 lines. The packages are each package of this module
// that go list -deps ./cmd/envoy names, with and without -tags testhooks, on linux and darwin. It
// needs go on PATH; where go list names no package, or the packages hold no test file, it fails
// as UNKNOWN. Bazel runs it as envoy_testlines_test.
func TestTestFilesOfTheLinkedPackagesStayShort(t *testing.T) {
	module := filepath.Join(testcheckout.Dir(t), "..", "..")
	files, over := 0, 0
	dirs := linkedPackageDirs(t, module)
	for _, dir := range dirs {
		for _, file := range goFiles(t, filepath.Join(module, dir), true) {
			files++
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if lines := strings.Count(string(data), "\n"); lines > 1500 {
				over++
				t.Errorf("%s has %d lines, more than 1500", file, lines)
			}
		}
	}
	t.Logf("read %d packages, %d test files; %d over 1500 lines", len(dirs), files, over)
	if files == 0 {
		t.Fatal("UNKNOWN: the packages hold no test file, so no line count was read")
	}
}

func linkedPackageDirs(t *testing.T, module string) []string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("UNKNOWN: go is not on PATH (%v), so no package was listed", err)
	}
	set := map[string]bool{}
	for _, tags := range []string{"", "testhooks"} {
		for _, goos := range []string{"linux", "darwin"} {
			cmd := exec.Command("go", "list", "-deps", "-tags", tags, "-f", `{{if .Module}}{{if eq .Module.Path "`+envoyModulePath+`"}}{{.ImportPath}}{{end}}{{end}}`, "./cmd/envoy")
			cmd.Dir = module
			cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("go list -deps ./cmd/envoy, GOOS=%s, tags %q: %v", goos, tags, err)
			}
			listed := strings.Fields(string(out))
			t.Logf("go list -deps ./cmd/envoy, GOOS=%s, tags %q: %d packages of %s", goos, tags, len(listed), envoyModulePath)
			if len(listed) == 0 {
				t.Fatalf("UNKNOWN: go list named no package of %s, so nothing was read", envoyModulePath)
			}
			for _, path := range listed {
				rest, ok := strings.CutPrefix(path, envoyModulePath+"/")
				if !ok {
					t.Fatalf("go list named %s, which is no package below %s", path, envoyModulePath)
				}
				set[rest] = true
			}
		}
	}
	dirs := make([]string, 0, len(set))
	for dir := range set {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return dirs
}

func goFiles(t *testing.T, dir string, tests bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && strings.HasSuffix(name, ".go") && strings.HasSuffix(name, "_test.go") == tests {
			files = append(files, filepath.Join(dir, name))
		}
	}
	return files
}

func forbidigoPaths(config string) ([]string, error) {
	const prefix = "^(packages/envoy/)?("
	var found []string
	for line := range strings.Lines(config) {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "path-except:")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `'"`)
		list, ok := strings.CutPrefix(value, prefix)
		if !ok {
			continue
		}
		list, _, ok = strings.Cut(list, ")/")
		if !ok {
			return nil, fmt.Errorf("the path-except %q has no closing )/", value)
		}
		found = append(found, strings.Split(list, "|")...)
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no path-except of the form %q[...])/, so no package list was read", prefix)
	}
	slices.Sort(found)
	return slices.Compact(found), nil
}

func listDiff(listed, declared []string) string {
	var lines []string
	for _, dir := range listed {
		if !slices.Contains(declared, dir) {
			lines = append(lines, "< "+dir+" (go list only)")
		}
	}
	for _, dir := range declared {
		if !slices.Contains(listed, dir) {
			lines = append(lines, "> "+dir+" (.golangci.yml only)")
		}
	}
	return strings.Join(lines, "\n")
}
