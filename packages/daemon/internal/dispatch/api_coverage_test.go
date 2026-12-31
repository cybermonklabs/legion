package dispatch_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	daemonModule  = "github.com/sjawhar/legion/daemon"
	envoyModule   = "github.com/sjawhar/envoy"
	clientPackage = daemonModule + "/internal/dispatch"
)

type goSources struct {
	t         *testing.T
	constants map[string]map[string]goConstant
}

type goConstant struct {
	value   ast.Expr
	imports map[string]string
}

func (s *goSources) files(dir string) map[string]*ast.File {
	s.t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		s.t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			s.t.Fatal(err)
		}
		files[name] = file
	}
	return files
}

func importsOf(file *ast.File) map[string]string {
	imports := map[string]string{}
	for _, spec := range file.Imports {
		target, _ := strconv.Unquote(spec.Path.Value)
		name := path.Base(target)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = target
	}
	return imports
}

func (s *goSources) constantsOf(pkg string) map[string]goConstant {
	s.t.Helper()
	if found, read := s.constants[pkg]; read {
		return found
	}
	dir := "../../" + strings.TrimPrefix(pkg, daemonModule)
	if rest, ok := strings.CutPrefix(pkg, envoyModule); ok {
		dir = "../../../envoy" + rest
	}
	found := map[string]goConstant{}
	for _, file := range s.files(dir) {
		imports := importsOf(file)
		ast.Inspect(file, func(node ast.Node) bool {
			if spec, ok := node.(*ast.ValueSpec); ok && len(spec.Names) == len(spec.Values) {
				for i, name := range spec.Names {
					found[name.Name] = goConstant{value: spec.Values[i], imports: imports}
				}
			}
			return true
		})
	}
	s.constants[pkg] = found
	return found
}

func (s *goSources) text(expr ast.Expr, pkg string, imports map[string]string) (string, bool) {
	s.t.Helper()
	name := ""
	switch expr := expr.(type) {
	case *ast.BasicLit:
		value, err := strconv.Unquote(expr.Value)
		return value, err == nil && expr.Kind == token.STRING
	case *ast.Ident:
		name = expr.Name
	case *ast.SelectorExpr:
		of, ok := expr.X.(*ast.Ident)
		if !ok || !strings.HasPrefix(imports[of.Name], daemonModule+"/") && !strings.HasPrefix(imports[of.Name], envoyModule+"/") {
			return "", false
		}
		pkg, name = imports[of.Name], expr.Sel.Name
	}
	constant, ok := s.constantsOf(pkg)[name]
	if !ok {
		return "", false
	}
	return s.text(constant.value, pkg, constant.imports)
}

func takesCode(decl ast.Decl) bool {
	function, ok := decl.(*ast.FuncDecl)
	return ok && slices.ContainsFunc(function.Type.Params.List, func(field *ast.Field) bool {
		return slices.ContainsFunc(field.Names, func(name *ast.Ident) bool { return name.Name == "code" })
	})
}

func isCode(expr ast.Expr, taken bool) bool {
	switch expr := expr.(type) {
	case *ast.Ident:
		return taken && expr.Name == "code"
	case *ast.SelectorExpr:
		_, ok := expr.X.(*ast.Ident)
		return ok && expr.Sel.Name == "Code"
	}
	return false
}

func isHasPrefix(expr ast.Expr) bool {
	called, ok := expr.(*ast.SelectorExpr)
	if !ok || called.Sel.Name != "HasPrefix" {
		return false
	}
	of, ok := called.X.(*ast.Ident)
	return ok && of.Name == "strings"
}

