package api

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

//go:embed capability_judge.go capability_judges_*.go rule_call.go decode_v2.go artifacts.go
var judgeBodySources embed.FS

type judgedBodyRoute struct {
	name   string
	route  apiRoute
	judged judgedRoute
}

func TestEachJudgeReadsTheBodyItsRouteDecodes(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	var routes []judgedBodyRoute
	for _, route := range rig.served.routes() {
		name := route.Method + " " + route.Pattern
		if declared, held := judgedRoutes[name]; held {
			routes = append(routes, judgedBodyRoute{name: name, route: route, judged: declared})
		}
	}
	if len(routes) == 0 {
		t.Fatal("no mounted route has a capability judge")
	}
	t.Run("reads", func(t *testing.T) {
		shapes := make([]judgedBodyShape, 0, len(routes))
		for _, each := range routes {
			shapes = append(shapes, each.shape())
		}
		for _, fault := range judgedBodyFaults(judgeBodySourcesOf(t, embeddedJudgeSources(t)), shapes) {
			t.Error(fault)
		}
	})
	t.Run("asserts", func(t *testing.T) {
		requireJudgedBodyAsserts(t, rig, routes)
	})
}

func TestTheJudgeBodyWalkFaultsEachReadItCannotMatch(t *testing.T) {
	t.Parallel()
	const (
		judge      = "func (s *server) judgeOne(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {\n"
		oneTargets = "func (s *server) oneTargets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error) {\n" +
			"\t_, ok := step.decoded.body.(oneInput)\n\treturn ok, nil\n}\n"
		check = "func (step ruleStep) check() error {\n\tif _, ok := step.decoded.body.(otherInput); !ok {\n\t\treturn errors.New(\"no\")\n\t}\n\treturn nil\n}\n"
	)
	one := []judgedBodyShape{{name: "POST /one", declared: []string{"oneInput"}, judge: "server.judgeOne"}}
	targeted := []judgedBodyShape{{name: "POST /one", declared: []string{"oneInput"}, judge: "server.judgeOne", bodyTargets: "server.oneTargets"}}
	rows := []struct {
		name   string
		source string
		shapes []judgedBodyShape
		want   []string
	}{
		{
			name: "a helper the walk follows, testing the declared type",
			source: judge + "\treturn nil, readOne(step.decoded.body)\n}\n" +
				"func readOne(body any) error {\n\tif _, ok := body.(oneInput); !ok {\n\t\treturn errors.New(\"no\")\n\t}\n\treturn nil\n}\n",
			shapes: one,
		},
		{
			name:   "a comma-ok of a type the route does not declare",
			source: judge + "\tif _, ok := step.decoded.body.(otherInput); ok {\n\t\treturn nil, nil\n\t}\n\t_ = step.decoded.body.(oneInput)\n\treturn nil, nil\n}\n",
			shapes: one,
			want:   []string{"POST /one: its judge tests its body for otherInput at judges.go:"},
		},
		{
			name: "a local function value handed the body",
			source: judge + "\tread := func(body any) bool {\n\t\t_, ok := body.(otherInput)\n\t\treturn ok\n\t}\n" +
				"\tif read(step.decoded.body) {\n\t\treturn nil, nil\n\t}\n\t_ = step.decoded.body.(oneInput)\n\treturn nil, nil\n}\n",
			shapes: one,
			want:   []string{"server.judgeOne hands the step or its body to read, a local function value, which the walk cannot follow"},
		},
		{
			name:   "an imported helper handed the body",
			source: judge + "\t_ = step.decoded.body.(oneInput)\n\t_, err := json.Marshal(step.decoded.body)\n\treturn nil, err\n}\n",
			shapes: one,
			want:   []string{"server.judgeOne hands the step or its body to json.Marshal, in an imported package, which the walk cannot follow"},
		},
		{
			name: "a type switch whose default hands the body to an imported helper",
			source: judge + "\tswitch body := step.decoded.body.(type) {\n\tcase oneInput:\n\t\treturn nil, nil\n\tdefault:\n" +
				"\t\treturn nil, fmt.Errorf(\"%T\", body)\n\t}\n}\n",
			shapes: one,
			want:   []string{"server.judgeOne hands the step or its body to fmt.Errorf, in an imported package, which the walk cannot follow"},
		},
		{
			name:   "a builtin handed the body",
			source: judge + "\t_ = step.decoded.body.(oneInput)\n\tpanic(step.decoded.body)\n}\n",
			shapes: one,
			want:   []string{"server.judgeOne hands the step or its body to panic, a builtin, which the walk cannot follow"},
		},
		{
			name:   "the body stored in a literal",
			source: judge + "\t_ = step.decoded.body.(oneInput)\n\tkept := keptBody{body: step.decoded.body}\n\treturn nil, kept.check()\n}\n",
			shapes: one,
			want:   []string{"server.judgeOne: the step or its body leaves the walk at judges.go:"},
		},
		{
			name:   "a body read on a route that declares none",
			source: judge + "\t_ = step.decoded.body.(oneInput)\n\treturn nil, nil\n}\n",
			shapes: []judgedBodyShape{{name: "POST /none", judge: "server.judgeOne"}},
			want:   []string{"POST /none declares no body, and its judge reads one as oneInput"},
		},
		{
			name: "a shared helper testing a type no route that reaches it declares",
			source: "func (s *server) judgeA(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {\n" +
				"\treturn nil, pick(step.decoded.body)\n}\n" +
				"func (s *server) judgeB(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {\n" +
				"\treturn nil, pick(step.decoded.body)\n}\n" +
				"func (s *server) judgeC(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {\n" +
				"\t_ = step.decoded.body.(cInput)\n\treturn nil, nil\n}\n" +
				"func pick(body any) error {\n\tswitch body.(type) {\n\tcase aInput, bInput, cInput:\n\t\treturn nil\n\t}\n\treturn errors.New(\"no\")\n}\n",
			shapes: []judgedBodyShape{
				{name: "POST /a", declared: []string{"aInput"}, judge: "server.judgeA"},
				{name: "POST /b", declared: []string{"bInput"}, judge: "server.judgeB"},
				{name: "POST /c", declared: []string{"cInput"}, judge: "server.judgeC"},
			},
			want: []string{
				"POST /a: its judge tests its body for cInput at judges.go:",
				"POST /b: its judge tests its body for cInput at judges.go:",
			},
		},
		{
			name: "a route's body-target read through judgedRoutes, which the walk follows",
			source: judge + "\treturn nil, s.targets(ctx, q, caller, step)\n}\n" +
				"func (s *server) targets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) error {\n" +
				"\tif read := judgedRoutes[\"POST /one\"].bodyTargets; read != nil {\n\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn err\n\t}\n\treturn nil\n}\n" +
				"func (s *server) oneTargets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error) {\n" +
				"\t_, ok := step.decoded.body.(oneInput)\n\treturn ok, nil\n}\n",
			shapes: []judgedBodyShape{{name: "POST /one", declared: []string{"oneInput"}, judge: "server.judgeOne", bodyTargets: "server.oneTargets"}},
		},
		{
			name: "a route's body-target read keyed by its step's route, which the walk follows",
			source: judge + "\troute := step.route.Method + \" \" + step.route.Pattern\n" +
				"\tif read := judgedRoutes[route].bodyTargets; read != nil {\n\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
		},
		{
			name: "a local function value that shadows the body-target read",
			source: judge + "\tif read := judgedRoutes[\"POST /one\"].bodyTargets; read != nil {\n" +
				"\t\tif _, err := read(s, ctx, q, caller, step); err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t}\n" +
				"\tread := func(body any) bool {\n\t\t_, ok := body.(otherInput)\n\t\treturn ok\n\t}\n" +
				"\tif read(step.decoded.body) {\n\t\treturn nil, nil\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
			want:   []string{"server.judgeOne hands the step or its body to read, a local function value, which the walk cannot follow"},
		},
		{
			name: "the body-target read assigned another function",
			source: judge + "\tread := judgedRoutes[\"POST /one\"].bodyTargets\n\tread = otherTargets\n\t_, err := read(s, ctx, q, caller, step)\n\treturn nil, err\n}\n" +
				"func otherTargets(s *server, ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error) {\n" +
				"\t_, ok := step.decoded.body.(otherInput)\n\treturn ok, nil\n}\n" + oneTargets,
			shapes: targeted,
			want:   []string{"server.judgeOne hands the step or its body to read, a local function value, which the walk cannot follow"},
		},
		{
			name: "another route's body-target read",
			source: judge + "\tif read := judgedRoutes[\"POST /other\"].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
			want: []string{"server.judgeOne hands the step or its body to read, which holds judgedRoutes[\"POST /other\"].bodyTargets, " +
				"a key the walk cannot tie to its route"},
		},
		{
			name:   "a method value of the step",
			source: judge + "\t_ = step.decoded.body.(oneInput)\n\tread := step.check\n\treturn nil, read()\n}\n" + check,
			shapes: one,
			want:   []string{"server.judgeOne takes step.check, a method value of the step or its body, which the walk cannot follow"},
		},
		{
			name:   "a parenthesized method call of the step",
			source: judge + "\t_ = step.decoded.body.(oneInput)\n\treturn nil, (step.check)()\n}\n" + check,
			shapes: one,
			want:   []string{"POST /one: its judge tests its body for otherInput at judges.go:"},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			source := "package api\n\nimport (\n\t\"context\"\n\t\"encoding/json\"\n\t\"errors\"\n\t\"fmt\"\n)\n\n" +
				"type ruleStep struct {\n\troute   *apiRoute\n\tpath    pathValues\n\tdecoded *v2Request\n}\n\n" +
				"type v2Request struct {\n\tbody    any\n\tmembers map[string]json.RawMessage\n}\n\n" + row.source
			faults := judgedBodyFaults(judgeBodySourcesOf(t, map[string][]byte{"judges.go": []byte(source)}), row.shapes)
			unmatched := slices.Clone(faults)
			for _, want := range row.want {
				index := slices.IndexFunc(unmatched, func(fault string) bool { return strings.Contains(fault, want) })
				if index < 0 {
					t.Errorf("no fault reads %q; the faults are %q", want, faults)
					continue
				}
				unmatched = slices.Delete(unmatched, index, index+1)
			}
			for _, fault := range unmatched {
				t.Errorf("a fault this row does not expect: %s", fault)
			}
		})
	}
}

