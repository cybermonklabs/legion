package api

import (
	"context"
	"embed"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"slices"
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
			name: "a copy of the step that keeps its route, keying the body-target read, which the walk follows",
			source: judge + "\tother := step\n" +
				"\tif read := judgedRoutes[other.route.Method + \" \" + other.route.Pattern].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, other)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
		},
		{
			name: "the step's route read through another name, keying the body-target read, which the walk follows",
			source: judge + "\troute := step.route\n\tif route == nil {\n\t\treturn nil, nil\n\t}\n" +
				"\tif read := judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
		},
		{
			name: "the step's route changed through another name, keying the body-target read",
			source: judge + "\troute := step.route\n\troute.Pattern = \"/other\"\n" +
				"\tif read := judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
			want: []string{"server.judgeOne hands the step or its body to read, which holds " +
				"judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets, a key the walk cannot tie to its route"},
		},
		{
			name: "the step's route changed through a copy of the step, keying the body-target read",
			source: judge + "\tother := step\n\t*other.route = apiRoute{}\n" +
				"\tif read := judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
			want: []string{"server.judgeOne hands the step or its body to read, which holds " +
				"judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets, a key the walk cannot tie to its route"},
		},
		{
			name: "a copy of the step given another route, keying the body-target read",
			source: judge + "\tother := step\n\tother.route = &apiRoute{}\n" +
				"\tif read := judgedRoutes[other.route.Method + \" \" + other.route.Pattern].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, other)\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n" + oneTargets,
			shapes: targeted,
			want: []string{"server.judgeOne hands the step or its body to read, which holds " +
				"judgedRoutes[other.route.Method + \" \" + other.route.Pattern].bodyTargets, a key the walk cannot tie to its route"},
		},
		{
			name: "a helper handed a copy of the step given another route, keying the body-target read by its parameter's name",
			source: judge + "\tother := step\n\tother.route = &apiRoute{}\n\treturn nil, s.targets(ctx, q, caller, other)\n}\n" +
				"func (s *server) targets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) error {\n" +
				"\tif read := judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets; read != nil {\n" +
				"\t\t_, err := read(s, ctx, q, caller, step)\n\t\treturn err\n\t}\n\treturn nil\n}\n" + oneTargets,
			shapes: targeted,
			want: []string{"server.targets hands the step or its body to read, which holds " +
				"judgedRoutes[step.route.Method + \" \" + step.route.Pattern].bodyTargets, a key the walk cannot tie to its route"},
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
