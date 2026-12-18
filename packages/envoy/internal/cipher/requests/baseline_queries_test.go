package requests

// The /v1/pending oracle is read from the change base's source, never frozen here.

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// queryBaseEnv names, as a runfiles path, the state file of @cipher_requests_query_base
// (bazel/change_base.bzl): the change base's copy of this package's query files, read for the
// commit LEGION_BASE_SHA names.
const queryBaseEnv = "CIPHER_QUERY_BASE"

// queryBaseDir is the package's directory below the repository's root, as the change-base
// repository's files/ holds it.
const queryBaseDir = "packages/envoy/internal/cipher/requests"

// baselineReadQueries reads SQL from the change base's copy of the query files
// (changeBaseQuerySources). The deliberately small evaluator accepts string composition
// and single-return string helpers, refusing an unsupported expression instead
// of substituting an obsolete SQL oracle. Head definitions are checked against
// their runtime values before trusting the same extraction at the baseline.
// The head's three shared statements are all in machine_read.go; its page
// selections are generated, and pendingPlanCases reads them directly.
// A baseline with pending_page.go must supply its own four page statements.
// Only a baseline without a page API uses complete-list counterparts for pages.
func baselineReadQueries(t testing.TB) map[string]string {
	t.Helper()
	head, err := os.ReadFile("machine_read.go")
	if err != nil {
		t.Fatal(err)
	}
	current := evaluateReadQueries(t, map[string][]byte{"machine_read.go": head})
	for name, query := range map[string]string{
		"reuseLookupQuery":                 reuseLookupQuery,
		"pendingForApproverQuery":          pendingForApproverQuery,
		"pendingOrExpiredForApproverQuery": pendingOrExpiredForApproverQuery,
	} {
		if current[name] != query {
			t.Fatalf("SQL source extraction differs from executed %s", name)
		}
	}
	queries := evaluateReadQueries(t, changeBaseQuerySources(t))
	_, pages := queries["pendingPageFirstQuery"]
	t.Logf("SQL oracle source=change base (LEGION_BASE_SHA) explicit_pages=%t; this is the base the change lands onto, not the older frozen SQL", pages)
	return queries
}

// changeBaseQuerySources reads machine_read.go and pending_page.go as the change base holds
// them, from the change-base repository queryBaseEnv names. Its state file reads `base` when the
// run names a base; `none` (the no-base fact) and `unset` (no LEGION_BASE_SHA) fail the test,
// since these comparisons mean nothing without the base. A missing page file is a historical API
// boundary, not a failed extraction; any other read failure fails the evidence.
func changeBaseQuerySources(t testing.TB) map[string][]byte {
	t.Helper()
	rel := os.Getenv(queryBaseEnv)
	if rel == "" {
		t.Fatalf("%s is unset: the test reads the change base's query files from @cipher_requests_query_base, which its Bazel target gives it", queryBaseEnv)
	}
	root := os.Getenv("RUNFILES_DIR")
	if root == "" {
		root = os.Getenv("TEST_SRCDIR")
	}
	statePath := filepath.Join(root, filepath.FromSlash(rel))
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read the change-base state: %v", err)
	}
	if got := strings.TrimSpace(string(state)); got != "base" {
		t.Fatalf("the change base is %q, so there is no base to compare the queries with: CI's test legs export LEGION_BASE_SHA; outside CI, run LEGION_BASE_SHA=<commit> bazel test, or pass --repo_env=LEGION_BASE_SHA=<commit>", got)
	}
	sources := map[string][]byte{}
	for name, required := range map[string]bool{"machine_read.go": true, "pending_page.go": false} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(statePath), "files", queryBaseDir, name))
		switch {
		case err == nil:
			sources[name] = data
		case errors.Is(err, fs.ErrNotExist) && !required:
		default:
			t.Fatalf("read %s at the change base: %v", name, err)
		}
	}
	return sources
}