func requireJudgedBodyAsserts(t *testing.T, rig *privateProjectRig, routes []judgedBodyRoute) {
	t.Helper()
	issue := rig.issue(t, brokerTestProject, "An issue whose routes the judges read", nil)
	document := emptyDocument(t, rig.handler, issue, "Judged notes").ID
	const path = "/api/v2/me/capability-checks"
	callers := map[string]func() *http.Request{
		"a person": func() *http.Request {
			return withPerson(brokerRequest(t, http.MethodPost, path, nil, "", ""), brokerTestPerson)
		},
		"a session's bearer token": func() *http.Request {
			return rig.caller.presenting(t, http.MethodPost, path, scopedToken, nil)
		},
	}
	for _, each := range routes {
		values := judgedStepPath(each.route.Pattern, issue, document)
		bodies := decodableBodies(each.route.Body)
		if len(bodies) == 0 {
			bodies = []any{nil}
		}
		for _, body := range bodies {
			what := "no body"
			if body != nil {
				what = "a body of " + reflect.TypeOf(body).String()
			}
			for who, request := range callers {
				decoded := &v2Request{}
				if body != nil {
					decoded = &v2Request{body: body, bodyRead: true, raw: []byte("{}")}
				}
				route := each.route
				step := ruleStep{route: &route, path: values, decoded: decoded}
				readJudgedBody(t, rig, request(), each.name+" with "+what+" from "+who, step, each.judged)
			}
		}
	}
}