func (s *goSources) refusalCodes(file *ast.File, pkg string) []string {
	s.t.Helper()
	imports := importsOf(file)
	if pkg != clientPackage && !slices.Contains(slices.Collect(maps.Values(imports)), clientPackage) {
		return nil
	}
	var codes []string
	read := func(exprs ...ast.Expr) {
		for _, expr := range exprs {
			switch code, ok := s.text(expr, pkg, imports); {
			case !ok:
				s.t.Errorf("%s compares a refusal code with an expression this test cannot read", pkg)
			case code != "":
				codes = append(codes, code)
			}
		}
	}
	for _, decl := range file.Decls {
		taken := takesCode(decl)
		ast.Inspect(decl, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.BinaryExpr:
				switch {
				case node.Op != token.EQL && node.Op != token.NEQ:
				case isCode(node.X, taken):
					read(node.Y)
				case isCode(node.Y, taken):
					read(node.X)
				}
			case *ast.SwitchStmt:
				if node.Tag != nil && isCode(node.Tag, taken) {
					for _, clause := range node.Body.List {
						read(clause.(*ast.CaseClause).List...)
					}
				}
			case *ast.CallExpr:
				if isHasPrefix(node.Fun) && isCode(node.Args[0], taken) {
					read(node.Args[1])
				}
			}
			return true
		})
	}
	return codes
}

