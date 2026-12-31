package atefake

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var forkCopies = map[string]string{
	"fork_actor.go":                                          "cmd/ateapi/internal/controlapi/actor.go",
	"fork_actor_template.go":                                 "cmd/ateapi/internal/controlapi/actor_template.go",
	"fork_egress_policy.go":                                  "cmd/ateapi/internal/controlapi/egress_policy.go",
	"fork_pagetoken.go":                                      "cmd/ateapi/internal/store/atepg/pagetoken.go",
	"fork_pagination.go":                                     "cmd/ateapi/internal/controlapi/pagination.go",
	"fork_preconditions.go":                                  "cmd/ateapi/internal/controlapi/preconditions.go",
	"fork_server.go":                                         "cmd/ateapi/internal/server/server.go",
	"fork_validate.go":                                       "cmd/ateapi/internal/controlapi/validate.go",
	"internal/fork/apierror/apierror.go":                     "internal/apierror/apierror.go",
	"internal/fork/apivalidation/actor.go":                   "cmd/ateapi/internal/apivalidation/actor.go",
	"internal/fork/apivalidation/common.go":                  "cmd/ateapi/internal/apivalidation/common.go",
	"internal/fork/apivalidation/egress_policy.go":           "cmd/ateapi/internal/apivalidation/egress_policy.go",
	"internal/fork/apivalidation/worker.go":                  "cmd/ateapi/internal/apivalidation/worker.go",
	"internal/fork/apivalidation/zz_generated.validation.go": "cmd/ateapi/internal/apivalidation/zz_generated.validation.go",
	"internal/fork/ateinterceptors/rejectunknown.go":         "internal/ateinterceptors/rejectunknown.go",
	"internal/fork/defaults/defaults.go":                     "cmd/ateapi/internal/defaults/defaults.go",
	"internal/fork/egresspolicy/egresspolicy.go":             "internal/egresspolicy/egresspolicy.go",
	"internal/fork/preview/preview.go":                       "internal/preview/preview.go",
	"internal/fork/preview/request.go":                       "internal/preview/request.go",
	"internal/fork/protoredact/protoredact.go":               "internal/protoredact/protoredact.go",
	"internal/fork/resources/resourceref.go":                 "internal/resources/resourceref.go",
	"internal/fork/resources/validate.go":                    "internal/resources/validate.go",
	"internal/fork/store/store.go":                           "cmd/ateapi/internal/store/store.go",
}

func forkRoot(t *testing.T) string {
	t.Helper()
	const anchor = "cmd/ateapi/internal/controlapi/pagination.go"
	if dir, loc := os.Getenv("TEST_SRCDIR"), os.Getenv("ATEFAKE_FORK_ANCHOR"); dir != "" && loc != "" {
		return strings.TrimSuffix(filepath.Join(dir, loc), anchor)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "go.ate.dev/substrate").Output()
	if err != nil {
		t.Fatalf("locating the pinned fork: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func declarations(t *testing.T, path string, exact bool) map[string]string {
	t.Helper()
	src, err := os.ReadFile(path)
	must(t, err)
	fset := token.NewFileSet()
	mode := parser.SkipObjectResolution
	if exact {
		mode |= parser.ParseComments
	}
	f, err := parser.ParseFile(fset, path, src, mode)
	must(t, err)
	out := map[string]string{}
	header := f.Package
	if !exact {
		clause, err := parser.ParseFile(fset, path, src, parser.PackageClauseOnly|parser.ParseComments)
		must(t, err)
		if clause.Doc != nil {
			header = clause.Doc.Pos()
		}
	}
	out["file header"] = string(src[:fset.Position(header).Offset])
	add := func(name string, node ast.Node, doc, comment *ast.CommentGroup) {
		var text string
		if exact {
			from, to := node.Pos(), node.End()
			if doc != nil {
				from = doc.Pos()
			}
			if comment != nil {
				to = comment.End()
			}
			text = string(src[fset.Position(from).Offset:fset.Position(to).Offset])
		} else {
			var buf bytes.Buffer
			must(t, printer.Fprint(&buf, fset, node))
			var lines []string
			for line := range strings.Lines(buf.String()) {
				if strings.TrimSpace(line) != "" {
					lines = append(lines, line)
				}
			}
			text = strings.Join(lines, "")
		}
		out[name] = text
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil {
				var recv bytes.Buffer
				must(t, printer.Fprint(&recv, fset, d.Recv.List[0].Type))
				name = recv.String() + "." + name
			}
			add(name, d, d.Doc, nil)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				doc, comment := d.Doc, (*ast.CommentGroup)(nil)
				var node ast.Node = d
				var name string
				switch s := spec.(type) {
				case *ast.TypeSpec:
					name = s.Name.Name
					if d.Lparen.IsValid() {
						node, doc, comment = s, s.Doc, s.Comment
					}
				case *ast.ValueSpec:
					name = s.Names[0].Name
					if d.Lparen.IsValid() {
						node, doc, comment = s, s.Doc, s.Comment
					}
				default:
					continue
				}
				if !exact {
					node = spec
				}
				add(name, node, doc, comment)
				out[name] = d.Tok.String() + " " + out[name]
			}
		}
	}
	return out
}

func TestEveryCopyIsCheckedAgainstTheFork(t *testing.T) {
	found := 0
	for _, pattern := range []string{"fork_*.go", "internal/fork/*/*.go"} {
		paths, err := filepath.Glob(pattern)
		must(t, err)
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			found++
			if _, ok := forkCopies[path]; !ok {
				t.Errorf("%s copies the fork but forkCopies does not name its source", path)
			}
		}
	}
	if found == 0 {
		t.Fatal("found no copied file to check")
	}
}

func TestCopiesMatchTheFork(t *testing.T) {
	root := forkRoot(t)
	for local, upstream := range forkCopies {
		t.Run(local, func(t *testing.T) {
			exact := strings.HasPrefix(local, "internal/fork/")
			ours := declarations(t, local, exact)
			theirs := declarations(t, filepath.Join(root, upstream), exact)
			if len(ours) == 1 {
				t.Fatalf("%s declares nothing beyond its file header", local)
			}
			for name, decl := range ours {
				if theirs[name] == "" {
					t.Errorf("%s is not declared in the fork's %s", name, upstream)
				} else if theirs[name] != decl {
					t.Errorf("%s drifted from the fork's %s:\nfork:\n%s\n%s:\n%s", name, upstream, theirs[name], local, decl)
				}
			}
		})
	}
}