func evaluateReadQueries(t testing.TB, sources map[string][]byte) map[string]string {
	t.Helper()
	values := map[string]ast.Expr{}
	functions := map[string]*ast.FuncDecl{}
	for name, source := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if spec, ok := spec.(*ast.ValueSpec); ok {
						for i, name := range spec.Names {
							if i < len(spec.Values) {
								values[name.Name] = spec.Values[i]
							}
						}
					}
				}
			case *ast.FuncDecl:
				if decl.Recv == nil {
					functions[decl.Name.Name] = decl
				}
			}
		}
	}
	var eval func(ast.Expr, map[string]string) string
	eval = func(expr ast.Expr, locals map[string]string) string {
		switch expr := expr.(type) {
		case *ast.BasicLit:
			value, err := strconv.Unquote(expr.Value)
			if err != nil {
				t.Fatal(err)
			}
			return value
		case *ast.Ident:
			if value, ok := locals[expr.Name]; ok {
				return value
			}
			value, ok := values[expr.Name]
			if !ok {
				t.Fatalf("baseline query references unknown value %s", expr.Name)
			}
			return eval(value, locals)
		case *ast.ParenExpr:
			return eval(expr.X, locals)
		case *ast.BinaryExpr:
			if expr.Op == token.ADD {
				return eval(expr.X, locals) + eval(expr.Y, locals)
			}
		case *ast.CallExpr:
			name, ok := expr.Fun.(*ast.Ident)
			if !ok {
				break
			}
			fn := functions[name.Name]
			if fn == nil || fn.Body == nil || len(fn.Body.List) != 1 {
				break
			}
			ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				break
			}
			args := map[string]string{}
			i := 0
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					if i >= len(expr.Args) {
						t.Fatal("baseline helper argument missing")
					}
					args[name.Name] = eval(expr.Args[i], locals)
					i++
				}
			}
			return eval(ret.Results[0], args)
		}
		t.Fatalf("unsupported baseline SQL expression %s; capture this baseline's real query rather than guessing", fmt.Sprintf("%T", expr))
		return ""
	}
	names := []string{"reuseLookupQuery", "pendingForApproverQuery", "pendingOrExpiredForApproverQuery"}
	pageNames := []string{"pendingPageFirstQuery", "pendingPageAfterQuery", "pendingStatesPageFirstQuery", "pendingStatesPageAfterQuery"}
	_, pages := sources["pending_page.go"]
	for _, name := range pageNames {
		if _, present := values[name]; present {
			pages = true
		}
	}
	if pages {
		names = append(names, pageNames...)
	}
	out := map[string]string{}
	for _, name := range names {
		value, ok := values[name]
		if !ok {
			t.Fatalf("baseline has no %s; a present page API must supply all four page statements", name)
		}
		out[name] = eval(value, nil)
	}
	return out
}

// fatalRecorder is t with Fatal recorded and the goroutine ended, as t.Fatal does.
type fatalRecorder struct {
	testing.TB
	message string
}

func (r *fatalRecorder) Fatal(args ...any) {
	r.message = fmt.Sprint(args...)
	runtime.Goexit()
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// A baseline without pending_page.go has no page statements, so the comparison
// uses its complete-list statements, and one whose pending_page.go defines the
// four page constants supplies them. A present pending_page.go that defines none
// of them, as one whose page statements are generated, is refused rather than
// read as a baseline without a page API.
func TestBaselinePageStatementsComeFromThePageAPIOrItsAbsence(t *testing.T) {
	t.Parallel()
	const machineRead = `package requests

var reuseLookupQuery = "select reuse"

const pendingListFrom = "select pending where "

const pendingForApproverQuery = pendingListFrom + "stored order by created_at desc"

const pendingOrExpiredForApproverQuery = pendingListFrom + "states order by created_at desc"
`
	const fourConstants = `package requests

const pendingPageFirstQuery = pendingListFrom + "stored first"
const pendingPageAfterQuery = pendingListFrom + "stored after"
const pendingStatesPageFirstQuery = pendingListFrom + "states first"
const pendingStatesPageAfterQuery = pendingListFrom + "states after"
`
	const generatedPages = `package requests

func pendingSelectionSQL(after bool) string {
	if after {
		return pendingListFrom + "stored after"
	}
	return pendingListFrom + "stored first"
}
`
	evaluate := func(sources map[string][]byte) (map[string]string, string) {
		recorder := &fatalRecorder{TB: t}
		var queries map[string]string
		done := make(chan struct{})
		go func() {
			defer close(done)
			queries = evaluateReadQueries(recorder, sources)
		}()
		<-done
		return queries, recorder.message
	}
	legacy := map[string]string{
		"reuseLookupQuery":                 "select reuse",
		"pendingForApproverQuery":          "select pending where stored order by created_at desc",
		"pendingOrExpiredForApproverQuery": "select pending where states order by created_at desc",
	}
	got, refusal := evaluate(map[string][]byte{"machine_read.go": []byte(machineRead)})
	if refusal != "" || !maps.Equal(got, legacy) {
		t.Fatalf("baseline without pending_page.go: queries=%v refusal=%q, want %v", got, refusal, legacy)
	}
	paged := maps.Clone(legacy)
	paged["pendingPageFirstQuery"] = "select pending where stored first"
	paged["pendingPageAfterQuery"] = "select pending where stored after"
	paged["pendingStatesPageFirstQuery"] = "select pending where states first"
	paged["pendingStatesPageAfterQuery"] = "select pending where states after"
	got, refusal = evaluate(map[string][]byte{"machine_read.go": []byte(machineRead), "pending_page.go": []byte(fourConstants)})
	if refusal != "" || !maps.Equal(got, paged) {
		t.Fatalf("baseline with the four page constants: queries=%v refusal=%q, want %v", got, refusal, paged)
	}
	got, refusal = evaluate(map[string][]byte{"machine_read.go": []byte(machineRead), "pending_page.go": []byte(generatedPages)})
	if got != nil || refusal == "" {
		t.Fatalf("baseline whose pending_page.go defines no page constant: queries=%v refusal=%q, want refusal, never complete-list substitutes", got, refusal)
	}
}
