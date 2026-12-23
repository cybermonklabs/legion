package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const golangciPinFile = "tools/quality/internal/tools/golangci.go"

const golangciName = "golangci-lint"

var (
	golangciPinLine = regexp.MustCompile(`(?m)^const GolangciVersion = "(v[0-9]+\.[0-9]+\.[0-9]+)"$`)
	releaseNumber   = regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+)(?:[-+].*)?$`)
	depguardText    = regexp.MustCompile(`(?s)^import '([^']*)' is not allowed from list '([^']*)'(?:: .*)?$`)
)

type golangci struct {
	path, version string
}

func golangciPin(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(golangciPinFile)))
	if err != nil {
		return "", fmt.Errorf("read the pin of golangci-lint: %w", err)
	}
	m := golangciPinLine.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("%s holds no line const GolangciVersion = \"v<version>\", which pins golangci-lint's release", golangciPinFile)
	}
	return string(m[1]), nil
}

func findGolangci(repo repository, flagPath, pathList string) (golangci, error) {
	pin, err := golangciPin(repo.root)
	if err != nil {
		return golangci{}, err
	}
	exe := flagPath
	switch {
	case exe == "":
		if exe, err = lookPath(golangciName, pathList); err != nil {
			return golangci{}, fmt.Errorf("%w; dispatch-modules runs golangci-lint at the release that %s pins, %s: put it on PATH or name it with --golangci-lint <path>", err, golangciPinFile, pin)
		}
	case !filepath.IsAbs(exe):
		exe = filepath.Join(repo.envoy, exe)
	}
	stdout, stderr, exit, err := command(repo.envoy, nil, exe, "version", "--short")
	if err != nil {
		return golangci{}, fmt.Errorf("golangci-lint at %s fails: %w", exe, err)
	}
	if exit != 0 {
		return golangci{}, fmt.Errorf("golangci-lint at %s fails: %s version --short exited %d: %s", exe, exe, exit, lastLines(string(stderr), 20))
	}
	version := strings.TrimSpace(string(stdout))
	m := releaseNumber.FindStringSubmatch(version)
	if m == nil {
		return golangci{}, fmt.Errorf("golangci-lint at %s prints the version %q, which holds no release number, and %s pins %s", exe, version, golangciPinFile, pin)
	}
	if m[1] != strings.TrimPrefix(pin, "v") {
		return golangci{}, fmt.Errorf("golangci-lint at %s is the release %s (it prints %q), and %s pins %s: dispatch-modules runs the pinned release", exe, m[1], version, golangciPinFile, pin)
	}
	return golangci{path: exe, version: version}, nil
}

func lookPath(name, pathList string) (string, error) {
	for _, dir := range filepath.SplitList(pathList) {
		if !filepath.IsAbs(dir) {
			continue
		}
		file := filepath.Join(dir, name)
		if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return file, nil
		}
	}
	return "", fmt.Errorf("no %s on PATH (%s), and no --golangci-lint <path> names one", name, pathList)
}

func (p *proof) lintProof(run *proofRun, exe string) ([]string, error) {
	problems, err := p.loadCheck(run)
	if err != nil {
		return nil, err
	}
	for _, rows := range contextRows(run.Rows) {
		linted, err := p.lintContext(run, exe, rows[0].GOOS, rows[0].GOARCH, rows)
		if err != nil {
			return nil, err
		}
		problems = append(problems, linted...)
	}
	return problems, nil
}

func (p *proof) loadCheck(run *proofRun) ([]string, error) {
	var problems []string
	for _, rows := range contextRows(run.Rows) {
		loaded, err := p.loadContext(run, rows[0].GOOS, rows[0].GOARCH, rows)
		if err != nil {
			return nil, err
		}
		problems = append(problems, loaded...)
	}
	return problems, nil
}

func contextRows(rows []*proofRow) [][]*proofRow {
	groups := map[string][]*proofRow{}
	for _, r := range rows {
		groups[r.context()] = append(groups[r.context()], r)
	}
	var out [][]*proofRow
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		out = append(out, groups[key])
	}
	return out
}

func contextEnv(goos, goarch string) []string {
	return append([]string{"GOWORK=off"}, contextVars(goos, goarch)...)
}

func contextLabel(goos, goarch string) string {
	if c := contextName(goos, goarch); c != "" {
		return " under " + c
	}
	return ""
}

func fixturePatterns(rows []*proofRow) []string {
	var patterns []string
	for _, r := range rows {
		rel, _ := tables.EnvoyRel(path.Dir(r.File))
		pattern := "./" + rel
		if rel == "" {
			pattern = "."
		}
		if !slices.Contains(patterns, pattern) {
			patterns = append(patterns, pattern)
		}
	}
	slices.Sort(patterns)
	return patterns
}

func fixtureImportPaths(modulePath string, rows []*proofRow) []string {
	var paths []string
	for _, r := range rows {
		paths = append(paths, envoyImportPath(modulePath, path.Dir(r.File)))
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func command(dir string, env []string, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return stdout.Bytes(), stderr.Bytes(), 0, nil
	case errors.As(err, &exitErr) && exitErr.Exited():
		return stdout.Bytes(), stderr.Bytes(), exitErr.ExitCode(), nil
	default:
		return nil, nil, 0, fmt.Errorf("run %s %s in %s: %w", name, strings.Join(args, " "), dir, err)
	}
}

func (p *proof) loadContext(run *proofRun, goos, goarch string, rows []*proofRow) ([]string, error) {
	envoy := filepath.Join(run.Root, tables.EnvoyTree)
	args := append([]string{"list", "-e", goListJSON, "-deps"}, fixtureImportPaths(p.repo.modulePath, rows)...)
	label := contextLabel(goos, goarch)
	out, stderr, exit, err := command(envoy, contextEnv(goos, goarch), "go", args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return runProblems(run, fmt.Sprintf("go list -e %s -deps%s over the run's fixture packages exited %d: %s", goListJSON, label, exit, lastLines(string(stderr), 20))), nil
	}
	problems, err := loadProblems(p.repo.modulePath, label, rows, out)
	if err != nil {
		return runProblems(run, err.Error()), nil
	}
	return runProblems(run, problems...), nil
}

func runProblems(run *proofRun, problems ...string) []string {
	for i := range problems {
		problems[i] = fmt.Sprintf("run %d: ", run.Number) + problems[i]
	}
	return problems
}

type goListPackage struct {
	ImportPath     string
	Incomplete     bool
	GoFiles        []string
	IgnoredGoFiles []string
	Error          *goListError
	DepsErrors     []*goListError
}

var goListJSON = func() string {
	t := reflect.TypeFor[goListPackage]()
	var fields []string
	for i := range t.NumField() {
		if field := t.Field(i); field.IsExported() {
			fields = append(fields, field.Name)
		}
	}
	return "-json=" + strings.Join(append(fields, "EmbedFiles"), ",")
}()

type goListError struct {
	ImportStack []string
	Err         string
}

func (pkg *goListPackage) broken() bool {
	return pkg.Incomplete || pkg.Error != nil || len(pkg.DepsErrors) > 0
}

func (pkg *goListPackage) errors() []string {
	var errs []string
	if pkg.Error != nil {
		errs = append(errs, oneLine(pkg.Error.Err))
	}
	for _, e := range pkg.DepsErrors {
		errs = append(errs, oneLine(e.Err))
	}
	return errs
}

func loadProblems(modulePath, label string, rows []*proofRow, out []byte) ([]string, error) {
	pkgs := map[string]*goListPackage{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg goListPackage
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list -e %s -deps%s printed what does not parse: %w", goListJSON, label, err)
		}
		pkgs[pkg.ImportPath] = &pkg
	}
	byPackage := map[string][]*proofRow{}
	for _, r := range rows {
		importPath := envoyImportPath(modulePath, path.Dir(r.File))
		byPackage[importPath] = append(byPackage[importPath], r)
	}
	var problems []string
	fail := func(r *proofRow, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("the row %q: ", r.Name)+fmt.Sprintf(format, args...))
	}
	for _, importPath := range slices.Sorted(maps.Keys(byPackage)) {
		pkgRows := byPackage[importPath]
		pkg := pkgs[importPath]
		if pkg == nil {
			for _, r := range pkgRows {
				fail(r, "go list%s prints no package %s, which holds %s", label, importPath, r.File)
			}
			continue
		}
		for _, r := range pkgRows {
			name := path.Base(r.File)
			switch {
			case slices.Contains(pkg.GoFiles, name):
			case slices.Contains(pkg.IgnoredGoFiles, name):
				fail(r, "the build%s leaves out %s: go list puts it among %s's IgnoredGoFiles, not its GoFiles %v", label, r.File, importPath, pkg.GoFiles)
			default:
				fail(r, "go list%s gives %s no file %s among its GoFiles %v", label, importPath, name, pkg.GoFiles)
			}
		}
		explained := false
		for _, r := range pkgRows {
			for _, imp := range r.Imports {
				if reason := importFailure(pkg, pkgs[imp], imp); reason != "" {
					explained = true
					fail(r, "its import of %s does not load%s: %s", imp, label, reason)
				}
			}
		}
		if !explained && pkg.broken() {
			for _, r := range pkgRows {
				fail(r, "go list%s loads its package %s incomplete: %s", label, importPath, strings.Join(pkg.errors(), "; "))
			}
		}
	}
	return problems, nil
}

func importFailure(pkg, dep *goListPackage, imp string) string {
	if dep != nil && dep.broken() {
		if errs := dep.errors(); len(errs) > 0 {
			return strings.Join(errs, "; ")
		}
		return "go list loads it incomplete"
	}
	for _, e := range pkg.DepsErrors {
		if slices.Contains(e.ImportStack[min(1, len(e.ImportStack)):], imp) || slices.Contains(strings.FieldsFunc(e.Err, func(r rune) bool {
			return strings.ContainsRune(" \t\n\"'`:;,()", r)
		}), imp) {
			return oneLine(e.Err)
		}
	}
	return ""
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

