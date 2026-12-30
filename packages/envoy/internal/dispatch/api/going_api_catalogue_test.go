package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	goingIssuePatch   = "PATCH /api/v2/issues/{key}"
	goingAskState     = "PUT /api/v2/asks/{id}/state"
	goingCatalogueFor = "build the catalogue of the served /api/v2 table"
)

func servedV2Routes() []apiRoute {
	return servedAt(apiV2, (&server{}).routes())
}

func TestTheGoingCatalogueIsTheServedRouteTable(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := buildGoingAPI(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	if len(catalogue.Operations()) == 0 {
		t.Fatal("the catalogue enumerated nothing: no operation was read from the served table")
	}
	operation, held := catalogue.Named(goingIssuePatch)
	if !held {
		t.Fatalf("the catalogue holds no %s, and the table serves it", goingIssuePatch)
	}
	switch {
	case operation.Description == "":
		t.Errorf("%s carries no description", goingIssuePatch)
	case len(operation.Body) == 0:
		t.Errorf("%s carries no body schema", goingIssuePatch)
	case operation.Group != "issues":
		t.Errorf("%s is grouped under %q, want issues", goingIssuePatch, operation.Group)
	case !operation.Writes():
		t.Errorf("%s is read as a read", goingIssuePatch)
	}
	var body map[string]any
	if err := json.Unmarshal(operation.Body, &body); err != nil {
		t.Fatalf("the body schema of %s is no JSON schema: %v", goingIssuePatch, err)
	}
	if len(body) == 0 {
		t.Errorf("the body schema of %s is empty", goingIssuePatch)
	}
	without := slices.DeleteFunc(slices.Clone(served), func(route apiRoute) bool {
		return route.Method+" "+route.Pattern == goingIssuePatch
	})
	if len(without) == len(served) {
		t.Fatalf("the control removed no route named %s", goingIssuePatch)
	}
	shorter, err := buildGoingAPI(without)
	if err != nil {
		t.Fatalf("%s without one route: %v", goingCatalogueFor, err)
	}
	if _, stale := shorter.Named(goingIssuePatch); stale {
		t.Fatalf("the catalogue still holds %s after the table stopped serving it, so it is not read from the table", goingIssuePatch)
	}
}

func TestTheGoingCatalogueHoldsOneOperationForEachArm(t *testing.T) {
	t.Parallel()
	catalogue, err := buildGoingAPI(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, state := range []string{"answered", "resolved", "retracted", "declined"} {
		name := goingAskState + " state=" + state
		operation, held := catalogue.Named(name)
		if !held {
			if slices.ContainsFunc(catalogue.LeftOut(), func(left goingapi.LeftOut) bool { return left.Name == name }) {
				continue
			}
			t.Errorf("the catalogue holds neither the operation %s nor a reason for leaving it out", name)
			continue
		}
		if operation.Picks["state"] != state {
			t.Errorf("%s picks state %v, want %q", name, operation.Picks["state"], state)
		}
		if len(operation.Body) == 0 {
			t.Errorf("%s carries no body schema of its own", name)
		}
	}
	if _, whole := catalogue.Named(goingAskState); whole {
		t.Errorf("the catalogue offers %s whole as well as by its arms", goingAskState)
	}
}

func TestTheGoingCatalogueLeavesOutWhatAPersonsSignInCannotCall(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := buildGoingAPI(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	var daemon apiRoute
	for _, route := range served {
		if !callerKindFactsOf(route.Caller.Kind).personsOwnSignIn && route.Method != http.MethodGet {
			daemon = route
			break
		}
	}
	if daemon.Pattern == "" {
		t.Skip("the served table holds no write a person's own sign-in cannot call")
	}
	name := daemon.Method + " " + daemon.Pattern
	if _, offered := catalogue.Named(name); offered {
		t.Fatalf("the catalogue offers %s, which only %s may call", name, callerKindName(daemon.Caller.Kind))
	}
	left := slices.IndexFunc(catalogue.LeftOut(), func(out goingapi.LeftOut) bool { return out.Name == name })
	if left < 0 {
		t.Fatalf("the catalogue neither offers %s nor says why it leaves it out", name)
	}
	if reason := catalogue.LeftOut()[left].Reason; !strings.Contains(reason, callerKindName(daemon.Caller.Kind)) {
		t.Errorf("%s is left out as %q, which does not name its caller rule", name, reason)
	}
	asPerson := slices.Clone(served)
	for at, route := range asPerson {
		if route.Method+" "+route.Pattern == name {
			asPerson[at].Caller = callerRule{Kind: callerPerson}
		}
	}
	opened, err := buildGoingAPI(asPerson)
	if err != nil {
		t.Fatalf("%s with that route opened to a person: %v", goingCatalogueFor, err)
	}
	if _, offered := opened.Named(name); !offered {
		if slices.ContainsFunc(opened.LeftOut(), func(out goingapi.LeftOut) bool {
			return strings.HasPrefix(out.Name, name) && out.Reason != ""
		}) {
			return
		}
		t.Fatalf("the control opened %s to a person and the catalogue still leaves it out, so the caller rule is not what it reads", name)
	}
}

func TestTheGoingCatalogueSaysWhichOperationsReplayUnderAKey(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := buildGoingAPI(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	answered, held := catalogue.Named(goingAskState + " state=answered")
	if !held || !answered.Keyed {
		t.Errorf("the answer of an ask is offered %t and keyed %t, want a keyed operation", held, answered.Keyed)
	}
	patch, held := catalogue.Named(goingIssuePatch)
	if !held || patch.Keyed {
		t.Errorf("%s, whose keying is chosen per request, is offered %t and keyed %t, want an unkeyed operation", goingIssuePatch, held, patch.Keyed)
	}
	checked := 0
	for _, route := range served {
		operation, offered := catalogue.Named(route.Method + " " + route.Pattern)
		if !offered || route.Method == http.MethodGet || !route.NoRequestKey {
			continue
		}
		checked++
		if operation.Keyed {
			t.Errorf("%s keeps no request key and is offered as keyed", operation.Name)
		}
	}
	if checked == 0 {
		t.Log("UNKNOWN: the served table offers no write that keeps no request key, so that case was not read")
	}
}

func TestTheGoingCatalogueChecksABodyAgainstTheSchemaItsRouteNames(t *testing.T) {
	t.Parallel()
	catalogue, err := buildGoingAPI(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, tc := range []struct{ call, refused string }{
		{`{"method":"POST","path":"/api/v2/issues/FERRY-1/comments","body":{"body":"The ferry is late."}}`, ""},
		{`{"method":"POST","path":"/api/v2/issues/FERRY-1/comments","body":{"words":"The ferry is late."}}`, "body.words is no member this route takes"},
	} {
		call, err := goingapi.ParseCall(json.RawMessage(tc.call))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = catalogue.Resolve(call)
		switch {
		case tc.refused == "" && err != nil:
			names := slices.Collect(maps.Keys(catalogue.Definitions()))
			slices.Sort(names)
			t.Errorf("%s was refused: %v; the catalogue holds %d schemas, first %q", tc.call, err, len(names), names[:min(len(names), 5)])
		case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
			t.Errorf("%s was answered %v, want a refusal naming %q", tc.call, err, tc.refused)
		}
	}
}
