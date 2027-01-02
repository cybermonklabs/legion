package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var environmentReads = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ"},
	"syscall": {"Getenv", "Environ"},
}

func environmentReadsIn(dir string, allowed ...string) (files []string, reads []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, name)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		locals := map[string]string{}
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if _, watched := environmentReads[path]; !watched {
				continue
			}
			local := path
			if spec.Name != nil {
				local = spec.Name.Name
			}
			if local == "." {
				reads = append(reads, fmt.Sprintf("%s: imports %s with a dot", fset.Position(spec.Pos()), path))
			}
			locals[local] = path
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := selector.X.(*ast.Ident)
			if !ok {
				return true
			}
			path, imported := locals[ident.Name]
			if !imported || !slices.Contains(environmentReads[path], selector.Sel.Name) || (path == "syscall" && slices.Contains(allowed, name)) {
				return true
			}
			reads = append(reads, fmt.Sprintf("%s: %s.%s", fset.Position(selector.Pos()), path, selector.Sel.Name))
			return true
		})
	}
	return files, reads, nil
}

type environmentReadLocation struct {
	dir     string
	allowed []string
	holds   string
}

func TestNoEnvironmentReadsOutsideTheAccessor(t *testing.T) {
	checkEnvironmentReadLocations(t, []environmentReadLocation{
		{testcheckout.In(t, "."), nil, "main.go"},
		{testcheckout.In(t, "../../clikit"), []string{"settings.go"}, "settings.go"},
		{testcheckout.In(t, "../../envoyops"), nil, "envoyops.go"},
		{testcheckout.In(t, "../../envoyops/envoyopstest/seam"), nil, "seam.go"},
	})
}

func TestDispatchLauncherNoDirectEnvironmentReads(t *testing.T) {
	checkEnvironmentReadLocations(t, []environmentReadLocation{
		{testcheckout.In(t, "../../internal/dispatchdaemon"), nil, "client.go"},
		{testcheckout.In(t, "../../dispatchlauncher"), nil, "socket.go"},
		{testcheckout.In(t, "../../internal/dispatchcli/launchercmd"), nil, "add.go"},
	})
}

func checkEnvironmentReadLocations(t *testing.T, locations []environmentReadLocation) {
	t.Helper()
	for _, tc := range locations {
		files, reads, err := environmentReadsIn(tc.dir, tc.allowed...)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(files, tc.holds) {
			t.Fatalf("read %d files of %s, none of them %s: UNKNOWN", len(files), tc.dir, tc.holds)
		}
		t.Logf("%s: %d files read", tc.dir, len(files))
		for _, read := range reads {
			t.Errorf("environment read outside the settings accessor: %s", read)
		}
	}
}

func TestEnvironmentReadCheckControls(t *testing.T) {
	dir := t.TempDir()
	planted := map[string]string{
		"getenv.go":   "package p\n\nimport \"os\"\n\nvar _ = os.Getenv(\"ENVOY_URL\")\n",
		"lookup.go":   "package p\n\nimport host \"os\"\n\nfunc f() { _, _ = host.LookupEnv(\"ENVOY_URL\") }\n",
		"environ.go":  "package p\n\nimport \"os\"\n\nvar _ = os.Environ\n",
		"syscall.go":  "package p\n\nimport \"syscall\"\n\nfunc g() { _, _ = syscall.Getenv(\"HOME\") }\n",
		"dot.go":      "package p\n\nimport . \"os\"\n\nvar _ = Args\n",
		"clean.go":    "package p\n\n// os.Getenv is named here and in a string only.\nvar _ = \"os.Getenv\"\n",
		"accessor.go": "package p\n\nimport \"syscall\"\n\nfunc h() { _, _ = syscall.Getenv(\"HOME\") }\n",
		"ok_test.go":  "package p\n\nimport \"os\"\n\nvar _ = os.Getenv(\"TEST_SRCDIR\")\n",
	}
	for name, text := range planted {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, reads, err := environmentReadsIn(dir, "accessor.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"getenv.go", "lookup.go", "environ.go", "syscall.go", "dot.go"} {
		if !slices.ContainsFunc(reads, func(read string) bool { return strings.Contains(read, string(filepath.Separator)+file+":") }) {
			t.Errorf("the planted read in %s was not caught: %q", file, reads)
		}
	}
	for _, file := range []string{"clean.go", "accessor.go", "ok_test.go"} {
		if slices.ContainsFunc(reads, func(read string) bool { return strings.Contains(read, string(filepath.Separator)+file+":") }) {
			t.Errorf("%s was reported, which reads nothing outside the rule: %q", file, reads)
		}
	}
	for _, read := range reads {
		t.Logf("caught: %s", strings.TrimPrefix(read, dir+string(filepath.Separator)))
	}
}