func (p *proof) lintContext(run *proofRun, exe, goos, goarch string, rows []*proofRow) ([]string, error) {
	report, err := os.CreateTemp(filepath.Dir(run.Root), fmt.Sprintf("run%d-golangci-lint-*.json", run.Number))
	if err != nil {
		return nil, err
	}
	reportPath, err := filepath.Abs(report.Name())
	if err := errors.Join(err, report.Close()); err != nil {
		return nil, err
	}
	defer os.Remove(reportPath)
	args := append([]string{"run", "-c", lintFile, "--enable-only", "depguard", "--output.json.path", reportPath, "--output.text.path", "stderr"}, fixturePatterns(rows)...)
	_, stderr, exit, err := command(filepath.Join(run.Root, tables.EnvoyTree), contextEnv(goos, goarch), exe, args...)
	if err != nil {
		return nil, err
	}
	var data []byte
	if exit == 0 || exit == 1 {
		if data, err = os.ReadFile(reportPath); err != nil {
			return nil, err
		}
	}
	label := contextLabel(goos, goarch)
	findings, err := readReport(exit, data, stderr, run.WriteRules)
	if err != nil {
		return runProblems(run, fmt.Sprintf("golangci-lint%s: %v", label, err)), nil
	}
	return runProblems(run, compareReport(label, rows, findings)...), nil
}