func decodableBodies(body requestBody) []any {
	var bodies []any
	if body.Type != nil {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(body.Type)).Interface())
	}
	for _, arm := range body.Arms {
		bodies = append(bodies, reflect.Zero(reflect.TypeOf(arm)).Interface())
	}
	return bodies
}

func judgedStepPath(pattern, issue, document string) stepPath {
	values := stepPath{}
	segments := strings.Split(pattern, "/")
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") {
			continue
		}
		name := strings.Trim(segment, "{}")
		switch {
		case name == "session_id":
			values[name] = brokerTestSession
		case name == "key" && segments[index-1] == "projects":
			values[name] = brokerTestProject
		case name == "key":
			values[name] = issue
		case segments[index-1] == "artifacts":
			values[name] = document
		default:
			values[name] = capabilityMissingID
		}
	}
	return values
}

func readJudgedBody(t *testing.T, rig *privateProjectRig, request *http.Request, what string, step ruleStep, declared judgedRoute) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the check's transaction: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	caller, err := rig.served.callerOf(request)
	if err != nil {
		t.Fatalf("%s: resolve the caller: %v", what, err)
	}
	if caller, err = caller.withViewer(ctx, tx); err != nil {
		t.Fatalf("%s: read the projects the caller reads: %v", what, err)
	}
	held := withHeldViewer(ctx, caller.viewer)
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		var mismatch *runtime.TypeAssertionError
		if err, ok := recovered.(error); ok && errors.As(err, &mismatch) {
			t.Errorf("%s: the judge asserts a type the route's decoder does not make: %v", what, mismatch)
			return
		}
		t.Logf("%s: the judge panicked on a zero body: %v", what, recovered)
	}()
	_, _ = declared.judge(rig.served, held, tx, caller, step)
	if declared.bodyTargets != nil {
		_, _ = declared.bodyTargets(rig.served, held, tx, caller, step)
	}
}

type judgeBodySourceSet struct {
	files   *token.FileSet
	funcs   map[string]*ast.FuncDecl
	imports map[*ast.FuncDecl]map[string]bool
	fields  map[string]map[string]bool
}

func embeddedJudgeSources(t *testing.T) map[string][]byte {
	t.Helper()
	names, err := fs.Glob(judgeBodySources, "*.go")
	if err != nil || len(names) == 0 {
		t.Fatalf("read the judges' files: %v, %d files", err, len(names))
	}
	files := map[string][]byte{}
	for _, name := range names {
		source, err := judgeBodySources.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		files[name] = source
	}
	return files
}

