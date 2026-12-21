package apicode

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
)

// The page of problem types reads a code's meaning from the doc comment of its declaration, which
// it finds at the file and line declare recorded: so each must be a package-level var of a file
// apicode embeds, whose value is a call of a constructor.
func TestEachCodeIsDeclaredAtAValueSpec(t *testing.T) {
	t.Parallel()
	names, err := fs.Glob(declarationFiles, "*.go")
	if err != nil || len(names) == 0 {
		t.Fatalf("apicode embeds no declaration file: %q, %v", names, err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	constructors := map[string]bool{}
	for _, name := range names {
		src, err := declarationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = file
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if callee, ok := call.Fun.(*ast.Ident); ok && callee.Name == "declare" {
						constructors[fn.Name.Name] = true
					}
				}
				return true
			})
		}
	}
	if len(constructors) == 0 {
		t.Fatalf("no function of %q calls declare", names)
	}
	if len(sites) != len(all) {
		t.Fatalf("declare recorded %d sites for %d codes", len(sites), len(all))
	}
	for index, code := range all {
		site := sites[index]
		file, embedded := files[site.file]
		if !embedded {
			t.Errorf("%s is declared at %s:%d, which is no file apicode embeds (%q)", code, site.file, site.line, names)
			continue
		}
		spec := varSpecAt(fset, file, site.line)
		if spec == nil {
			t.Errorf("%s is declared at %s:%d, where no package-level var is", code, site.file, site.line)
			continue
		}
		var callee string
		if len(spec.Names) == 1 && len(spec.Values) == 1 {
			if call, ok := spec.Values[0].(*ast.CallExpr); ok {
				if ident, ok := call.Fun.(*ast.Ident); ok {
					callee = ident.Name
				}
			}
		}
		if !constructors[callee] {
			t.Errorf("%s is declared at %s:%d, whose var is no one name set by a call of a constructor (%q)", code, site.file, site.line, slices.Sorted(maps.Keys(constructors)))
		}
	}
}

// varSpecAt is the package-level var spec of file that spans line, or nil.
func varSpecAt(fset *token.FileSet, file *ast.File, line int) *ast.ValueSpec {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			if fset.Position(spec.Pos()).Line <= line && line <= fset.Position(spec.End()).Line {
				return spec.(*ast.ValueSpec)
			}
		}
	}
	return nil
}

