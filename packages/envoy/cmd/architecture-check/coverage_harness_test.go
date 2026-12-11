// TestNotesCoverPackagesChild is the coverage helper of the audit harness's architecture scenario
// (packages/envoy/scripts/audit-check.sh architecture, which TestAuditRuntimeArchitecture in
// cmd/cipherd drives). The command proves that a note set is valid. It does not discover Go
// packages, and the importer stores a component's paths without matching them. So this helper
// owns the one coverage rule the harness observes: a component path covers a package directory
// when the path equals that directory or is its ancestor at a slash. Each path is literal: no
// glob expands, a backslash is no separator, and a file path does not cover the package that holds
// the file. The helper reads the notes with notes.ReadSet and notes.Parse, as the command does,
// with their bounds and their errors, so the harness judges coverage only of a set the command
// accepts. It lives in this command's tests, so no package of the broker imports the parser.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

// The helper's two inputs, both absolute paths: the note directory, and a file that names one
// package directory on each line, relative to the repository root.
const (
	coverageNotesEnv    = "ARCHITECTURE_COVERAGE_NOTES"
	coveragePackagesEnv = "ARCHITECTURE_COVERAGE_PACKAGES"
)

// coverageMark starts each line the helper writes for its driver, which reads the lines from the
// test's output events: "parsed <n> notes, <m> components", "parse problem <quoted problem>",
// "parse refused <n> problems", "covered <package> by <component>:<path>,...", "uncovered
// <package>" and "judged <n> packages, <u> uncovered". A refused parse writes no covered or
// uncovered line.
const coverageMark = "architecture-coverage: "

// TestNotesCoverPackagesChild judges whether the notes cover every package directory of the list.
// It fails at the parse phase, before it judges any package, when the command would refuse the
// set. It fails naming each package directory that no component path covers. With neither input
// set, it is an ordinary unit run of this package and skips. With one input set, it fails.
func TestNotesCoverPackagesChild(t *testing.T) {
	t.Parallel()
	notesDir, packagesFile := os.Getenv(coverageNotesEnv), os.Getenv(coveragePackagesEnv)
	if notesDir == "" && packagesFile == "" {
		t.Skip("the child of the audit harness's architecture scenario: it runs only with " + coverageNotesEnv + " and " + coveragePackagesEnv + " set")
	}
	for name, value := range map[string]string{coverageNotesEnv: notesDir, coveragePackagesEnv: packagesFile} {
		if !filepath.IsAbs(value) {
			t.Fatalf("%s must be an absolute path, and is %q", name, value)
		}
	}
	model, held, problems := readNoteModel(notesDir)
	if len(problems) > 0 {
		for _, problem := range problems {
			t.Errorf("%sparse problem %q", coverageMark, problem.Error())
		}
		t.Fatalf("%sparse refused %d problems", coverageMark, len(problems))
	}
	t.Logf("%sparsed %d notes, %d components", coverageMark, held, len(model.Components))
	packages, err := readPackageDirs(packagesFile)
	if err != nil {
		t.Fatalf("%s: %v", coveragePackagesEnv, err)
	}
	uncovered := 0
	for _, dir := range packages {
		if by := coveringPaths(model, dir); len(by) > 0 {
			t.Logf("%scovered %s by %s", coverageMark, dir, strings.Join(by, ","))
			continue
		}
		uncovered++
		t.Errorf("%suncovered %s", coverageMark, dir)
	}
	t.Logf("%sjudged %d packages, %d uncovered", coverageMark, len(packages), uncovered)
}

// readNoteModel reads the note set of dir as the command does: notes.ReadSet with notes.IsNote,
// then notes.Parse. It answers the model, the number of notes held, and each problem that refuses
// the set: each bound's refusal (notes.SizeRefusal), a directory that does not exist, cannot be
// read or holds no note, and each problem of notes.Parse.
func readNoteModel(dir string) (notes.Model, int, []error) {
	set, err := notes.ReadSet(os.DirFS(dir), dir, notes.IsNote)
	var refused *notes.SizeRefusal
	switch {
	case errors.As(err, &refused):
		return notes.Model{}, refused.Held, refused.Problems
	case err != nil:
		return notes.Model{}, 0, []error{fmt.Errorf("%s: %w", dir, err)}
	case len(set.Files) == 0:
		return notes.Model{}, 0, []error{fmt.Errorf("%s: holds no note", dir)}
	}
	model, err := notes.Parse(set.Files)
	if err != nil {
		return notes.Model{}, len(set.Files), problems(err)
	}
	return model, len(set.Files), nil
}