type reportFinding struct {
	File, Import, Rule string
}

func readReport(exit int, report, stderr []byte, rules []string) ([]reportFinding, error) {
	if exit != 0 && exit != 1 {
		return nil, fmt.Errorf("golangci-lint exited %d: %s", exit, lastLines(string(stderr), 20))
	}
	var parsed struct {
		Issues *[]struct {
			FromLinter string
			Text       string
			Pos        struct {
				Filename string
				Line     int
			}
		}
	}
	if err := json.Unmarshal(report, &parsed); err != nil {
		return nil, fmt.Errorf("golangci-lint's JSON report does not parse: %w", err)
	}
	if parsed.Issues == nil {
		return nil, errors.New("golangci-lint's JSON report holds no Issues list")
	}
	var findings []reportFinding
	var typecheck []string
	for _, issue := range *parsed.Issues {
		name := path.Clean(filepath.ToSlash(issue.Pos.Filename))
		if filepath.IsAbs(issue.Pos.Filename) || name == ".." || strings.HasPrefix(name, "../") {
			return nil, fmt.Errorf("golangci-lint named the file %s, which is outside %s", issue.Pos.Filename, tables.EnvoyTree)
		}
		file := path.Join(tables.EnvoyTree, name)
		switch issue.FromLinter {
		case "typecheck":
			typecheck = append(typecheck, fmt.Sprintf("%s:%d: %s", file, issue.Pos.Line, strings.TrimSpace(issue.Text)))
			continue
		case "depguard":
		default:
			continue
		}
		m := depguardText.FindStringSubmatch(issue.Text)
		if m == nil {
			return nil, fmt.Errorf("depguard's finding %q at %s:%d is not of the form import '<package>' is not allowed from list '<rule>'", issue.Text, file, issue.Pos.Line)
		}
		if slices.Contains(rules, m[2]) {
			findings = append(findings, reportFinding{File: file, Import: m[1], Rule: m[2]})
		}
	}
	if len(typecheck) > 0 {
		return nil, errors.New("golangci-lint could not type-check its input: " + strings.Join(typecheck, "; "))
	}
	return findings, nil
}

