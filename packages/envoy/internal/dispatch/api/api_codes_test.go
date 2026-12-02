package api

//ci:reads packages/envoy/internal/dispatch/routes/*.go !**/*_test.go TestNoSourceMakesACodeOrAnErrorBodyOutsideItsWriters globs and parses ../routes/*.go beside this package's own source

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// refusalLiteralProblems names the literals in file that make a refusal outside the writers: an
// apicode.Code or apicode.Condition literal, and an errorBody
// literal anywhere but writeVersionedError, the writer writeError and writeErrorAt write
// through, and testHookFailure, the test hooks' writer, which keeps its string codes because a
// notification reaches it with no request. writers counts the errorBody literals the allowed
// functions hold.
func refusalLiteralProblems(fset *token.FileSet, file *ast.File, writers map[string]int) []string {
	var problems []string
	for _, decl := range file.Decls {
		function := ""
		if fd, ok := decl.(*ast.FuncDecl); ok {
			function = fd.Name.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			literal, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			switch kind := literal.Type.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := kind.X.(*ast.Ident); ok && pkg.Name == "apicode" && (kind.Sel.Name == "Code" || kind.Sel.Name == "Condition") {
					at := fset.Position(literal.Pos())
					problems = append(problems, fmt.Sprintf("%s:%d: an apicode.%s literal outside package apicode", filepath.Base(at.Filename), at.Line, kind.Sel.Name))
				}
			case *ast.Ident:
				if kind.Name != "errorBody" {
					break
				}
				if function == "writeVersionedError" || function == "testHookFailure" {
					writers[function]++
					break
				}
				at := fset.Position(literal.Pos())
				problems = append(problems, fmt.Sprintf("%s:%d: an errorBody literal outside writeVersionedError", filepath.Base(at.Filename), at.Line))
			}
			return true
		})
	}
	return problems
}

// No source of the api or routes package makes an apicode.Code (whose zero value the writers
// answer 500), and none builds an errorBody but writeVersionedError, the writer writeError and
// writeErrorAt write through, and testHookFailure, the test hooks' writer. A
// refusal written with a body of its own through WriteJSON, its code named through refusalPair
// (by the callers of refusalPair, writeV2DecodeError, writeHandlerError and writeClaimError among
// them) or through the code's own name (the router's API_V1_ENDED), and the routes package's
// writeCodeError, which takes its code as a string, make no literal it reads.
func TestNoSourceMakesACodeOrAnErrorBodyOutsideItsWriters(t *testing.T) {
	t.Parallel()
	writers := map[string]int{}
	for _, dir := range []string{".", filepath.Join("..", "routes")} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, problem := range refusalLiteralProblems(fset, file, writers) {
				t.Error(problem)
			}
		}
	}
	if writers["writeVersionedError"] != 1 {
		t.Errorf("writeVersionedError holds %d errorBody literals, want the one it writes", writers["writeVersionedError"])
	}

	t.Run("a made-up code and a body of its own fail it", func(t *testing.T) {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "scratch.go", `package api
func refuse(w http.ResponseWriter) {
	code := apicode.Code{}
	WriteJSON(w, 400, errorBody{Code: "MADE_UP", Error: code.Name()})
}`, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if problems := refusalLiteralProblems(fset, file, map[string]int{}); len(problems) != 2 {
			t.Fatalf("problems %q, want the Code literal and the errorBody literal", problems)
		}
	})
}

// writtenRefusal is what a writer answered: its status and the body's code, with the body's bytes.
type writtenRefusal struct {
	status int
	code   string
	body   string
}

// writeUnder answers a request with write, through withAPIVersion(version) as the mount serves a
// route, or with no version on the request at all for version 0.
func writeUnder(t *testing.T, version apiVersion, write http.HandlerFunc) writtenRefusal {
	t.Helper()
	handler := write
	if version != 0 {
		handler = withAPIVersion(version, write)
	}
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodPost, "/api/scratch", nil))
	var body errorBody
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return writtenRefusal{status: response.Code, code: body.Code, body: response.Body.String()}
}

// One constant renders its v1 pair on a request the mount marked v1, or left unmarked, and its v2
// pair on a request marked v2, split constants among them; a code the version does not answer is
// the server's mistake and answers 500 INTERNAL rather than a code the version never declared.
func TestWriteErrorAnswersTheRequestsVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		what    string
		write   http.HandlerFunc
		v1, v2  writtenRefusal
		v1Exact string
	}{
		{
			what:    "a body past its bound, CAP_EXCEEDED under /api/v1",
			write:   func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.CapExceededTooLarge, "too big") },
			v1:      writtenRefusal{status: http.StatusRequestEntityTooLarge, code: "CAP_EXCEEDED"},
			v2:      writtenRefusal{status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
			v1Exact: `{"code":"CAP_EXCEEDED","error":"too big"}` + "\n",
		},
		{
			what: "a parent loop, returned as an error",
			write: func(w http.ResponseWriter, r *http.Request) {
				(&server{}).writeHandlerError(w, r, errorf(apicode.ParentCycle, "loop"))
			},
			v1: writtenRefusal{status: http.StatusConflict, code: "PARENT_INPUT"},
			v2: writtenRefusal{status: http.StatusConflict, code: "ISSUE_CYCLE"},
		},
		{
			what:  "a code both versions answer alike",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.IssueNotFound, "no issue") },
			v1:    writtenRefusal{status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
			v2:    writtenRefusal{status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		},
		{
			what:  "a v2-only code",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.NoRoute, "no such route") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusNotFound, code: "NO_ROUTE"},
		},
		{
			what:  "a v1-only code",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.APIV1Ended, "ended") },
			v1:    writtenRefusal{status: http.StatusGone, code: "API_V1_ENDED"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what:  "the zero Code",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.Code{}, "none") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what: "the code whose status is the call's",
			write: func(w http.ResponseWriter, r *http.Request) {
				writeErrorAt(w, r, apicode.AnswerNotKept, http.StatusTeapot, "not kept")
			},
			v1: writtenRefusal{status: http.StatusTeapot, code: "ANSWER_NOT_KEPT"},
			v2: writtenRefusal{status: http.StatusTeapot, code: "ANSWER_NOT_KEPT"},
		},
		{
			what:  "that code given no status",
			write: func(w http.ResponseWriter, r *http.Request) { writeError(w, r, apicode.AnswerNotKept, "not kept") },
			v1:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2:    writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
		{
			what: "another code given a status",
			write: func(w http.ResponseWriter, r *http.Request) {
				writeErrorAt(w, r, apicode.IssueNotFound, http.StatusTeapot, "no issue")
			},
			v1: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
			v2: writtenRefusal{status: http.StatusInternalServerError, code: "INTERNAL"},
		},
	} {
		t.Run(test.what, func(t *testing.T) {
			for _, version := range []apiVersion{0, apiV1, apiV2} {
				want := test.v1
				if version == apiV2 {
					want = test.v2
				}
				got := writeUnder(t, version, test.write)
				if got.status != want.status || got.code != want.code {
					t.Errorf("version %d: answered %d %s (%s), want %d %s", version, got.status, got.code, got.body, want.status, want.code)
				}
				if test.v1Exact != "" && version != apiV2 && got.body != test.v1Exact {
					t.Errorf("version %d: body %q, want the bytes /api/v1 always wrote, %q", version, got.body, test.v1Exact)
				}
			}
		})
	}
}