// readPackageDirs reads the package list: one directory on each line, relative to the repository
// root, as notes.Parse requires of a component path (no leading /, no empty, . or .. segment), with
// no backslash and no white space. An empty list, or a directory named twice, is refused, since a
// list that names nothing proves no coverage.
func readPackageDirs(path string) ([]string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		if !packageDir(line) {
			return nil, fmt.Errorf("line %q is not a package directory relative to the repository root", line)
		}
		if slices.Contains(dirs, line) {
			return nil, fmt.Errorf("names %s twice", line)
		}
		dirs = append(dirs, line)
	}
	if len(dirs) == 0 {
		return nil, errors.New("names no package directory")
	}
	return dirs, nil
}

// packageDir reports whether line is a directory relative to the repository root.
func packageDir(line string) bool {
	if line == "" || strings.HasPrefix(line, "/") || strings.ContainsAny(line, "\\ \t\r") {
		return false
	}
	for _, segment := range strings.Split(line, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// coveringPaths answers each "<component>:<path>" of the model whose path covers the package
// directory dir: the path equals dir, or dir starts with the path and a slash. The components are
// in id order, as notes.Parse sorts them, and each one's paths in the order its note lists them.
func coveringPaths(model notes.Model, dir string) []string {
	var by []string
	for _, component := range model.Components {
		for _, path := range component.Paths {
			if path == dir || strings.HasPrefix(dir, path+"/") {
				by = append(by, component.ID+":"+path)
			}
		}
	}
	return by
}

// A path covers a package directory only when it equals the directory or is its ancestor at a
// slash. Each path is literal: a sibling that shares the directory's first letters, a glob, a path
// with a backslash and a file of the package each cover nothing.
func TestAPathCoversAPackageOnlyAsItsDirectoryOrAnAncestorAtASlash(t *testing.T) {
	t.Parallel()
	const dir = "packages/envoy/internal/cipher/audit"
	for _, row := range []struct {
		path   string
		covers bool
	}{
		{"packages/envoy/internal/cipher/audit", true},
		{"packages/envoy/internal/cipher", true},
		{"packages/envoy", true},
		{"packages", true},
		{"packages/envoy/internal/cipher/aud", false},
		{"packages/env", false},
		{"packages/envoy/internal/cipher/audit/events.go", false},
		{"packages/envoy/internal/cipher/audit/sub", false},
		{"packages/envoy/internal/cipher/*", false},
		{"packages/envoy/**", false},
		{`packages\envoy\internal\cipher\audit`, false},
		{`packages/envoy\internal/cipher/audit`, false},
		{"packages/envoy/internal/cipher/auditexport", false},
	} {
		model := notes.Model{Components: []notes.Component{{ID: "owner", Paths: []string{row.path}}}}
		got := coveringPaths(model, dir)
		if want := row.covers; (len(got) > 0) != want {
			t.Errorf("path %q covers %s: %v, want %t", row.path, dir, got, want)
		}
	}
	model := notes.Model{Components: []notes.Component{
		{ID: "cipher", Paths: []string{"packages/envoy/internal/cipher/audit/doc.go", "packages/envoy/internal/cipher"}},
		{ID: "envoy", Paths: []string{"packages/envoy"}},
	}}
	if got, want := coveringPaths(model, dir), []string{"cipher:packages/envoy/internal/cipher", "envoy:packages/envoy"}; !slices.Equal(got, want) {
		t.Errorf("covering paths %q, want %q", got, want)
	}
}

// The package list names only directories relative to the repository root, each once, and at
// least one.
func TestThePackageListRefusesWhatIsNoRepositoryDirectory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, content string
		want          []string
	}{
		{"two directories", "packages/envoy/internal/cipher/audit\npackages/envoy/cmd/cipherd\n", []string{"packages/envoy/internal/cipher/audit", "packages/envoy/cmd/cipherd"}},
		{"no final line break", "packages/envoy/cmd/cipherd", []string{"packages/envoy/cmd/cipherd"}},
		{"an empty file", "", nil},
		{"an absolute path", "/packages/envoy\n", nil},
		{"a .. segment", "packages/envoy/../daemon\n", nil},
		{"a . segment", "./packages/envoy\n", nil},
		{"a trailing slash", "packages/envoy/\n", nil},
		{"an empty line", "packages/envoy\n\npackages/daemon\n", nil},
		{"a backslash", `packages\envoy` + "\n", nil},
		{"a space", "packages/envoy cipher\n", nil},
		{"a carriage return", "packages/envoy\r\n", nil},
		{"a directory twice", "packages/envoy\npackages/envoy\n", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "packages.txt")
			writeFile(t, path, []byte(row.content))
			got, err := readPackageDirs(path)
			if row.want == nil {
				if err == nil {
					t.Errorf("readPackageDirs(%q) = %q, want a refusal", row.content, got)
				}
				return
			}
			if err != nil || !slices.Equal(got, row.want) {
				t.Errorf("readPackageDirs(%q) = %q, %v; want %q", row.content, got, err, row.want)
			}
		})
	}
}