func judgeBodySourcesOf(t *testing.T, files map[string][]byte) judgeBodySourceSet {
	t.Helper()
	sources := judgeBodySourceSet{files: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, imports: map[*ast.FuncDecl]map[string]bool{},
		fields: map[string]map[string]bool{}}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file, err := parser.ParseFile(sources.files, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		imports := importNamesOf(file)
		for _, declared := range file.Decls {
			switch declared := declared.(type) {
			case *ast.FuncDecl:
				if declared.Body != nil {
					sources.funcs[declaredFuncKey(declared)] = declared
					sources.imports[declared] = imports
				}
			case *ast.GenDecl:
				for _, spec := range declared.Specs {
					if typ, ok := spec.(*ast.TypeSpec); ok {
						if fields, ok := typ.Type.(*ast.StructType); ok {
							sources.fields[typ.Name.Name] = fieldNamesOf(fields)
						}
					}
				}
			}
		}
	}
	return sources
}

func importNamesOf(file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, imported := range file.Imports {
		if imported.Name != nil {
			names[imported.Name.Name] = true
			continue
		}
		path := strings.Split(strings.Trim(imported.Path.Value, `"`), "/")
		name := path[len(path)-1]
		if len(path) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = path[len(path)-2]
		}
		names[name] = true
	}
	return names
}

func declaredFuncKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return typeNameOf(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func typeNameOf(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.StarExpr:
		return typeNameOf(typed.X)
	case *ast.Ident:
		return typed.Name
	case *ast.IndexExpr:
		return typeNameOf(typed.X)
	}
	return ""
}

func judgeFuncKey(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	name = strings.TrimSuffix(name[strings.LastIndex(name, "/")+1:], "-fm")
	_, name, _ = strings.Cut(name, ".")
	receiver, method, isMethod := strings.Cut(name, ".")
	if !isMethod {
		return name
	}
	return strings.Trim(receiver, "(*)") + "." + method
}

var apiPackagePath = reflect.TypeOf(ruleStep{}).PkgPath()

func sourceTypeName(typ reflect.Type) string {
	if typ.Kind() == reflect.Pointer {
		return "*" + sourceTypeName(typ.Elem())
	}
	if typ.PkgPath() == apiPackagePath {
		return typ.Name()
	}
	return typ.String()
}

type judgedBodyShape struct {
	name        string
	declared    []string
	union       bool
	judge       string
	bodyTargets string
}

func (each judgedBodyRoute) shape() judgedBodyShape {
	shape := judgedBodyShape{name: each.name, union: len(each.route.Body.Arms) > 0, judge: judgeFuncKey(each.judged.judge)}
	for _, body := range decodableBodies(each.route.Body) {
		if name := sourceTypeName(reflect.TypeOf(body)); !slices.Contains(shape.declared, name) {
			shape.declared = append(shape.declared, name)
		}
	}
	if each.judged.bodyTargets != nil {
		shape.bodyTargets = judgeFuncKey(each.judged.bodyTargets)
	}
	return shape
}

func (shape judgedBodyShape) roots() []string {
	if shape.bodyTargets == "" {
		return []string{shape.judge}
	}
	return []string{shape.judge, shape.bodyTargets}
}

type judgedBodyRead struct {
	typ    string
	tested bool
	site   string
}

func judgedBodyFaults(sources judgeBodySourceSet, shapes []judgedBodyShape) []string {
	var faults []string
	reads := map[string][]judgedBodyRead{}
	declaredAt := map[string]map[string]bool{}
	for _, shape := range shapes {
		walk := &judgedBodyWalk{sources: sources, route: shape.name, bodyTargets: shape.bodyTargets, seen: map[string]bool{}}
		for _, root := range shape.roots() {
			fn := sources.funcs[root]
			if fn == nil {
				faults = append(faults, shape.name+": its judge "+root+" is in none of the files the test reads (judgeBodySources)")
				continue
			}
			walk.function(root, stepHoldersOf(fn))
		}
		for _, fault := range walk.faults {
			faults = append(faults, shape.name+": "+fault)
		}
		reads[shape.name] = walk.reads
		for _, read := range walk.reads {
			if declaredAt[read.site] == nil {
				declaredAt[read.site] = map[string]bool{}
			}
			for _, declared := range shape.declared {
				declaredAt[read.site][declared] = true
			}
		}
	}
	for _, shape := range shapes {
		read := map[string]bool{}
		for _, got := range reads[shape.name] {
			read[got.typ] = true
			switch {
			case len(shape.declared) == 0:
				faults = append(faults, fmt.Sprintf("%s declares no body, and its judge reads one as %s at %s", shape.name, got.typ, got.site))
			case slices.Contains(shape.declared, got.typ):
			case got.tested && declaredAt[got.site][got.typ]:
			case got.tested:
				faults = append(faults, fmt.Sprintf("%s: its judge tests its body for %s at %s, which no route that reaches that read declares; the route declares %v",
					shape.name, got.typ, got.site, shape.declared))
			default:
				faults = append(faults, fmt.Sprintf("%s: its judge reads its body as %s at %s, and the route declares %v", shape.name, got.typ, got.site, shape.declared))
			}
		}
		if len(reads[shape.name]) == 0 {
			if shape.union {
				faults = append(faults, fmt.Sprintf("%s decodes a union of %v, and its judge reads none of them", shape.name, shape.declared))
			}
			continue
		}
		for _, body := range shape.declared {
			if !read[body] {
				faults = append(faults, fmt.Sprintf("%s decodes %s, and its judge reads its body as no such value", shape.name, body))
			}
		}
	}
	return faults
}

