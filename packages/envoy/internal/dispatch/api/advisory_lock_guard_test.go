//go:build !race

// This guard reads source, so the race detector adds nothing to it. The text-check job
// runs it by name instead of repeating the scan in envoy-go's plain test step.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/api/module_source_test.go#scanModuleSources` parses every non-test Go file under packages/envoy; `packages/envoy/internal/dispatch/api/advisory_lock_guard_test.go#TestNoAdvisoryLockOutsideTheRegistry` inspects the parsed Dispatch server files.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// Only packages linked by cmd/dispatch are server code. Fixture-only packages can hold locks in
// the administrative postgres database, but no Dispatch request reaches them.
func TestNoAdvisoryLockOutsideTheRegistry(t *testing.T) {
	t.Parallel()
	serverPackages := advisoryLockServerPackages(t)
	for _, source := range moduleSources(t) {
		path, err := filepath.Rel(moduleRoot, source.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, offence := range advisoryLockOffences(serverPackages, filepath.ToSlash(path), source) {
			t.Error(offence)
		}
	}
}

// advisoryLockServerPackages reads package membership from the existing server import graph,
// not from file names: a fixture imported by the server becomes guarded automatically.
func advisoryLockServerPackages(t *testing.T) map[string]bool {
	t.Helper()
	graph := copyLockGraph(t)
	packages := map[string]bool{}
	for _, source := range graph.sources {
		dir, err := filepath.Rel(graph.root, filepath.Dir(source.path))
		if err != nil {
			t.Fatal(err)
		}
		packages[filepath.ToSlash(dir)] = true
	}
	return packages
}

// advisoryLockSpelling matches an advisory lock function of Postgres, or a call of each SQL function
// that the registry lists as taking an advisory lock (advisorystore.SQLFunctions), so a function a
// migration adds is refused outside the registry as soon as its row names it.
var advisoryLockSpelling = func() *regexp.Regexp {
	names := slices.Sorted(maps.Keys(advisorystore.SQLFunctions))
	return regexp.MustCompile(`(?i)pg_(?:try_)?advisory|\b(?:` + strings.Join(names, "|") + `)\s*\(`)
}()

// Scan literals, not whole expressions: a literal in a concatenation or a fmt.Sprintf
// argument is visible, but a name split in the middle of a word is a review matter.
func advisoryLockOffences(serverPackages map[string]bool, path string, source moduleSource) []string {
	if !serverPackages[filepath.ToSlash(filepath.Dir(path))] ||
		!strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
		(!strings.HasPrefix(path, "internal/dispatch/") && !strings.HasPrefix(path, "cmd/dispatch/")) ||
		strings.HasPrefix(path, "internal/dispatch/store/advisorystore/") {
		return nil
	}

	var offences []string
	scan := func(node ast.Node, enclosing string) {
		ast.Inspect(node, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				return false
			}
			if match := advisoryLockSpelling.FindStringIndex(text); match != nil {
				line := source.positions.PositionFor(literal.Pos(), false).Line
				if literal.Value[0] == '`' {
					line += strings.Count(text[:match[0]], "\n")
				}
				offences = append(offences, fmt.Sprintf("%s:%d: %s: advisory lock outside the registry: %q", path, line, enclosing, text))
			}
			return false
		})
	}

	for _, decl := range source.file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			scan(decl, decl.Name.Name)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					if len(spec.Values) == len(spec.Names) {
						for i, value := range spec.Values {
							scan(value, spec.Names[i].Name)
						}
						if spec.Type == nil {
							continue
						}
					}
					// A type or a single initializer may apply to several values.
					names := make([]string, len(spec.Names))
					for i, name := range spec.Names {
						names[i] = name.Name
					}
					enclosing := strings.Join(names, ", ")
					if len(spec.Values) == len(spec.Names) {
						scan(spec.Type, enclosing)
					} else {
						scan(spec, enclosing)
					}
				case *ast.TypeSpec:
					scan(spec, spec.Name.Name)
				default:
					scan(spec, "package "+source.file.Name.Name)
				}
			}
		}
	}
	return offences
}

func TestTheAdvisoryLockGuardSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	serverPackages := advisoryLockServerPackages(t)
	const handler = "internal/dispatch/api/handler.go"
	for _, tt := range []struct {
		name      string
		path      string
		code      string
		line      int
		enclosing string
		literal   string
	}{
		{"SQL in a handler", handler, "func handle() { exec(`\nselect pg_advisory_xact_lock(42)`) }", 3, "handle", "\nselect pg_advisory_xact_lock(42)"},
		{"function name in Sprintf", handler, `func handle() { exec(fmt.Sprintf("select %s(42)", "pg_try_advisory_xact_lock")) }`, 2, "handle", "pg_try_advisory_xact_lock"},
		{"literal joined to a constant", handler, `const lock = "select pg_advisory_xact_lock(" + key + ")"`, 2, "lock", "select pg_advisory_xact_lock("},
		{"owner lock function", handler, `func handle() { exec("select public.owner_lock('shared', $1, $2, $3, $4)") }`, 2, "handle", "select public.owner_lock('shared', $1, $2, $3, $4)"},
		{"registry function in dispatch command", "cmd/dispatch/command.go", `func run() { exec("select public.PRIORITY_MEMBERS_LOCK ()") }`, 2, "run", "select public.PRIORITY_MEMBERS_LOCK ()"},
		{"delivery trigger helper", handler, `func handle() { exec("select delivery_change_log($1)") }`, 2, "handle", "select delivery_change_log($1)"},
		{"delivery drain helper", handler, `func handle() { exec("select delivery_changes_drain($1)") }`, 2, "handle", "select delivery_changes_drain($1)"},
		{"case insensitive builtin", handler, `const lock = "select PG_Try_Advisory_Lock(42)"`, 2, "lock", "select PG_Try_Advisory_Lock(42)"},
		{"comment", handler, `// exec("select pg_advisory_xact_lock(42)")`, 0, "", ""},
		{"test source", "internal/dispatch/api/handler_test.go", `const lock = "select pg_advisory_xact_lock(42)"`, 0, "", ""},
		{"registry source", "internal/dispatch/store/advisorystore/rows.go", `const lock = "select pg_advisory_xact_lock(42)"`, 0, "", ""},
		{"unrelated source", "cmd/dispatch-seed/main.go", `const lock = "select pg_advisory_xact_lock(42)"`, 0, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			positions := token.NewFileSet()
			file, err := parser.ParseFile(positions, tt.path, "package planted\n"+tt.code, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			got := advisoryLockOffences(serverPackages, tt.path, moduleSource{file: file, positions: positions})
			var want []string
			if tt.line != 0 {
				want = []string{fmt.Sprintf("%s:%d: %s: advisory lock outside the registry: %q", tt.path, tt.line, tt.enclosing, tt.literal)}
			}
			if !slices.Equal(got, want) {
				t.Errorf("offences = %q, want %q", got, want)
			}
		})
	}
}

func TestTheAdvisoryLockGuardChecksOnlyServerPackages(t *testing.T) {
	t.Parallel()
	serverPackages := advisoryLockServerPackages(t)
	const code = "package planted\nfunc handle() { exec(`select pg_advisory_xact_lock(42)`) }"
	for _, tt := range []struct {
		path string
		want int
	}{
		{"internal/dispatch/api/handler.go", 1},
		{"internal/dispatch/store/storetest/server_template.go", 0},
	} {
		t.Run(tt.path, func(t *testing.T) {
			positions := token.NewFileSet()
			file, err := parser.ParseFile(positions, tt.path, code, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := advisoryLockOffences(serverPackages, tt.path, moduleSource{file: file, positions: positions})
			if len(got) != tt.want {
				t.Errorf("offences = %q, want %d for the same planted lock in %s", got, tt.want, tt.path)
			}
		})
	}
}
