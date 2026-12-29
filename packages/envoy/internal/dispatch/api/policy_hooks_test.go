//go:build testhooks

package api

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestARowsPolicyKeepsEachGate holds, for every row and every route file's declaration, each field
// of each apiRoute the table mounts for it, before applyApprovePolicy stamps the approve-only
// admission and applyDelegationPolicy the delegation grant, to the field routeFromPolicy builds
// from the route's Policy: a gate fact the Policy does not carry would be lost to every route built
// from one. It holds each fact a route file's declaration states to the field the table mounts too,
// so v1Route cannot leave one out. Each field of apiRoute is either compared or excluded by name, so
// a field added later fails here until it is one or the other.
func TestARowsPolicyKeepsEachGate(t *testing.T) {
	t.Parallel()
	compared := map[string]bool{
		"Method": true, "Pattern": true, "Caller": true, "VariesOnAsks": true, "Versions": true,
		"OfINFRA979": true, "Resource": true, "Kind": true, "Key": true, "TimeFields": true,
		"Position": true, "CrossProject": true, "Query": true, "Body": true, "Refusals": true,
		"List": true, "AdminsReach": true, "AccessAccountsReach": true, "PrivacyStoresReach": true, "Authorities": true, "CreatesCredential": true,
		"CreatesCredentialStates": true, "Scope": true, "ProjectOf": true, "SessionPath": true,
		"IDs": true, "Read": true, "CallerIntrospection": true, "CLI": true, "NoCommand": true,
		"DataChecks": true, "BodyLimit": true, "RefusesClosedOwner": true, "NoRequestKey": true, "NoSession": true,
		"Resumes": true, "AnswerHoldsSecret": true, "DocumentOwner": true, "StatusChangeForm": true,
		"AnswersLatency": true, "RefusesCut": true, "AbsentFields": true, "Freshness": true, "Sight": true,
		"Deadline": true, "Version": true, "ResultsScope": true,
		"DelegationRead": true, "Judge": true, "PublisherReads": true, "DeploysScope": true,
		"TargetsPathIssue": true, "OwnProjectOnly": true, "CacheControl": true,
	}
	excluded := map[string]string{
		"Description":            "the declaration's prose",
		"Handler":                "the declaration's own, bound to the server",
		"Shape":                  "the declaration's answer types, of which the success answer's type is compared below",
		"Replay":                 "a keyed hook bound to the server",
		"Reread":                 "a keyed hook that takes the server",
		"RefuseKey":              "a keyed hook that takes the server",
		"KeyedFor":               "a keyed hook of the row",
		"Successor":              "where the route moves, which the mount decides",
		"ApproveOnly":            "stamped by applyApprovePolicy",
		"ApproveStates":          "stamped by applyApprovePolicy",
		"ApproveApprovalAsks":    "stamped by applyApprovePolicy",
		"Delegation":             "stamped by applyDelegationPolicy",
		"DelegationState":        "stamped by applyDelegationPolicy",
		"storesNothing":          "computed by routes() across rows, and held below for each /api/v2 row",
		"columns":                "which kind of declaration mounted the route, and held below for each /api/v2 row",
		"ref":                    "the declaration's reference",
		"replaces":               "the reference of the row whose route a module's operation serves, which no row has",
		"handlerKey":             "the declaration's handler key, which binds its handler",
		"hooks":                  "the lookups of a module operation's binding, which no row has",
		"DecisionBlockExempt":    "the reason the route leaves an ask block unrefused, which no layer reads",
		"GoingExempt":            "why the going catalogue leaves the route's write out, which the going test reads and no layer reads",
		"ProjectScopedCallers":   "that every caller holds a project-scoped credential, which the route tour reads and no layer reads",
		"WritesContent":          "that the route writes a document's content, which the document emitter reads for the request body's delete count and no layer reads",
		"AuthorizeRequestKey":    "a keyed hook bound to the server",
		"AuthorizeStoredSuccess": "a keyed hook bound to the server",
	}
	var undecided []string
	for _, field := range routeFieldsOf(reflect.TypeFor[apiRoute]()) {
		if _, skipped := excluded[field]; !compared[field] && !skipped {
			undecided = append(undecided, field)
		}
	}
	if len(undecided) > 0 {
		t.Fatalf("apiRoute fields neither compared nor excluded by name: %s", strings.Join(undecided, ", "))
	}

	served := &server{deps: Deps{TestHooksEnabled: true}}
	walked := 0
	hold := func(mounted apiRoute, policy Policy, query any, body requestBody, response any) {
		walked++
		built := routeFromPolicy(routing.OperationFacts{
			Huma:    huma.Operation{Method: mounted.Method, Path: mounted.Pattern},
			Policy:  policy,
			Query:   query,
			Body:    body,
			Answers: routing.AnswerSet{Response: response},
		})
		name := mounted.Method + " " + mounted.Pattern
		want, got := reflect.ValueOf(mounted), reflect.ValueOf(built)
		for field := range compared {
			if wanted, fromPolicy := want.FieldByName(field).Interface(), got.FieldByName(field).Interface(); !reflect.DeepEqual(wanted, fromPolicy) {
				t.Errorf("%s: its Policy builds %s %#v, and the table mounts %#v", name, field, fromPolicy, wanted)
			}
		}
		if reflect.TypeOf(built.Shape.Response) != reflect.TypeOf(response) {
			t.Errorf("%s: its Policy builds a success answer of %T, and the table answers %T", name, built.Shape.Response, response)
		}
	}
	renamed := map[string]string{"WriteClass": "Scope", "ID": "IDs"}
	mountsAsStated := func(mounted apiRoute, declaration routeDecl) {
		stated, got := reflect.ValueOf(declaration), reflect.ValueOf(mounted)
		for field := range reflect.TypeFor[routeDecl]().Fields() {
			name, value := cmp.Or(renamed[field.Name], field.Name), stated.FieldByIndex(field.Index)
			if name == "Pattern" || !compared[name] || value.IsZero() {
				continue
			}
			if states, mounts := value.Interface(), got.FieldByName(name).Interface(); !reflect.DeepEqual(states, mounts) {
				t.Errorf("%s %s: its declaration states %s %#v, and the table mounts %#v", mounted.Method, mounted.Pattern, field.Name, states, mounts)
			}
		}
		if mounts := slices.Contains(mounted.Refusals, refPrefixAmbiguousRefusal); mounts != declaration.ResolvesQueryIDPrefix {
			t.Errorf("%s %s: its declaration states ResolvesQueryIDPrefix %t, and the table mounts its refusal: %t",
				mounted.Method, mounted.Pattern, declaration.ResolvesQueryIDPrefix, mounts)
		}
	}
	for _, declaration := range packageRegistries().declarations() {
		mounted := []apiRoute{v1Route(served, declaration)}
		if declaration.TestHook {
			mounted = testHookRoutes(served, declaration)
		}
		for _, route := range mounted {
			mountsAsStated(route, declaration)
			hold(route, route.policy(), nil, requestBody{}, declaration.Shape.Response)
		}
	}
	for _, row := range served.routeRows() {
		for _, route := range mountRow(row) {
			hold(route, row.policy(), row.Query, row.Body, row.Shape.Response)
			if route.Version != apiV2 {
				continue
			}
			// A module operation replaces a row: it is mounted as a row is (columns), and reports no
			// write recipients where the row is a computation, as routes() marks the row.
			built := routeFromPolicy(routing.OperationFacts{Huma: huma.Operation{Method: route.Method, Path: route.Pattern}, Policy: row.policy()})
			if !built.columns || built.storesNothing != (row.Kind == kindComputation) {
				t.Errorf("%s %s: its Policy builds columns %t and storesNothing %t, want true and %t",
					route.Method, route.Pattern, built.columns, built.storesNothing, row.Kind == kindComputation)
			}
		}
	}
	if walked == 0 {
		t.Fatal("the walk held no route")
	}
}

func routeFieldsOf(route reflect.Type) []string {
	var fields []string
	for field := range route.Fields() {
		if field.Anonymous {
			fields = append(fields, routeFieldsOf(field.Type)...)
			continue
		}
		fields = append(fields, field.Name)
	}
	return fields
}