type judgedBodyHolders struct {
	steps, decoded, bodies map[string]bool
	scoped                 []judgedBodyScope
}

type judgedBodyScope struct {
	name     string
	from, to token.Pos
}

func newJudgedBodyHolders() judgedBodyHolders {
	return judgedBodyHolders{steps: map[string]bool{}, decoded: map[string]bool{}, bodies: map[string]bool{}}
}

func stepHoldersOf(fn *ast.FuncDecl) judgedBodyHolders {
	holders := newJudgedBodyHolders()
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			switch typeNameOf(field.Type) {
			case "ruleStep":
				holders.steps[name.Name] = true
			case "v2Request":
				holders.decoded[name.Name] = true
			}
		}
	}
	return holders
}

func (h judgedBodyHolders) clone() judgedBodyHolders {
	return judgedBodyHolders{steps: maps.Clone(h.steps), decoded: maps.Clone(h.decoded), bodies: maps.Clone(h.bodies), scoped: slices.Clone(h.scoped)}
}

func (h judgedBodyHolders) signature() string {
	var parts []string
	for kind, names := range map[string]map[string]bool{"step": h.steps, "decoded": h.decoded, "body": h.bodies} {
		for name := range names {
			parts = append(parts, kind+":"+name)
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (h judgedBodyHolders) empty() bool {
	return len(h.steps) == 0 && len(h.decoded) == 0 && len(h.bodies) == 0
}

func (h judgedBodyHolders) isStep(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.steps[expr.Name]
	case *ast.UnaryExpr:
		return expr.Op == token.AND && h.isStep(expr.X)
	case *ast.StarExpr:
		return h.isStep(expr.X)
	}
	return false
}

func (h judgedBodyHolders) isDecoded(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.decoded[expr.Name]
	case *ast.SelectorExpr:
		return expr.Sel.Name == "decoded" && h.isStep(expr.X)
	}
	return false
}

func (h judgedBodyHolders) isBody(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if h.bodies[expr.Name] {
			return true
		}
		return slices.ContainsFunc(h.scoped, func(scope judgedBodyScope) bool {
			return scope.name == expr.Name && scope.from <= expr.Pos() && expr.Pos() < scope.to
		})
	case *ast.SelectorExpr:
		return expr.Sel.Name == "body" && h.isDecoded(expr.X)
	}
	return false
}

func (h judgedBodyHolders) holds(node ast.Node) bool {
	expr, ok := node.(ast.Expr)
	return ok && (h.isStep(expr) || h.isDecoded(expr) || h.isBody(expr))
}

func (h judgedBodyHolders) handFrom(from judgedBodyHolders, name string, value ast.Expr) {
	switch {
	case name == "" || name == "_":
	case from.isStep(value):
		h.steps[name] = true
	case from.isDecoded(value):
		h.decoded[name] = true
	case from.isBody(value):
		h.bodies[name] = true
	}
}

type judgedBodyWalk struct {
	sources     judgeBodySourceSet
	route       string
	bodyTargets string
	seen        map[string]bool
	reads       []judgedBodyRead
	faults      []string
}

func (w *judgedBodyWalk) function(key string, given judgedBodyHolders) {
	if w.seen[key+"|"+given.signature()] {
		return
	}
	w.seen[key+"|"+given.signature()] = true
	fn := w.sources.funcs[key]
	holders := given.clone()
	tested := map[*ast.TypeAssertExpr]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
				if assert, ok := ast.Unparen(node.Rhs[0]).(*ast.TypeAssertExpr); ok && assert.Type != nil && holders.isBody(assert.X) {
					tested[assert] = true
					w.read(assert.Type, true, assert)
				}
			}
			if len(node.Lhs) == len(node.Rhs) {
				for index, lhs := range node.Lhs {
					if name, ok := lhs.(*ast.Ident); ok {
						holders.handFrom(holders, name.Name, node.Rhs[index])
					}
				}
			}
		case *ast.ValueSpec:
			if len(node.Names) == len(node.Values) {
				for index, name := range node.Names {
					holders.handFrom(holders, name.Name, node.Values[index])
				}
			}
		case *ast.TypeSwitchStmt:
			assert := typeSwitchAssertOf(node)
			if assert == nil || !holders.isBody(assert.X) {
				return true
			}
			tested[assert] = true
			bound := typeSwitchBoundName(node)
			for _, clause := range node.Body.List {
				clause := clause.(*ast.CaseClause)
				for _, typ := range clause.List {
					if ident, ok := typ.(*ast.Ident); !ok || ident.Name != "nil" {
						w.read(typ, true, assert)
					}
				}
				if bound != "" && len(clause.List) != 1 {
					holders.scoped = append(holders.scoped, judgedBodyScope{name: bound, from: clause.Pos(), to: clause.End()})
				}
			}
		}
		return true
	})
	w.uses(key, fn, holders, judgedBodyLocalsOf(fn), tested)
}

