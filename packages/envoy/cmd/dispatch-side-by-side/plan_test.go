package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const smallMix = `{
	"schema": 1, "families_version": 1,
	"source": {"view": "a view", "from": "a time", "to": "a later time", "filter": "a filter", "sha256": "a sum", "sample": {"windows": 1, "starts": ["a start"]}},
	"totals": {"request_lines": 9, "log_entries": 9, "log_entries_metric": "a log metric"},
	"hours": [1, 2],
	"routes": [
		{"method": "GET", "route": "/api/v1/issues/{key}/artifacts/{slug}", "family": "a family", "kind": "read", "basis": "exact", "requests_per_day": 90,
			"statuses": {"2xx": 80, "4xx": 10}, "not_modified_share": 0.25, "conditional": true,
			"caller_kinds": {"user": 30, "broker-token": 10},
			"keys": [{"hole": "key", "top": [{"key": "ACME-1", "weight": 0.5}, {"key": "ACME-2", "weight": 0.2}], "distinct": 9, "rest_weight": 0.3},
				{"hole": "slug", "top": [{"key": "spec", "weight": 1}], "distinct": 1, "rest_weight": 0}],
			"user_agents": [{"product": "a product", "version": "1", "requests": 3, "callers": 2}],
			"answer_bytes": {"p50": 4321987, "p95": 8765123},
			"peers": {"agents": [{"product": "a peer's product", "version": "2", "requests": 1, "callers": 1}], "caller_kinds": {"user": {"requests": 1}}, "credentials": {"broker-token": {"requests": 1}}, "room_schema": "9", "issuer": "an issuer"},
			"modeled": ["query"]},
		{"method": "GET", "route": "/api/v1/search", "statuses": {"2xx": 4}, "not_modified_share": 0, "caller_kinds": {"token": 4},
			"search_shapes": {"meaning-every": 3, "keyword": 1}, "modeled": ["query", "search_text"]},
		{"method": "GET", "route": "/api/internal/issues/{key}/map", "statuses": {"2xx": 7}, "not_modified_share": 0, "caller_kinds": {"user": 7}},
		{"method": "GET", "route": "/api/github/rest/", "statuses": {"4xx": 2}, "not_modified_share": 0, "caller_kinds": {"anonymous": 2}},
		{"method": "GET", "route": "/ws/live", "statuses": {"1xx": 5, "4xx": 1}, "not_modified_share": 0, "caller_kinds": {"user": 6}},
		{"method": "GET", "route": "/api/v1/retired", "statuses": {"2xx": 1}, "not_modified_share": 0, "caller_kinds": {"user": 1}, "forms": [{"form": "a form", "per_day": 1}]}
	],
	"sockets": [{"route": "/ws/live", "ended_per_day": 1}],
	"sessions": {"metric": "a metric"}
}`

func planCheckout(t *testing.T, paths ...string) string {
	t.Helper()
	root := t.TempDir()
	for document, prefix := range map[string]string{"v1": "/api/v1/", "v2": "/api/v2/", "internal": "/api/internal/"} {
		dir := filepath.Join(root, "packages", "contracts", "generated", "dispatch-api-"+document)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		held := map[string]map[string]any{}
		for _, path := range paths {
			if strings.HasPrefix(path, prefix) {
				held[path] = map[string]any{"get": map[string]any{}}
			}
		}
		text, err := json.Marshal(map[string]any{"openapi": "3.1.0", "paths": held})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "openapi.json"), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func makePlan(t *testing.T, mix, checkout string) (int, string, []byte) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "mix.json"), filepath.Join(dir, "plan.json")
	if err := os.WriteFile(in, []byte(mix), 0o600); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	exit := run(t.Context(), []string{"plan", "--mix", in, "--out", out, "--checkout", checkout}, &said, &said)
	plan, err := os.ReadFile(out)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return exit, said.String(), plan
}

func TestThePlanHoldsEachRoutesSharesAndNoneOfItsValues(t *testing.T) {
	t.Parallel()
	exit, said, text := makePlan(t, smallMix, planCheckout(t, "/api/v1/issues/{key}/artifacts/{slug}", "/api/v1/search", "/api/internal/issues/{key}/map"))
	if exit != 0 {
		t.Fatalf("the step exits %d: %s", exit, said)
	}
	var plan sidebyside.Plan
	if err := json.Unmarshal(text, &plan); err != nil {
		t.Fatal(err)
	}
	want := sidebyside.Plan{Form: sidebyside.PlanForm, Mix: sumOf([]byte(smallMix)), Mixed: 6, LeftOut: sidebyside.LeftOut{Routes: 1, Answers: 1, PathValues: 3, QueryForms: 1}, Routes: []sidebyside.PlanRoute{
		{Method: "GET", Pattern: "/api/v1/issues/{key}/artifacts/{slug}", Holes: []sidebyside.PlanHole{{Name: "key", Weights: []float64{0.5, 0.2}, Rest: 0.3}, {Name: "slug", Weights: []float64{1}}},
			Callers: map[string]float64{"user": 0.75, "broker-token": 0.25}, NotModified: 0.25, Statuses: map[string]int{"2xx": 80, "4xx": 10}},
		{Method: "GET", Pattern: "/api/v1/search", Callers: map[string]float64{"token": 1}, Searches: map[string]float64{"meaning-every": 0.75, "keyword": 0.25}, Statuses: map[string]int{"2xx": 4}},
		{Method: "GET", Pattern: "/api/internal/issues/{key}/map", Callers: map[string]float64{"user": 1}, Statuses: map[string]int{"2xx": 7}},
		{Method: "GET", Pattern: "/api/github/rest/", Callers: map[string]float64{"anonymous": 1}, Statuses: map[string]int{"4xx": 2}},
		{Method: "GET", Pattern: "/ws/live", Callers: map[string]float64{"user": 1}, Statuses: map[string]int{"1xx": 5, "4xx": 1}},
	}}
	if !reflect.DeepEqual(plan, want) {
		t.Errorf("the plan is %+v\nwant %+v", plan, want)
	}
	if !strings.Contains(said, want.Mix) || !strings.Contains(said, sumOf(text)) || !strings.Contains(said, "5 of the mix's 6 routes") {
		t.Errorf("the step says %q, want the sha256 of the mix and of the plan, and how many of its routes the plan holds", said)
	}
}