func compareReport(label string, rows []*proofRow, findings []reportFinding) []string {
	type refusal struct{ imp, rule string }
	byFile := map[string][]*proofRow{}
	for _, r := range rows {
		byFile[r.File] = append(byFile[r.File], r)
	}
	got := map[string]map[refusal]bool{}
	for _, f := range findings {
		if _, fixture := byFile[f.File]; !fixture {
			continue
		}
		if got[f.File] == nil {
			got[f.File] = map[refusal]bool{}
		}
		got[f.File][refusal{f.Import, f.Rule}] = true
	}
	var problems []string
	for _, file := range slices.Sorted(maps.Keys(byFile)) {
		fileRows := byFile[file]
		expected := map[refusal]bool{}
		for _, r := range fileRows {
			for _, imp := range r.Imports {
				for _, rule := range r.Expected(imp) {
					expected[refusal{imp, rule}] = true
					if !got[file][refusal{imp, rule}] {
						problems = append(problems, fmt.Sprintf("the row %q: the report%s holds no refusal of %s by %s in %s", r.Name, label, imp, rule, file))
					}
				}
			}
		}
		for _, f := range slices.SortedFunc(maps.Keys(got[file]), func(a, b refusal) int {
			return strings.Compare(a.imp+" "+a.rule, b.imp+" "+b.rule)
		}) {
			if expected[f] {
				continue
			}
			planting := slices.DeleteFunc(slices.Clone(fileRows), func(r *proofRow) bool { return !slices.Contains(r.Imports, f.imp) })
			if len(planting) == 0 {
				planting = fileRows
			}
			for _, r := range planting {
				problems = append(problems, fmt.Sprintf("the row %q: the report%s refuses %s by %s in %s, and the row expects %s for it", r.Name, label, f.imp, f.rule, file, verdict(r.Expected(f.imp))))
			}
		}
	}
	return problems
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