func (w *judgedBodyWalk) uses(key string, fn *ast.FuncDecl, holders judgedBodyHolders, locals judgedBodyLocals, tested map[*ast.TypeAssertExpr]bool) {
	called := map[*ast.CallExpr]bool{}
	var parents []ast.Node
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		if assert, ok := node.(*ast.TypeAssertExpr); ok && assert.Type != nil && !tested[assert] && holders.isBody(assert.X) {
			w.read(assert.Type, false, assert)
		}
		if len(parents) > 0 && holders.holds(node) && !holders.holds(parents[len(parents)-1]) {
			if call := w.use(key, node.(ast.Expr), holders, parents); call != nil && !called[call] {
				called[call] = true
				w.call(key, call, holders, locals)
			}
		}
		parents = append(parents, node)
		return true
	})
}

func (w *judgedBodyWalk) use(key string, held ast.Expr, holders judgedBodyHolders, parents []ast.Node) *ast.CallExpr {
	switch parent := parents[len(parents)-1].(type) {
	case *ast.SelectorExpr:
		if parent.X != held {
			return nil
		}
		depth := 2
		for {
			if _, paren := parentAt(parents, depth).(*ast.ParenExpr); !paren {
				break
			}
			depth++
		}
		if call, ok := parentAt(parents, depth).(*ast.CallExpr); ok && ast.Unparen(call.Fun) == ast.Expr(parent) {
			return call
		}
		if w.sources.fields[heldTypeOf(held, holders)][parent.Sel.Name] {
			return nil
		}
		w.fault(fmt.Sprintf("%s: %s takes %s, a method value of the step or its body, which the walk cannot follow",
			w.sources.files.Position(parent.Pos()), key, types.ExprString(parent)))
		return nil
	case *ast.CallExpr:
		if parent.Fun != held {
			return parent
		}
	case *ast.KeyValueExpr:
		if parent.Key == held {
			return nil
		}
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, held) {
			return nil
		}
		if index := slices.Index(parent.Rhs, held); len(parent.Lhs) == len(parent.Rhs) {
			if _, local := parent.Lhs[index].(*ast.Ident); local {
				return nil
			}
		}
	case *ast.TypeAssertExpr, *ast.BinaryExpr, *ast.Field, *ast.ValueSpec, *ast.LabeledStmt, *ast.BranchStmt:
		return nil
	case *ast.RangeStmt:
		if parent.X != held {
			return nil
		}
	}
	w.fault(fmt.Sprintf("%s: the step or its body leaves the walk at %s (%s), which the walk cannot follow",
		key, w.sources.files.Position(held.Pos()), types.ExprString(held)))
	return nil
}

func parentAt(parents []ast.Node, depth int) ast.Node {
	if len(parents) < depth {
		return nil
	}
	return parents[len(parents)-depth]
}

func (w *judgedBodyWalk) call(caller string, call *ast.CallExpr, holders judgedBodyHolders, locals judgedBodyLocals) {
	fn := w.sources.funcs[caller]
	handed := fmt.Sprintf("%s: %s hands the step or its body to %s", w.sources.files.Position(call.Pos()), caller, types.ExprString(call.Fun))
	args := call.Args
	var key string
	var receiver ast.Expr
	throughValue := false
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		binding := locals.of(fun)
		switch {
		case binding != nil:
			routeKey, holdsTargets := bodyTargetsKeyOf(locals.once(binding), locals)
			switch {
			case !holdsTargets:
				w.fault(handed + ", a local function value, which the walk cannot follow")
				return
			case !w.isRouteKey(routeKey, holders, locals):
				w.fault(handed + ", which holds judgedRoutes[" + types.ExprString(routeKey) + "].bodyTargets, a key the walk cannot tie to its route")
				return
			case w.bodyTargets == "":
				return
			}
			key, throughValue = w.bodyTargets, true
		case types.Universe.Lookup(fun.Name) != nil:
			w.fault(handed + ", a builtin, which the walk cannot follow")
			return
		default:
			key = fun.Name
		}
	case *ast.SelectorExpr:
		switch {
		case holders.isStep(fun.X):
			key, receiver = "ruleStep."+fun.Sel.Name, fun.X
		case holders.isDecoded(fun.X):
			key, receiver = "v2Request."+fun.Sel.Name, fun.X
		case isReceiverIdent(fun.X, fn, locals):
			key = typeNameOf(fn.Recv.List[0].Type) + "." + fun.Sel.Name
		case isImportIdent(fun.X, w.sources.imports[fn], locals):
			w.fault(handed + ", in an imported package, which the walk cannot follow")
			return
		}
	}
	callee := w.sources.funcs[key]
	if key == "" || callee == nil {
		w.fault(handed + ", which is in none of the files the test reads (judgeBodySources)")
		return
	}
	if throughValue && callee.Recv != nil && len(args) > 0 {
		receiver, args = args[0], args[1:]
	}
	given := newJudgedBodyHolders()
	params := paramNamesOf(callee)
	for index, arg := range args {
		if len(params) == 0 {
			break
		}
		given.handFrom(holders, params[min(index, len(params)-1)], arg)
	}
	if receiver != nil && callee.Recv != nil && len(callee.Recv.List) > 0 && len(callee.Recv.List[0].Names) > 0 {
		given.handFrom(holders, callee.Recv.List[0].Names[0].Name, receiver)
	}
	if !given.empty() {
		w.function(key, given)
	}
}