func exportedTypes(t *testing.T) map[string]bool {
	t.Helper()
	exported := map[string]bool{}
	err := filepath.WalkDir("../../../envoy/dispatchwire", func(dir string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		for _, file := range (&goSources{t: t}).files(dir) {
			for _, decl := range file.Decls {
				if types, ok := decl.(*ast.GenDecl); ok && types.Tok == token.TYPE {
					for _, spec := range types.Specs {
						exported[spec.(*ast.TypeSpec).Name.Name] = true
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return exported
}

func eachDaemonFile(t *testing.T, visit func(pkg, name string, file *ast.File)) {
	t.Helper()
	sources := &goSources{t: t}
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(dir string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.IsDir() {
				return err
			}
			if entry.Name() == "testdata" {
				return fs.SkipDir
			}
			for name, file := range sources.files(dir) {
				visit(daemonModule+"/"+filepath.ToSlash(strings.TrimPrefix(dir, "../../")), name, file)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func readRefusalCodes(t *testing.T) map[string][]string {
	t.Helper()
	sources := &goSources{t: t, constants: map[string]map[string]goConstant{}}
	found := map[string][]string{}
	eachDaemonFile(t, func(pkg, name string, file *ast.File) {
		for _, code := range sources.refusalCodes(file, pkg) {
			found[code] = append(found[code], name)
		}
	})
	return found
}

var callsUnderV1 = map[string][]string{
	"Approval":              nil,
	"ApprovedVersionBefore": {dispatch.ArtifactNotFound},
	"ArtifactChanges":       nil,
	"Artifacts":             nil,
	"Ask":                   nil,
	"AskThread":             nil,
	"CheckIssueAdmission":   nil,
	"CheckProjectRead":      {dispatch.ProjectNotFound},
	"DeliveryRank":          {"NOT_FOUND"},
	"DocumentVersion":       nil,
	"EventsAfter":           nil,
	"EventsPage":            nil,
	"HandOver":              nil,
	"IssueEvent":            nil,
	"ListChildren":          nil,
	"ListIssues":            nil,
	"NoticeBodiesSince":     nil,
	"ParkedLabelled":        nil,
	"PlanDocument":          {"DOC_SCHEMA", "DOC_NEWER_CONTENT"},
	"PostComment":           {dispatch.IdempotencyKeyReused, dispatch.IdempotencyKeyInFlight, dispatch.IdempotencyKeyCommitted},
	"ProjectDefaultRepo":    nil,
	"ProjectEvent":          nil,
	"PutAttestation":        {dispatch.IssueNotFound},
	"PutDesignGates":        {dispatch.IssueNotFound},
	"PutGatedSteps":         nil,
	"PutPlan":               {dispatch.IssueNotFound, steprecord.CodePlanOtherIssue},
	"PutProjectController":  nil,
	"PutStep":               {dispatch.IssueNotFound, steprecord.CodeWriter, steprecord.CodeOtherIssue},
	"PutStepCommits":        nil,
	"PutStepExperiment":     nil,
	"PutStepRating":         nil,
	"ReleaseClaim":          {dispatch.IssueClaimed, dispatch.ClaimContended},
	"ReplyInThread":         nil,
	"ReplyOnAsk":            nil,
	"ReplyToComment":        nil,
	"ReplyToMessage":        nil,
	"Reviews":               {dispatch.ArtifactNotFound},
	"SetStatusAt":           {"ISSUE_CHANGED", dispatch.ParentContended, "INVALID_JSON"},
	"SetStatusAtKeyed":      nil,
	"Thread":                nil,
	"UploadArtifact":        nil,
	"VersionBlocks":         {"DOC_SCHEMA", "DOC_NEWER_CONTENT"},
	"Whoami":                nil,
}

const directRepliesPath = "/api/v2/comments/{id}/direct-replies"

func TestEachMethodOfTheClientIsComparedWithDispatchsDocument(t *testing.T) {
	t.Parallel()
	client := reflect.TypeFor[*dispatch.HTTPClient]()
	methods := map[string]bool{}
	for method := range client.Methods() {
		methods[method.Name] = true
		_, compared := documentedCalls[method.Name]
		_, old := callsUnderV1[method.Name]
		switch {
		case method.Name == "ReplyToDirectPost":
			if readAPIDocument(t).paths[directRepliesPath] != nil {
				t.Errorf("the document has %s now: compare %s with it", directRepliesPath, method.Name)
			}
		case compared && old:
			t.Errorf("%s is compared: delete it from callsUnderV1", method.Name)
		case !compared && !old:
			t.Errorf("documentedCalls does not compare %s with Dispatch's document", method.Name)
		}
	}
	for _, name := range slices.Concat(slices.Collect(maps.Keys(documentedCalls)), slices.Collect(maps.Keys(callsUnderV1))) {
		if !methods[name] {
			t.Errorf("the client has no method %s: delete it here", name)
		}
	}
}

var answersUnderV1 = map[string][]string{
	"PlanDocument": {`{"number": 1, "blocks": []}`, `{}`},
}

func TestEachCallUnderV1StillGoesThere(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(callsUnderV1)) {
		t.Run(name, func(t *testing.T) {
			var sent []string
			answers := answersUnderV1[name]
			client := dispatch.New("http://dispatch", 1, roundTripper(func(r *http.Request) *http.Response {
				sent = append(sent, r.URL.Path)
				w := httptest.NewRecorder()
				if len(sent) > len(answers) {
					http.NotFound(w, r)
				} else {
					_, _ = w.WriteString(answers[len(sent)-1])
				}
				return w.Result()
			}))
			call := reflect.ValueOf(client).MethodByName(name)
			args := []reflect.Value{reflect.ValueOf(t.Context())}
			for i := 1; i < call.Type().NumIn(); i++ {
				args = append(args, filled(call.Type().In(i)))
			}
			call.Call(args)
			if len(sent) < max(1, len(answers)) || slices.ContainsFunc(sent, func(path string) bool { return !strings.HasPrefix(path, "/api/v1/") }) {
				t.Errorf("%s sends to %v, and not each time to /api/v1: compare it in documentedCalls and delete it from callsUnderV1", name, sent)
			}
		})
	}
}

func filled(t reflect.Type) reflect.Value {
	value := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.Struct:
		for i := range t.NumField() {
			if t.Field(i).IsExported() {
				value.Field(i).Set(filled(t.Field(i).Type))
			}
		}
	case reflect.Pointer:
		value.Set(reflect.New(t.Elem()))
	case reflect.Slice:
		value.Set(reflect.MakeSlice(t, 1, 1))
		value.Index(0).Set(filled(t.Elem()))
	case reflect.String:
		value.SetString("sample")
	case reflect.Int, reflect.Int64:
		value.SetInt(1)
	}
	return value
}

var pathsOutsideTheClient = map[string]string{
	"cmd/legion/rank_readers.go /api/v2/legion/admission-blocks":                "legion rank-readers reads the admission blocks with an HTTP client of its own",
	"cmd/legion/tree_waits.go /api/v1/comments/{}":                              "legion tree-waits reads a comment through the command dispatch api",
	"cmd/legion/tree_waits.go /api/v1/issues/{}":                                "legion tree-waits reads an issue through the command dispatch api",
	"internal/daemon/daemon_credentials.go /api/v1/whoami":                      "the text of a fault names the route of Whoami",
	"internal/daemon/task_launch_brief.go /api/v2/issues/{}/runs/{}/reports/{}": "an agent reads the receipt that its brief names",
	"internal/launcherconn/agentruns.go /api/v2/issues/%s/runs/%s/reports/%s":   "an agent reads the receipt that the answer to its report names",
}

var dispatchPath = regexp.MustCompile("/api/v[12]/[^\\s\"'`?,;)]*")

func joinedText(expr ast.Expr, other func(ast.Expr)) string {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if value, err := strconv.Unquote(expr.Value); err == nil {
			return value
		}
	case *ast.BinaryExpr:
		return joinedText(expr.X, other) + joinedText(expr.Y, other)
	default:
		other(expr)
	}
	return "{}"
}

func dispatchAddresses(node ast.Node, found func(string)) {
	ast.Inspect(node, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		literal, isLiteral := expr.(*ast.BasicLit)
		joined, isJoined := expr.(*ast.BinaryExpr)
		if !ok || !(isLiteral && literal.Kind == token.STRING) && !(isJoined && joined.Op == token.ADD) {
			return true
		}
		text := joinedText(expr, func(part ast.Expr) { dispatchAddresses(part, found) })
		for _, address := range dispatchPath.FindAllString(text, -1) {
			found(strings.TrimRight(address, ".:"))
		}
		return false
	})
}

func TestEachPathOutsideTheClientIsNamed(t *testing.T) {
	t.Parallel()
	found := map[string]bool{}
	eachDaemonFile(t, func(pkg, name string, file *ast.File) {
		if pkg == clientPackage {
			return
		}
		dispatchAddresses(file, func(address string) {
			found[filepath.ToSlash(strings.TrimPrefix(name, "../../"))+" "+address] = true
		})
	})
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if pathsOutsideTheClient[name] == "" {
			t.Errorf("%s: give the client a method for the call, or name the file and the address in pathsOutsideTheClient", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(pathsOutsideTheClient)) {
		if !found[name] {
			t.Errorf("no file of the daemon names %s: delete it from pathsOutsideTheClient", name)
		}
	}
}

var codesOfNoCall = map[string]string{
	"NO_ROUTE": "Dispatch answers it for a path that no route serves, so no route lists it",
}

func TestEachRefusalCodeTheDaemonReadsIsInDispatchsDocument(t *testing.T) {
	t.Parallel()
	known := map[string]bool{}
	for code := range codesOfNoCall {
		known[code] = true
	}
	for _, call := range documentedCalls {
		for _, code := range call.refusals {
			known[code] = true
		}
	}
	for _, code := range slices.Concat(slices.Collect(maps.Values(callsUnderV1))...) {
		known[code] = true
	}
	read := readRefusalCodes(t)
	for _, code := range slices.Sorted(maps.Keys(read)) {
		if !known[code] {
			t.Errorf("%s reads the refusal code %s: give it to the row of documentedCalls whose call it answers", read[code][0], code)
		}
	}
	for _, code := range slices.Sorted(maps.Keys(known)) {
		if read[code] == nil {
			t.Errorf("the daemon does not read the refusal code %s: delete it here", code)
		}
	}
}
