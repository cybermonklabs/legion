package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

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
	requireJudgedBodyAsserts(t, rig, routes)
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
	caller, err := checkCaller(rig.served, request)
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
		t.Errorf("%s: the judge panicked on a zero body: %v", what, recovered)
	}()
	_, _ = declared.judge(rig.served, held, tx, caller, step)
}