// What the plan leaves out it counts, and names no more of, since the text can be a production value.
func TestThePlanCountsEachThingItLeavesOut(t *testing.T) {
	t.Parallel()
	mix := strings.NewReplacer(`"hole": "slug"`, `"hole": "tenant"`, `"broker-token": 10}`, `"robot": 10}`, `"4xx": 10}`, `"9xx": 10}`,
		`"keyword": 1}`, `"by-smell": 1}`).Replace(smallMix)
	exit, said, text := makePlan(t, mix, planCheckout(t, "/api/v1/issues/{key}/artifacts/{slug}", "/api/v1/search", "/api/internal/issues/{key}/map"))
	if exit != 0 {
		t.Fatalf("the step exits %d: %s", exit, said)
	}
	var plan sidebyside.Plan
	if err := json.Unmarshal(text, &plan); err != nil {
		t.Fatal(err)
	}
	want := sidebyside.LeftOut{Routes: 1, Answers: 1, PathValues: 3, QueryForms: 1, Wildcards: 1, CallerKinds: 1, SearchShapes: 1, StatusClasses: 1}
	if plan.LeftOut != want {
		t.Errorf("the plan leaves out %+v, want %+v", plan.LeftOut, want)
	}
	for _, name := range []string{"tenant", "robot", "9xx", "by-smell", "retired", "4321987"} {
		if strings.Contains(string(text), name) || strings.Contains(said, name) {
			t.Errorf("the plan or the step names %q, which no declaration holds", name)
		}
	}
}

const planted = "MARKER-7486-planted"

func plantings(t *testing.T) map[string]string {
	t.Helper()
	decode := func() any {
		var mix any
		if err := json.Unmarshal([]byte(smallMix), &mix); err != nil {
			t.Fatal(err)
		}
		return mix
	}
	var texts int
	var plant func(value any, at string, visit func(at string) bool) any
	plant = func(value any, at string, visit func(at string) bool) any {
		switch held := value.(type) {
		case string:
			if visit(at) {
				return planted
			}
		case []any:
			for k := range held {
				held[k] = plant(held[k], at+"/*", visit)
			}
		case map[string]any:
			for name, inner := range held {
				named := at + "/" + name
				held[name] = plant(inner, named, visit)
				if visit("name of " + named) {
					held[planted] = held[name]
					delete(held, name)
				}
			}
		}
		return value
	}
	places := map[string]bool{}
	plant(decode(), "", func(at string) bool { places[at] = true; texts++; return false })
	mixes := map[string]string{}
	for place := range places {
		mix := plant(decode(), "", func(at string) bool { return at == place })
		encoded, err := json.Marshal(mix)
		if err != nil {
			t.Fatal(err)
		}
		mixes[place] = string(encoded)
	}
	everywhere, err := json.Marshal(plant(decode(), "", func(at string) bool { return !strings.HasPrefix(at, "name of ") }))
	if err != nil {
		t.Fatal(err)
	}
	mixes["every value"] = string(everywhere)
	return mixes
}

// A text of the mix can be a production value wherever it stands, so none reaches the plan or what the
// step says, whether it makes a plan or refuses the mix.
func TestNoTextOfTheMixReachesThePlanOrAnError(t *testing.T) {
	t.Parallel()
	checkout := planCheckout(t, "/api/v1/issues/{key}/artifacts/{slug}", "/api/v1/search", "/api/internal/issues/{key}/map")
	mixes := plantings(t)
	mixes["a number's place"] = strings.Replace(smallMix, `"weight": 0.5`, `"weight": "`+planted+`"`, 1)
	mixes["the schema's place"] = strings.Replace(smallMix, `"schema": 1`, `"schema": "`+planted+`"`, 1)
	mixes["past the end"] = smallMix + planted
	mixes["the whole file"] = planted
	made, refused := 0, 0
	for place, mix := range mixes {
		exit, said, plan := makePlan(t, mix, checkout)
		if exit == 0 {
			made++
		} else {
			refused++
		}
		if strings.Contains(said, planted) || strings.Contains(string(plan), planted) {
			t.Errorf("with the marker at %s the step exits %d, says %q and writes\n%s", place, exit, said, plan)
		}
	}
	if made < 20 || refused < 4 {
		t.Errorf("%d of the planted mixes made a plan and %d were refused, want most made and the malformed ones refused", made, refused)
	}
}

func TestThePlanStepRefusesAnotherSchema(t *testing.T) {
	t.Parallel()
	exit, said, plan := makePlan(t, strings.Replace(smallMix, `"schema": 1`, `"schema": 2`, 1), planCheckout(t))
	if exit != 2 || len(plan) != 0 || !strings.Contains(said, "schema 1") {
		t.Errorf("a mix of schema 2 exits %d, says %q and writes %d bytes, want 2, the schema it reads and no plan", exit, said, len(plan))
	}
}