func (w *judgedBodyWalk) read(typ ast.Expr, tested bool, at ast.Node) {
	w.reads = append(w.reads, judgedBodyRead{typ: types.ExprString(typ), tested: tested, site: w.sources.files.Position(at.Pos()).String()})
}

func (w *judgedBodyWalk) fault(message string) {
	w.faults = append(w.faults, message)
}

func heldTypeOf(held ast.Expr, holders judgedBodyHolders) string {
	switch {
	case holders.isStep(held):
		return "ruleStep"
	case holders.isDecoded(held):
		return "v2Request"
	}
	return ""
}

func fieldNamesOf(fields *ast.StructType) map[string]bool {
	names := map[string]bool{}
	for _, field := range fields.Fields.List {
		if len(field.Names) == 0 {
			names[typeNameOf(field.Type)] = true
		}
		for _, name := range field.Names {
			names[name.Name] = true
		}
	}
	return names
}

func bodyTargetsKeyOf(expr ast.Expr, locals judgedBodyLocals) (ast.Expr, bool) {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "bodyTargets" {
		return nil, false
	}
	index, ok := ast.Unparen(selector.X).(*ast.IndexExpr)
	if !ok {
		return nil, false
	}
	routes, ok := ast.Unparen(index.X).(*ast.Ident)
	if !ok || routes.Name != "judgedRoutes" || locals.of(routes) != nil {
		return nil, false
	}
	return index.Index, true
}

func (w *judgedBodyWalk) isRouteKey(key ast.Expr, holders judgedBodyHolders, locals judgedBodyLocals) bool {
	switch key := ast.Unparen(key).(type) {
	case *ast.BasicLit:
		name, err := strconv.Unquote(key.Value)
		return key.Kind == token.STRING && err == nil && name == w.route
	case *ast.Ident:
		binding := locals.of(key)
		return binding != nil && w.isRouteKey(locals.once(binding), holders, locals)
	case *ast.BinaryExpr:
		method, ok := ast.Unparen(key.X).(*ast.BinaryExpr)
		if key.Op != token.ADD || !ok || method.Op != token.ADD {
			return false
		}
		space, ok := ast.Unparen(method.Y).(*ast.BasicLit)
		return ok && space.Value == `" "` && isStepRouteField(method.X, "Method", holders) && isStepRouteField(key.Y, "Pattern", holders)
	}
	return false
}

func isStepRouteField(expr ast.Expr, field string, holders judgedBodyHolders) bool {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != field {
		return false
	}
	route, ok := ast.Unparen(selector.X).(*ast.SelectorExpr)
	return ok && route.Sel.Name == "route" && holders.isStep(route.X)
}

func isReceiverIdent(expr ast.Expr, fn *ast.FuncDecl, locals judgedBodyLocals) bool {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return false
	}
	binding := locals.of(expr)
	return binding != nil && binding == fn.Recv.List[0].Names[0]
}

func isImportIdent(expr ast.Expr, imports map[string]bool, locals judgedBodyLocals) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && imports[ident.Name] && locals.of(ident) == nil
}

func typeSwitchAssertOf(node *ast.TypeSwitchStmt) *ast.TypeAssertExpr {
	var expr ast.Expr
	switch assign := node.Assign.(type) {
	case *ast.AssignStmt:
		if len(assign.Rhs) == 1 {
			expr = assign.Rhs[0]
		}
	case *ast.ExprStmt:
		expr = assign.X
	}
	if expr == nil {
		return nil
	}
	assert, _ := ast.Unparen(expr).(*ast.TypeAssertExpr)
	return assert
}

func typeSwitchBoundName(node *ast.TypeSwitchStmt) string {
	if assign, ok := node.Assign.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 {
		if name, ok := assign.Lhs[0].(*ast.Ident); ok && name.Name != "_" {
			return name.Name
		}
	}
	return ""
}

func paramNamesOf(fn *ast.FuncDecl) []string {
	var names []string
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "_")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

