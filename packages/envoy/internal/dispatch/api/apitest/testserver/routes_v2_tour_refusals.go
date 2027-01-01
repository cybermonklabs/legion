//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type TourRefusal struct {
	Name             string
	Change           func(t *testing.T, tour *RouteTour, request TourRequest) TourRequest
	Code             apicode.Code
	ExplicitResponse bool
}

func (tour *RouteTour) WalkRefusals(t *testing.T, table string, refusals map[string][]TourRefusal, first map[string]TourStep,
	routeOf func(*testing.T, TourStep) core.ApiRouteForTest, hold func(t *testing.T, tour *RouteTour, route core.ApiRouteForTest, request TourRequest, refusal TourRefusal)) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(refusals)) {
		step, stepped := first[name]
		if !stepped {
			t.Errorf("%s names %s, which no step calls", table, name)
			continue
		}
		for _, refusal := range refusals[name] {
			t.Run(name+": "+refusal.Name, func(t *testing.T) {
				route := routeOf(t, step)
				tour, setup := step.SetupMethod(t, tour)
				hold(t, tour, route, refusal.Change(t, tour, setup), refusal)
			})
		}
	}
}

func (contract *TourContract) HoldRefusal(t *testing.T, route core.ApiRouteForTest, tour *RouteTour, request TourRequest, want apicode.Code) {
	t.Helper()
	contract.HoldRefusalAnswer(t, route, tour.Send(t, route, request, ""), want)
}

func (contract *TourContract) HoldRefusalAnswer(t *testing.T, route core.ApiRouteForTest, response *httptest.ResponseRecorder, want apicode.Code) {
	t.Helper()
	refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
	if refusal.Code != want.Name() || response.Code != want.Status() {
		t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
	}
	if want == apicode.ActorSessionMismatch &&
		(!strings.Contains(refusal.Error, "/api/v1/whoami") || strings.Contains(refusal.Error, apitest.BrokerTestSession)) {
		t.Fatalf("refusal = %q, want a pointer to whoami without naming %s", refusal.Error, apitest.BrokerTestSession)
	}
	status := strconv.Itoa(response.Code)
	listed, _ := apitest.OpenAPIAt(contract.At(route.Pattern).Document, "paths", route.Pattern, strings.ToLower(route.Method))["x-refusal-codes"].(map[string]any)
	if at, held := listed[refusal.Code]; !held || fmt.Sprint(at) != status {
		t.Errorf("%s %s answered %s %s, and its x-refusal-codes lists it at %v (absent: %v)",
			route.Method, route.Pattern, status, refusal.Code, at, !held)
	}
	contract.HoldStatusOrDefault(t, route, response)
}

func (contract *TourContract) HoldStatusOrDefault(t *testing.T, route core.ApiRouteForTest, response *httptest.ResponseRecorder) {
	t.Helper()
	contract = contract.At(route.Pattern)
	method, status := strings.ToLower(route.Method), strconv.Itoa(response.Code)
	operation := apitest.OpenAPIAt(contract.Document, "paths", route.Pattern, method)
	if apitest.OpenAPIAt(operation, "responses", status) != nil {
		contract.Hold(t, route, response)
		return
	}
	mediaType := core.ApiRouteRefusalFormForTest(route).ContentType()
	if apitest.OpenAPIAt(operation, "responses", "default", "content", mediaType) == nil {
		t.Fatalf("%s %s answered %s %s, and declares neither a response at %s nor a default %s one",
			route.Method, route.Pattern, status, response.Body, status, mediaType)
	}
	schema, err := contract.CompileAt("paths", route.Pattern, method, "responses", "default", "content", mediaType, "schema")
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(response.Body.Bytes()))
	if err != nil {
		t.Fatalf("answered %s %s, which is no JSON: %v", status, response.Body.String(), err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the answer %s %s of %s %s holds to no default response the document declares:\n%v",
			status, response.Body, route.Method, route.Pattern, err)
	}
}

func MadePrivateUntilHeld(t *testing.T, tour *RouteTour, key string) {
	t.Helper()
	var owner *string
	var visibility string
	if err := tour.Database.Pool.QueryRow(context.Background(), `select owner, visibility from projects where key = $1`, key).Scan(&owner, &visibility); err != nil {
		t.Fatalf("read the access of the tour's project %s: %v", key, err)
	}
	apitest.SeedExec(t, tour.Database, "the tour's project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = $1
	`, key)
	testcleanup.Add(t, func() {
		apitest.SeedExec(t, tour.Database, "the tour's project given back its access", `
			update projects set owner = $2, visibility = $3 where key = $1
		`, key, owner, visibility)
	})
}