// The page of problem types has one entry for each name /api/v2 answers, which the type of a
// refusal of that name names, and the entry says what the code means.
func TestProblemTypesNameEachV2CodeOnce(t *testing.T) {
	t.Parallel()
	items, err := ProblemTypes(nil)
	if err != nil {
		t.Fatal(err)
	}
	first := map[string]Code{}
	var names []string
	for _, code := range All() {
		if _, named := first[code.Name()]; code.InV2() && !named {
			first[code.Name()] = code
			names = append(names, code.Name())
		}
	}
	slices.Sort(names)
	printed := make([]string, len(items))
	for index, item := range items {
		printed[index] = item.Code
	}
	if !slices.Equal(printed, names) {
		t.Fatalf("ProblemTypes names %d codes, want each of the %d /api/v2 names once, in order:\n got %q\nwant %q", len(printed), len(names), printed, names)
	}
	byName := map[string]ProblemType{}
	for _, item := range items {
		byName[item.Code] = item
		code := first[item.Code]
		status := strconv.Itoa(code.Status())
		if code.StatusFromCall() {
			status = "*"
		}
		want := ProblemType{Code: item.Code, Status: status, Title: code.Title(), Type: dispatchwire.ProblemType(item.Code), Meaning: item.Meaning}
		if item != want {
			t.Errorf("ProblemTypes gives %+v, want %+v", item, want)
		}
	}
	if got := byName[AnswerNotKept.Name()].Status; got != "*" {
		t.Errorf("%s's status = %q, want *: it answers at the status of the call it answers", AnswerNotKept.Name(), got)
	}

	t.Run("a meaning starts at the sentence that begins with the code's identifier", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct{ name, src, ident, want string }{
			{
				name: "codes.go:726-729@ddfa756c, a section line, then the code's own sentence",
				src: `
	// The refusals writeHandlerError answers from graphstore's write checks: both versions'
	// write paths reach writeHandlerError, so both answer each code alike.
	// AuthorNamesNobody refuses author-only visibility when graphstore.ProvesAuthor cannot
	// distinguish the credential's author, as with the deployment's shared bearer.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden)
`,
				ident: "AuthorNamesNobody",
				want:  "AuthorNamesNobody refuses author-only visibility when graphstore.ProvesAuthor cannot distinguish the credential's author, as with the deployment's shared bearer.",
			},
			{
				name: "codes.go:983-985@ddfa756c, a section comment above the first code of a run",
				src: `
	// The objects a v2 path names that have no not-found code of their own under /api/v1, each
	// the 404 of a path whose object does not exist (dispatch://INFRA-4071/spec R7). The broker's
	// ids answer the broker's own 404 as one of these.
	AskNotFound               = v2Only("ASK_NOT_FOUND", http.StatusNotFound)
	AgentTokenNotFound        = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
`,
				ident: "AskNotFound",
				want:  "",
			},
			{
				name: "the var group's comment",
				src: `
	AgentTokenNotFound = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
`,
				ident: "AgentTokenNotFound",
				want:  "",
			},
			{
				name: "a later paragraph",
				src: `
	// InternalError is a failure of the server's own.
	//
	// Its name is not the code's.
	InternalError = both("INTERNAL", http.StatusInternalServerError)
`,
				ident: "InternalError",
				want:  "InternalError is a failure of the server's own.",
			},
			{
				name: "another identifier that the code's begins",
				src: `
	// InvalidAskBlock refuses an ask block.
	InvalidAsk = both("INVALID_ASK", http.StatusBadRequest)
`,
				ident: "InvalidAsk",
				want:  "",
			},
		} {
			src := "package apicode\n\n// The codes of the row.\nvar (" + row.src + ")\n"
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "codes.go", src, parser.ParseComments)
			if err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			line := 1 + strings.Count(src[:strings.Index(src, "\t"+row.ident+" ")], "\n")
			ident, doc, found := declarationAt(fset, file, line)
			if !found || ident != row.ident {
				t.Errorf("%s: the declaration at line %d is %q, %t, want %s", row.name, line, ident, found, row.ident)
				continue
			}
			if got := docMeaning(doc, ident); got != row.want {
				t.Errorf("%s: meaning = %q, want %q", row.name, got, row.want)
			}
		}
	})

	t.Run("a name several codes share takes the meaning of the code both versions name alike, then each other code's, each sentence once", func(t *testing.T) {
		t.Parallel()
		meanings, err := codeMeanings()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{ParentCycle.Name(), AskAnswered.Name(), InternalError.Name(), RequestTooLarge.Name()} {
			var codes []Code
			for _, code := range All() {
				switch {
				case code.Name() != name:
				case code.V1Name() == name:
					codes = slices.Insert(codes, 0, code)
				default:
					codes = append(codes, code)
				}
			}
			if len(codes) < 2 {
				t.Errorf("%s names %d code, want several", name, len(codes))
				continue
			}
			meaning, at := byName[name].Meaning, 0
			for _, code := range codes {
				own := meanings[code]
				if own == "" {
					continue
				}
				sentence := sentences(own)[0]
				found := strings.Index(meaning[at:], sentence)
				if found < 0 {
					t.Errorf("%s's meaning %q does not hold %s's %q after its earlier codes' meanings", name, meaning, code, sentence)
					break
				}
				at += found + len(sentence)
			}
		}
		if got, want := joinSentences([]string{"One is. Two is.", "Two is. Three is."}), "One is. Two is. Three is."; got != want {
			t.Errorf("joinSentences = %q, want %q", got, want)
		}
	})

	t.Run("the conditions the routes declare for a name follow its meaning, as one sentence", func(t *testing.T) {
		t.Parallel()
		refusals := []Refusal{
			{Condition: IssueMissing, Code: AskNotFound},
			{Condition: AskMissing, Code: AskNotFound},
			{Condition: AskMissing, Code: AskNotFound},
			{Condition: IssueMissing, Code: DependencyCycle},
			{Condition: ProjectMissing, Code: ParentCycle},
		}
		declared, err := ProblemTypes(refusals)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range declared {
			want := byName[item.Code].Meaning
			switch item.Code {
			case AskNotFound.Name():
				want = joinSentences([]string{want, "Routes answer it for: ask missing; issue missing."})
			case ParentCycle.Name():
				want = joinSentences([]string{want, "Routes answer it for: issue missing; project missing."})
			}
			if item.Meaning != want {
				t.Errorf("%s's meaning = %q, want %q", item.Code, item.Meaning, want)
			}
		}
	})
}