type judgedBodyLocals struct {
	bindings map[*ast.Ident]*ast.Ident
	values   map[*ast.Ident]ast.Expr
	writes   map[*ast.Ident]int
}

type judgedBodyBlock struct {
	from, to token.Pos
	names    map[string]judgedBodyName
}

type judgedBodyName struct {
	binding *ast.Ident
	from    token.Pos
}

func judgedBodyLocalsOf(fn *ast.FuncDecl) judgedBodyLocals {
	locals := judgedBodyLocals{bindings: map[*ast.Ident]*ast.Ident{}, values: map[*ast.Ident]ast.Expr{}, writes: map[*ast.Ident]int{}}
	var blocks []*judgedBodyBlock
	opened := map[*ast.BlockStmt]bool{}
	open := func(node ast.Node) {
		blocks = append(blocks, &judgedBodyBlock{from: node.Pos(), to: node.End(), names: map[string]judgedBodyName{}})
	}
	innermost := func(at token.Pos, name string) *judgedBodyBlock {
		var found *judgedBodyBlock
		for _, block := range blocks {
			declared, held := block.names[name]
			if block.from <= at && at < block.to && (name == "" || held && declared.from <= at) && (found == nil || block.from >= found.from) {
				found = block
			}
		}
		return found
	}
	declare := func(ident *ast.Ident, at, from token.Pos, value ast.Expr) {
		if ident.Name == "_" {
			return
		}
		innermost(at, "").names[ident.Name] = judgedBodyName{binding: ident, from: from}
		locals.bindings[ident] = ident
		locals.writes[ident]++
		if value != nil {
			locals.values[ident] = value
		}
	}
	params := func(body *ast.BlockStmt, lists ...*ast.FieldList) {
		open(body)
		opened[body] = true
		for _, list := range lists {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				for _, name := range field.Names {
					declare(name, body.Pos(), body.Pos(), nil)
				}
			}
		}
	}
	params(fn.Body, fn.Recv, fn.Type.Params, fn.Type.Results)
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			params(node.Body, node.Type.Params, node.Type.Results)
		case *ast.BlockStmt:
			if !opened[node] {
				open(node)
			}
		case *ast.RangeStmt:
			open(node)
			if node.Tok == token.DEFINE {
				for _, bound := range []ast.Expr{node.Key, node.Value} {
					if name, ok := bound.(*ast.Ident); ok {
						declare(name, node.Pos(), node.X.End(), nil)
					}
				}
			}
		case *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.CaseClause, *ast.CommClause:
			open(node)
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE {
				return true
			}
			block := innermost(node.Pos(), "")
			for index, lhs := range node.Lhs {
				name, ok := lhs.(*ast.Ident)
				if !ok || name.Name == "_" {
					continue
				}
				if declared, held := block.names[name.Name]; held {
					locals.bindings[name] = declared.binding
					locals.writes[declared.binding]++
					continue
				}
				var value ast.Expr
				if len(node.Lhs) == len(node.Rhs) {
					value = node.Rhs[index]
				}
				declare(name, node.Pos(), node.End(), value)
			}
		case *ast.ValueSpec:
			for index, name := range node.Names {
				var value ast.Expr
				if len(node.Names) == len(node.Values) {
					value = node.Values[index]
				}
				declare(name, node.Pos(), node.End(), value)
			}
		case *ast.TypeSpec:
			declare(node.Name, node.Pos(), node.Name.Pos(), nil)
		}
		return true
	})
	named := map[*ast.Ident]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			named[node.Sel] = true
		case *ast.CompositeLit:
			for _, element := range node.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok {
						named[key] = true
					}
				}
			}
		case *ast.LabeledStmt:
			named[node.Label] = true
		case *ast.BranchStmt:
			if node.Label != nil {
				named[node.Label] = true
			}
		case *ast.Field:
			for _, name := range node.Names {
				named[name] = true
			}
		case *ast.Ident:
			if named[node] || locals.bindings[node] != nil {
				return true
			}
			if block := innermost(node.Pos(), node.Name); block != nil {
				locals.bindings[node] = block.names[node.Name].binding
			}
		}
		return true
	})
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		var written []ast.Expr
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE {
				written = node.Lhs
			}
		case *ast.IncDecStmt:
			written = []ast.Expr{node.X}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				written = []ast.Expr{node.X}
			}
		case *ast.RangeStmt:
			if node.Tok == token.ASSIGN {
				written = []ast.Expr{node.Key, node.Value}
			}
		}
		for _, expr := range written {
			if binding := locals.of(expr); binding != nil {
				locals.writes[binding]++
			}
		}
		return true
	})
	return locals
}

func (locals judgedBodyLocals) of(expr ast.Expr) *ast.Ident {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return nil
	}
	return locals.bindings[ident]
}

func (locals judgedBodyLocals) once(binding *ast.Ident) ast.Expr {
	if locals.writes[binding] != 1 {
		return nil
	}
	return locals.values[binding]
}
