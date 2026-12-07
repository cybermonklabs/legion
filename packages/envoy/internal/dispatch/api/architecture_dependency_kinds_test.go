package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// dependencyKindNotes is the note set of a source whose one note holds an edge of each kind: api
// builds against store, and at run time reads what events publishes.
func dependencyKindNotes() map[string]string {
	return map[string]string{
		"api.md":    "---\ntitle: HTTP API\ndepends_on: {store: build, events: runtime}\n---\nThe API.\n",
		"events.md": "---\ntitle: Events\n---\nThe event stream.\n",
		"store.md":  "---\ntitle: Store\n---\nThe store.\n",
	}
}

// dependencyKindEdges is each edge of dependencyKindNotes, named by componentEdgeName, with its
// kind.
var dependencyKindEdges = map[string]string{
	componentEdgeName("api", "events"): "runtime",
	componentEdgeName("api", "store"):  "build",
}

// TestEveryReaderOfADependencyReturnsItsKind is the inventory of the readers that return a
// component's depends_on edge: one row for each, on a project whose one source holds a build edge
// and a runtime edge, imported as the server imports every source, from the GitHub fake by a sync.
// Each row reads the edges as its reader answers them, by SQL or from the JSON of the HTTP answer
// decoded into maps, and fails when an edge is missing, or when its kind is missing or wrong:
//
//   - the depends_on arm of the view graph_edges, its column dependency_kind;
//   - GET /api/v1/projects/{key}/architecture and GET /api/v2/projects/{key}/architecture, each
//     component's dependencies, [{"id", "kind"}];
//   - GET /api/v1/references and GET /api/v2/references with kind=depends_on, from the source and
//     to each target, each edge's dependency_kind.
//
// Two readers count depends_on edges and return no edge, so they have no row:
// refs/backlink_counts.go (a node's backlink counts) and graphcensus/sizing_kinds.go (the sizes of
// the graph census). A new reader of component_depends that returns an edge gets a row here.
func TestEveryReaderOfADependencyReturnsItsKind(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaArch, files: dependencyKindNotes()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	// A refused sync fails the test, and every row still runs, so one run shows each reader's answer.
	if synced := syncSource(t, handler, "CORE", "legion/arch"); synced.LastError != nil {
		t.Errorf("the sync refused the notes: %s", *synced.LastError)
	}

	for _, row := range []struct {
		name string
		read func(t *testing.T) map[string]string
	}{
		{"the depends_on arm of graph_edges", func(t *testing.T) map[string]string {
			rows, err := database.Pool.Query(context.Background(), `
				select from_id, to_id, dependency_kind from graph_edges
				where from_kind = 'component' and kind = 'depends_on'
			`)
			if err != nil {
				t.Fatalf("read graph_edges: %v", err)
			}
			defer rows.Close()
			edges := map[string]string{}
			for rows.Next() {
				var from, to string
				var kind *string
				if err := rows.Scan(&from, &to, &kind); err != nil {
					t.Fatalf("scan graph_edges: %v", err)
				}
				edges[componentEdgeName(strings.TrimPrefix(from, "CORE/"), strings.TrimPrefix(to, "CORE/"))] = optionalKind(kind)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read graph_edges: %v", err)
			}
			return edges
		}},
		{"GET /api/v1/projects/{key}/architecture", treeDependencyKinds(handler, "/api/v1/projects/CORE/architecture")},
		{"GET /api/v2/projects/{key}/architecture", treeDependencyKinds(handler, "/api/v2/projects/CORE/architecture")},
		{"GET /api/v1/references from the source", referenceDependencyKinds(handler, "/api/v1/references", "edges", "from", "api")},
		{"GET /api/v1/references to each target", referenceDependencyKinds(handler, "/api/v1/references", "edges", "to", "events", "store")},
		{"GET /api/v2/references from the source", referenceDependencyKinds(handler, "/api/v2/references", "items", "from", "api")},
		{"GET /api/v2/references to each target", referenceDependencyKinds(handler, "/api/v2/references", "items", "to", "events", "store")},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := describeDependencyEdges(row.read(t)); got != describeDependencyEdges(dependencyKindEdges) {
				t.Errorf("edges %s, want %s", got, describeDependencyEdges(dependencyKindEdges))
			}
		})
	}
}

// treeDependencyKinds reads the architecture tree at path and answers each component's
// dependencies with their kinds.
func treeDependencyKinds(handler http.Handler, path string) func(t *testing.T) map[string]string {
	return func(t *testing.T) map[string]string {
		edges := map[string]string{}
		for _, component := range treeComponents(t, getJSONObject(t, handler, path)) {
			from, _ := component["id"].(string)
			dependencies, ok := component["dependencies"].([]any)
			if !ok {
				t.Errorf("GET %s: component %q answers no list dependencies beside depends_on %v", path, from, component["depends_on"])
				continue
			}
			for _, entry := range dependencies {
				dependency, _ := entry.(map[string]any)
				to, _ := dependency["id"].(string)
				kind, _ := dependency["kind"].(string)
				edges[componentEdgeName(from, to)] = kind
			}
		}
		return edges
	}
}

// referenceDependencyKinds reads, for each component id of project CORE, the depends_on edges at
// path (GET /api/v1/references or GET /api/v2/references) that go from it or come to it, as
// direction ("from" or "to") says, from the answer's list of edges, and answers each edge with its
// dependency_kind.
func referenceDependencyKinds(handler http.Handler, path, list, direction string, ids ...string) func(t *testing.T) map[string]string {
	return func(t *testing.T) map[string]string {
		edges := map[string]string{}
		for _, id := range ids {
			target := referencesTarget(path, direction, id, url.Values{"kind": {"depends_on"}})
			answer := getJSONObject(t, handler, target)
			items, ok := answer[list].([]any)
			if !ok {
				t.Fatalf("GET %s answers no list %s: %v", target, list, answer[list])
			}
			for _, item := range items {
				edge, _ := item.(map[string]any)
				node, _ := edge["node"].(map[string]any)
				other, _ := node["id"].(string)
				other = strings.TrimPrefix(other, "CORE/")
				kind, _ := edge["dependency_kind"].(string)
				if direction == "from" {
					edges[componentEdgeName(id, other)] = kind
				} else {
					edges[componentEdgeName(other, id)] = kind
				}
			}
		}
		return edges
	}
}

// getJSONObject answers the JSON object GET target answers alice (getRaw), and fails the test on
// any status but 200.
func getJSONObject(t *testing.T, handler http.Handler, target string) map[string]any {
	t.Helper()
	body := getRaw(t, handler, target)
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("decode response body %q: %v", body, err)
	}
	return object
}

// componentEdgeName names the edge from one component id to another.
func componentEdgeName(from, to string) string {
	return from + " -> " + to
}

// optionalKind is a kind the database answers, "" for null.
func optionalKind(kind *string) string {
	if kind == nil {
		return ""
	}
	return *kind
}

// describeDependencyEdges is edges, each with its kind quoted, in name order: a kind that is
// missing reads "".
func describeDependencyEdges(edges map[string]string) string {
	names := slices.Sorted(maps.Keys(edges))
	described := make([]string, len(names))
	for index, name := range names {
		described[index] = fmt.Sprintf("%s %q", name, edges[name])
	}
	return "[" + strings.Join(described, ", ") + "]"
}

// newDependencyKindServer is a server whose project CORE has one architecture source,
// legion/arch, holding files at shaArch, synced once: the sync must take the notes.
func newDependencyKindServer(t *testing.T, files map[string]string) (http.Handler, *store.Store, *fakeGitHubApp) {
	t.Helper()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaArch, files: files}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	if synced := syncSource(t, handler, "CORE", "legion/arch"); synced.LastError != nil {
		t.Fatalf("the sync refused the notes: %s", *synced.LastError)
	}
	return handler, database, fake
}

// TestTheArchitectureTreeAnswersEachDependencyWithItsKind holds the architecture tree, on /api/v1
// and on /api/v2, to each component's edges: depends_on stays the list of target ids, sorted, that
// a client of main reads, and dependencies answers each edge as {"id", "kind"} in id order, with
// kind null for a row that holds none, as a build from before the kinds wrote every row.
func TestTheArchitectureTreeAnswersEachDependencyWithItsKind(t *testing.T) {
	t.Parallel()
	handler, database, _ := newDependencyKindServer(t, dependencyKindNotes())
	// store -> events as a build from before the kinds writes an edge: three columns, no kind.
	if _, err := database.Pool.Exec(context.Background(),
		`insert into component_depends (project_key, from_id, to_id) values ('CORE', 'store', 'events')`); err != nil {
		t.Fatalf("store an edge with no kind: %v", err)
	}
	want := map[string]string{
		"api":    `depends_on ["events","store"], dependencies [{"id":"events","kind":"runtime"},{"id":"store","kind":"build"}]`,
		"events": `depends_on [], dependencies []`,
		"store":  `depends_on ["events"], dependencies [{"id":"events","kind":null}]`,
	}
	for _, path := range []string{"/api/v1/projects/CORE/architecture", "/api/v2/projects/CORE/architecture"} {
		t.Run(path, func(t *testing.T) {
			got := treeDependencies(t, getJSONObject(t, handler, path))
			for _, id := range slices.Sorted(maps.Keys(want)) {
				if got[id] != want[id] {
					t.Errorf("GET %s: component %s answers %s, want %s", path, id, got[id], want[id])
				}
			}
			if len(got) != len(want) {
				t.Errorf("GET %s answers the components %v, want %v", path, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
			}
		})
	}
}

// treeComponents is the list components of an architecture tree's answer, each a JSON object.
func treeComponents(t *testing.T, tree map[string]any) []map[string]any {
	t.Helper()
	list, ok := tree["components"].([]any)
	if !ok {
		t.Fatalf("the tree answers no list components: %v", tree["components"])
	}
	components := make([]map[string]any, len(list))
	for index, item := range list {
		components[index], _ = item.(map[string]any)
	}
	return components
}

// treeDependencies answers, for each component of an architecture tree's answer, by id, its
// depends_on and its dependencies as the answer wrote them: "depends_on <JSON>, dependencies
// <JSON>", where a member the component does not hold reads null.
func treeDependencies(t *testing.T, tree map[string]any) map[string]string {
	t.Helper()
	dependencies := map[string]string{}
	for _, component := range treeComponents(t, tree) {
		id, _ := component["id"].(string)
		dependencies[id] = "depends_on " + asJSON(t, component["depends_on"]) + ", dependencies " + asJSON(t, component["dependencies"])
	}
	return dependencies
}

// referencesReads are the two versions of the references read, each with the list its answer
// holds the edges in.
var referencesReads = []struct{ path, list string }{
	{"/api/v1/references", "edges"},
	{"/api/v2/references", "items"},
}

// referencesTarget is the read at path of the edges of component id of project CORE, from it or to
// it as direction ("from" or "to") says, with query's parameters besides.
func referencesTarget(path, direction, id string, query url.Values) string {
	values := url.Values{direction: {"dispatch://CORE/component/" + id}}
	maps.Copy(values, query)
	return path + "?" + values.Encode()
}

// referenceEdgeLines answers each edge of the list of a references answer (edges on /api/v1,
// items on /api/v2) as "<kind> <direction> <the other end's id> <dependency_kind>", with "-" for an
// edge that holds no dependency_kind, sorted.
func referenceEdgeLines(t *testing.T, answer map[string]any, list string) []string {
	t.Helper()
	items, ok := answer[list].([]any)
	if !ok {
		t.Fatalf("the answer holds no list %s: %v", list, answer[list])
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		edge, _ := item.(map[string]any)
		node, _ := edge["node"].(map[string]any)
		kind := "-"
		if value, held := edge["dependency_kind"]; held {
			kind = fmt.Sprint(value)
		}
		lines = append(lines, fmt.Sprintf("%v %v %v %s", edge["kind"], edge["direction"], node["id"], kind))
	}
	slices.Sort(lines)
	return lines
}

// TestTheReferencesReadAnswersADependsOnEdgeWithItsKind holds GET /api/v1/references and GET
// /api/v2/references with kind=depends_on to every edge of the notes, out of each component that
// holds edges and into each target, each edge with its kind as its note writes it.
func TestTheReferencesReadAnswersADependsOnEdgeWithItsKind(t *testing.T) {
	t.Parallel()
	handler, _, _ := newDependencyKindServer(t, map[string]string{
		"api.md":    "---\ntitle: HTTP API\ndepends_on: {store: build, events: runtime}\n---\nThe API.\n",
		"worker.md": "---\ntitle: Worker\ndepends_on: {events: runtime, store: build}\n---\nThe worker.\n",
		"events.md": "---\ntitle: Events\n---\nThe event stream.\n",
		"store.md":  "---\ntitle: Store\n---\nThe store.\n",
	})
	for _, read := range referencesReads {
		for _, row := range []struct {
			direction, id string
			want          []string
		}{
			{"from", "api", []string{"depends_on out CORE/events runtime", "depends_on out CORE/store build"}},
			{"from", "worker", []string{"depends_on out CORE/events runtime", "depends_on out CORE/store build"}},
			{"to", "events", []string{"depends_on in CORE/api runtime", "depends_on in CORE/worker runtime"}},
			{"to", "store", []string{"depends_on in CORE/api build", "depends_on in CORE/worker build"}},
		} {
			target := referencesTarget(read.path, row.direction, row.id, url.Values{"kind": {"depends_on"}})
			t.Run(target, func(t *testing.T) {
				if got := referenceEdgeLines(t, getJSONObject(t, handler, target), read.list); !slices.Equal(got, row.want) {
					t.Errorf("GET %s answers the edges %q, want %q", target, got, row.want)
				}
			})
		}
	}
}

// TestTheReferencesReadKeepsOneDependencyKind holds dependency_kind on GET /api/v1/references and
// GET /api/v2/references: build or runtime keeps the depends_on edges of that kind alone, out and
// in, and drops every edge of another relation, as the affects edge of an issue that names the
// component; on /api/v2 the page and its total count the kept edges alone, so a page of one still
// totals every kept edge. A value that is not exactly build or runtime is refused, one with spaces
// around it and the empty value among them, 400 INVALID_QUERY naming the parameter and the value,
// and so is the key given twice, naming the parameter and how many times it is given.
func TestTheReferencesReadKeepsOneDependencyKind(t *testing.T) {
	t.Parallel()
	handler, _, _ := newDependencyKindServer(t, map[string]string{
		"api.md":      "---\ntitle: HTTP API\ndepends_on: {delivery: runtime, events: runtime, store: build}\n---\nThe API.\n",
		"delivery.md": "---\ntitle: Delivery\ndepends_on: {events: runtime, store: build}\n---\nThe delivery.\n",
		"events.md":   "---\ntitle: Events\n---\nThe event stream.\n",
		"store.md":    "---\ntitle: Store\n---\nThe store.\n",
	})
	issue := createComponentIssue(t, handler, "Events work", nil, map[string]any{"mode": "explicit", "ids": []string{"events"}})
	for _, read := range referencesReads {
		for _, row := range []struct {
			direction, id string
			query         url.Values
			want          []string
		}{
			// The read with no dependency_kind lists the issue's affects edge, which every row
			// below that names a kind drops.
			{"to", "events", url.Values{}, []string{"affects in " + issue.Key + " -", "depends_on in CORE/api runtime", "depends_on in CORE/delivery runtime"}},
			{"to", "events", url.Values{"dependency_kind": {"runtime"}}, []string{"depends_on in CORE/api runtime", "depends_on in CORE/delivery runtime"}},
			{"from", "api", url.Values{"dependency_kind": {"runtime"}}, []string{"depends_on out CORE/delivery runtime", "depends_on out CORE/events runtime"}},
			{"from", "api", url.Values{"kind": {"depends_on"}, "dependency_kind": {"build"}}, []string{"depends_on out CORE/store build"}},
			{"to", "store", url.Values{"dependency_kind": {"build"}}, []string{"depends_on in CORE/api build", "depends_on in CORE/delivery build"}},
		} {
			target := referencesTarget(read.path, row.direction, row.id, row.query)
			t.Run(target, func(t *testing.T) {
				answer := getJSONObject(t, handler, target)
				if got := referenceEdgeLines(t, answer, read.list); !slices.Equal(got, row.want) {
					t.Errorf("GET %s answers the edges %q, want %q", target, got, row.want)
				}
				if read.list != "items" {
					return
				}
				if total, _ := answer["total"].(float64); int(total) != len(row.want) {
					t.Errorf("GET %s totals %v edges, want %d", target, answer["total"], len(row.want))
				}
				page := url.Values{"limit": {"1"}}
				maps.Copy(page, row.query)
				paged := referencesTarget(read.path, row.direction, row.id, page)
				answer = getJSONObject(t, handler, paged)
				lines := referenceEdgeLines(t, answer, read.list)
				if total, _ := answer["total"].(float64); int(total) != len(row.want) || len(lines) != 1 || !slices.Contains(row.want, lines[0]) {
					t.Errorf("GET %s answers the page %q of %v edges, want one of %q and a total of %d", paged, lines, answer["total"], row.want, len(row.want))
				}
			})
		}
	}
	for _, read := range referencesReads {
		for _, row := range []struct {
			given []string
			// names is what the refusal says beside dependency_kind: the value, quoted, or how
			// many times the key is given.
			names string
		}{
			{[]string{"compile"}, `"compile"`},
			{[]string{"Build"}, `"Build"`},
			{[]string{" runtime "}, `" runtime "`},
			{[]string{""}, `""`},
			{[]string{"build", "runtime"}, "is given 2 times; it takes one value"},
		} {
			target := referencesTarget(read.path, "from", "api", url.Values{"dependency_kind": row.given})
			t.Run(target, func(t *testing.T) {
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				refusal := decodeBody[errorBody](t, response)
				if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" ||
					!strings.Contains(refusal.Error, "dependency_kind") || !strings.Contains(refusal.Error, row.names) {
					t.Errorf("GET %s = %d %s %q, want 400 INVALID_QUERY naming dependency_kind and %s", target, response.Code, refusal.Code, refusal.Error, row.names)
				}
			})
		}
	}
}

// TestTheReferencesRoutesPublishDependencyKind holds the rendered /api/v1 and /api/v2 documents to
// the parameter the references read takes: each gives GET /references the query parameter
// dependency_kind, one of build and runtime, so a client generated from either can send it.
func TestTheReferencesRoutesPublishDependencyKind(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		version apiVersion
		path    string
	}{{apiV1, "/api/v1/references"}, {apiV2, "/api/v2/references"}} {
		t.Run(read.path, func(t *testing.T) {
			var document struct {
				Paths map[string]struct {
					Get *struct {
						Parameters []struct {
							Name   string         `json:"name"`
							In     string         `json:"in"`
							Schema map[string]any `json:"schema"`
						} `json:"parameters"`
					} `json:"get"`
				} `json:"paths"`
			}
			if err := json.Unmarshal(renderOpenAPI(t, read.version), &document); err != nil {
				t.Fatalf("read the rendered /api/v%d document: %v", read.version, err)
			}
			get := document.Paths[read.path].Get
			if get == nil {
				t.Fatalf("the rendered /api/v%d document has no GET %s", read.version, read.path)
			}
			var names []string
			for _, parameter := range get.Parameters {
				names = append(names, parameter.In+" "+parameter.Name)
				if parameter.Name != "dependency_kind" || parameter.In != "query" {
					continue
				}
				if got := asJSON(t, parameter.Schema["enum"]); got != `["build","runtime"]` {
					t.Errorf("GET %s's dependency_kind takes %s, want build and runtime", read.path, got)
				}
				return
			}
			t.Errorf("the rendered /api/v%d document gives GET %s no query parameter dependency_kind: %q", read.version, read.path, names)
		})
	}
}

// The files of testdata/main-answer-shapes are main's answers to the reads a client of main makes
// of a component and its edges, the baseline of TestAClientOfMainReadsTheTreeAndTheReferencesAsBefore.
// Each is one answer of production's Dispatch at main 27e1d7d4, captured with the issue that added
// dependency kinds and kept on that issue, reduced to every key path with the JSON type at it and
// no value, by
//
//	jq -c '[paths as $p | {path: ($p | map(if type=="number" then "[]" else . end) | join(".")), type: (getpath($p) | type)}] | unique'
//
// and then laid out by Biome's formatter (`bunx biome format --write`); a later capture remakes a
// file with the same commands. Every path is kept, so a false, a null and an empty list or object
// keep theirs. An array index is written [], and a key of a map that holds data rather than a field
// name would be written {}; these answers hold no such key. Main answers each node's state and
// visibility from 5e25760c3 (#4193) on, so the merge of main 4bbfe19f added those two paths, at the
// node and at each edge's node, to every references file, as a capture at that commit writes them.

// mainAnswerShape is one entry of a shape file: a key path of an answer and the JSON type of the
// value at it, as jq names the types.
type mainAnswerShape struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// readMainAnswerShape is the shape file name of testdata/main-answer-shapes: each path with the
// types main answered at it.
func readMainAnswerShape(t *testing.T, name string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "main-answer-shapes", name))
	if err != nil {
		t.Fatalf("read main's shape %s: %v", name, err)
	}
	var entries []mainAnswerShape
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("decode main's shape %s: %v", name, err)
	}
	if len(entries) == 0 {
		t.Fatalf("main's shape %s holds no path", name)
	}
	shape := map[string][]string{}
	for _, entry := range entries {
		shape[entry.Path] = append(shape[entry.Path], entry.Type)
	}
	return shape
}

// answerPathTypes is every key path of value with the JSON types value holds at it, as the jq
// command above writes them: each array index written [], and the answer itself, the empty path,
// left out.
func answerPathTypes(value any) map[string][]string {
	shape := map[string][]string{}
	var walk func(path string, value any)
	visit := func(path, segment string, held any) {
		if path != "" {
			segment = path + "." + segment
		}
		if kind := jsonTypeName(held); !slices.Contains(shape[segment], kind) {
			shape[segment] = append(shape[segment], kind)
		}
		walk(segment, held)
	}
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, held := range value {
				visit(path, key, held)
			}
		case []any:
			for _, held := range value {
				visit(path, "[]", held)
			}
		}
	}
	walk("", value)
	return shape
}

// jsonTypeName is jq's name of the type of a value encoding/json decoded into an any.
func jsonTypeName(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", value)
}

// alwaysWrittenFields are the JSON names of the fields of value's struct type that its encoding
// writes on every value: each whose tag neither omits an empty value (openAPIOmitsEmpty) nor is "-".
func alwaysWrittenFields(value any) []string {
	structure := reflect.TypeOf(value)
	var names []string
	for index := range structure.NumField() {
		tag := structure.Field(index).Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "-" || openAPIOmitsEmpty(tag) {
			continue
		}
		names = append(names, name)
	}
	return names
}

// mainShapeProblems names each way answer, the branch's answer to a read a client of main makes,
// departs from shape, main's answer to it (readMainAnswerShape). First each element of the answer's
// list of edges, list (edges on /api/v1, items on /api/v2, "" for an answer with none), is held on
// its own to every field the wire types write on every edge and every node (graphEdgeRead,
// model.GraphNode), so one edge that lost a field fails though the others hold it. Then, array
// indexes folded into [], every path main answered must be in the answer, each type the answer
// holds at a path must be one main answered there, and a path main never answered must be under
// dependencies or dependency_kind, the two members a client of main has not read.
func mainShapeProblems(answer any, shape map[string][]string, list string) []string {
	var problems []string
	if list != "" {
		edgeFields, nodeFields := alwaysWrittenFields(graphEdgeRead{}), alwaysWrittenFields(model.GraphNode{})
		object, _ := answer.(map[string]any)
		items, _ := object[list].([]any)
		for index, item := range items {
			edge, _ := item.(map[string]any)
			for _, field := range edgeFields {
				if _, held := edge[field]; !held {
					problems = append(problems, fmt.Sprintf("%s[%d] lacks %s", list, index, field))
				}
			}
			node, _ := edge["node"].(map[string]any)
			for _, field := range nodeFields {
				if _, held := node[field]; !held {
					problems = append(problems, fmt.Sprintf("%s[%d].node lacks %s", list, index, field))
				}
			}
		}
	}
	answered := answerPathTypes(answer)
	for _, path := range slices.Sorted(maps.Keys(shape)) {
		if _, held := answered[path]; !held {
			problems = append(problems, fmt.Sprintf("%s is missing, where main answered %s", path, strings.Join(shape[path], " or ")))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(answered)) {
		mains, held := shape[path]
		if !held {
			if segments := strings.Split(path, "."); !slices.Contains(segments, "dependencies") && !slices.Contains(segments, "dependency_kind") {
				problems = append(problems, fmt.Sprintf("%s is new: main answered no such path", path))
			}
			continue
		}
		for _, kind := range slices.Sorted(slices.Values(answered[path])) {
			if !slices.Contains(mains, kind) {
				problems = append(problems, fmt.Sprintf("%s answers %s, where main answered %s", path, kind, strings.Join(mains, " or ")))
			}
		}
	}
	return problems
}

// clientOfMainProse is the prose of a component that writes each node and mark of the prose trees
// main answered, and no other: a paragraph with a link and an emphasis, a heading below the first
// level, a tight list whose item holds a strong text and a code span, and a table whose cell holds
// a code span.
const clientOfMainProse = "The server, with [its guide](https://example.com/guide) and *its one rule*.\n\n" +
	"## Parts\n\n" +
	"- **API** answers `HTTP`\n- Delivery\n\n" +
	"| Part | Kind |\n| --- | --- |\n| `api` | build |\n"

// clientOfMainNotes is the note set of TestAClientOfMainReadsTheTreeAndTheReferencesAsBefore:
// server holds every other component, api builds against delivery and store, delivery builds
// against store and reaches events at run time, and legacy is there to be retired.
func clientOfMainNotes() map[string]string {
	return map[string]string{
		"server.md":   "---\ntitle: Server\npaths: [packages/server]\n---\n" + clientOfMainProse,
		"api.md":      "---\ntitle: API\nparent: server\ndepends_on: {delivery: build, store: build}\npaths: [packages/server/api]\n---\nThe API.\n",
		"delivery.md": "---\ntitle: Delivery\nparent: server\ndepends_on: {events: runtime, store: build}\n---\nThe delivery.\n",
		"events.md":   "---\ntitle: Events\nparent: server\n---\nThe events.\n",
		"store.md":    "---\ntitle: Store\nparent: server\n---\nThe store.\n",
		"legacy.md":   "---\ntitle: Legacy\nparent: server\n---\nThe legacy.\n",
	}
}

// clientOfMainMaker and clientOfMainChanger are the actors every seeded issue is stored as made
// and last changed by: a session an agent named under the shared token, which carries its origin
// and its owner and no proof, and a session its own token proved. Between them they hold each
// member of an actor main answered at those two places, and no other.
const (
	clientOfMainMaker   = `{"kind":"session","id":"session-made","origin":{"host":"host-a","machine":"machine-a","cwd":"/work/a","tmux":"work","pane":"%1","session_title":"Delivery"},"owner":"alice"}`
	clientOfMainChanger = `{"kind":"session","id":"session-changed","origin":{"host":"host-b","machine":"machine-b","cwd":"/work/b","session_title":"Delivery"},"proven":true}`
)

// seedClientOfMain imports clientOfMainNotes into project CORE and files the issues whose rows
// the tree's lists hold: one on delivery with a priority and a child that inherits it, one on
// delivery and legacy with an external link, one declared not architectural with a child, and
// one nobody attached. A second sync retires legacy, so the issue on it is a retired link. It
// answers the handler and the keys of the issues with an affects edge into delivery, sorted.
func seedClientOfMain(t *testing.T) (http.Handler, []string) {
	t.Helper()
	handler, database, fake := newDependencyKindServer(t, clientOfMainNotes())
	create := func(title string, fields map[string]any) model.Issue {
		t.Helper()
		return createdIssue(t, fmt.Sprintf("create issue %q", title), createIssueUnder(t, handler, "CORE", title, "", fields))
	}
	explicit := func(ids ...string) map[string]any { return map[string]any{"mode": "explicit", "ids": ids} }
	work := create("Delivery work", map[string]any{"components": explicit("delivery"), "priority": 2})
	create("Delivery follow-up", map[string]any{"parent": work.Key})
	linked := create("Delivery and legacy", map[string]any{"components": explicit("delivery", "legacy")})
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+linked.Key, map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/7", "kind": "github_pr"}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link %s: status=%d body=%s", linked.Key, response.Code, response.Body.String())
	}
	process := create("Process work", map[string]any{"components": map[string]any{"mode": "none", "reason": "hiring, not code"}})
	create("Under process work", map[string]any{"parent": process.Key})
	create("Nobody chose", nil)

	fake.repos["legion/arch"].commit = shaTwo
	delete(fake.repos["legion/arch"].files, "legacy.md")
	if synced := syncSource(t, handler, "CORE", "legion/arch"); synced.LastError != nil {
		t.Fatalf("the sync that retires legacy refused the notes: %s", *synced.LastError)
	}
	for _, write := range []struct{ what, sql, actor string }{
		{"store every issue as made by the named session", `update issues set created_by = $1::jsonb where project_key = 'CORE'`, clientOfMainMaker},
		{"store every change of an issue as the proven session's", `update events set actor = $1::jsonb
			where type = any('{issue.created,issue.updated,issue.closed}') and issue_key in (select key from issues where project_key = 'CORE')`, clientOfMainChanger},
	} {
		if _, err := database.Pool.Exec(context.Background(), write.sql, write.actor); err != nil {
			t.Fatalf("%s: %v", write.what, err)
		}
	}
	return handler, slices.Sorted(slices.Values([]string{work.Key, linked.Key}))
}

// clientOfMainReads are the reads of a client of main that the shape files hold, each with its
// shape file, whether it asks for the trees as the dashboard does (Dispatch-Trees: 1), and the
// list its answer holds the edges in, "" for none: the architecture tree, and the references read
// of a component's depends_on edges from it and to it on /api/v1 and on /api/v2, with the
// dashboard's header, and with no kind at all, as the dashboard reads a node's references.
var clientOfMainReads = []struct {
	shape, target string
	trees         bool
	list          string
}{
	{"architecture-tree.shape.json", "/api/v1/projects/CORE/architecture", false, ""},
	{"architecture-tree-dashboard.shape.json", "/api/v1/projects/CORE/architecture", true, ""},
	{"references-v1-from.shape.json", referencesTarget("/api/v1/references", "from", "delivery", url.Values{"kind": {"depends_on"}}), false, "edges"},
	{"references-v1-to.shape.json", referencesTarget("/api/v1/references", "to", "store", url.Values{"kind": {"depends_on"}}), false, "edges"},
	{"references-v1-to-dashboard.shape.json", referencesTarget("/api/v1/references", "to", "store", url.Values{"kind": {"depends_on"}}), true, "edges"},
	{"references-v1-to-unfiltered-dashboard.shape.json", referencesTarget("/api/v1/references", "to", "delivery", nil), true, "edges"},
	{"references-v2-from.shape.json", referencesTarget("/api/v2/references", "from", "delivery", url.Values{"kind": {"depends_on"}}), false, "items"},
}

// TestAClientOfMainReadsTheTreeAndTheReferencesAsBefore holds the answers a client of main reads
// to main's own (mainShapeProblems): the architecture tree with and without the dashboard's header,
// the v1 references read from a component, to one, to one with the dashboard's header and to one
// with no kind and that header, and the v2 references read from one. Only dependencies and
// dependency_kind are new. Its controls drop a field from an answer, as a server that stopped
// writing it would answer, and must fail naming where: the queried node's made_by, which the CLI
// reads, and made_by, then parent_version, of the second of two edges' nodes. The rest holds the
// answers to the data the test seeds: depends_on is still each component's target ids, sorted;
// each edge keeps its kind, direction and other end; prose, prose_tree and each excerpt's
// text_tree stay beside the new members; and the read of a component with no kind keeps its
// depends_on edge with its kind and its affects edges with none.
func TestAClientOfMainReadsTheTreeAndTheReferencesAsBefore(t *testing.T) {
	t.Parallel()
	handler, affects := seedClientOfMain(t)
	bodies := map[string][]byte{}
	for _, read := range clientOfMainReads {
		bodies[read.shape] = treesRequest(t, handler, read.target, read.trees).Body.Bytes()
	}
	answer := func(t *testing.T, shape string) map[string]any {
		t.Helper()
		var decoded map[string]any
		if err := json.Unmarshal(bodies[shape], &decoded); err != nil {
			t.Fatalf("decode the answer of %s: %v", shape, err)
		}
		return decoded
	}

	t.Run("shapes", func(t *testing.T) {
		files, err := filepath.Glob(filepath.Join("testdata", "main-answer-shapes", "*"))
		if err != nil {
			t.Fatalf("list main's shapes: %v", err)
		}
		var read []string
		for _, row := range clientOfMainReads {
			read = append(read, row.shape)
		}
		for index, file := range files {
			files[index] = filepath.Base(file)
		}
		if slices.Sort(read); !slices.Equal(files, read) {
			t.Errorf("testdata/main-answer-shapes holds %q, and the reads hold %q: every file is one read's", files, read)
		}
		for _, row := range clientOfMainReads {
			t.Run(row.shape, func(t *testing.T) {
				for _, problem := range mainShapeProblems(answer(t, row.shape), readMainAnswerShape(t, row.shape), row.list) {
					t.Errorf("GET %s (trees %t): %s", row.target, row.trees, problem)
				}
			})
		}
	})

	t.Run("controls", func(t *testing.T) {
		const shape = "references-v1-from.shape.json"
		edgeNode := func(answer map[string]any, index int) map[string]any {
			edges, _ := answer["edges"].([]any)
			if len(edges) != 2 {
				t.Fatalf("the read from delivery answers %d edges; the controls drop a field from one of two", len(edges))
			}
			edge, _ := edges[index].(map[string]any)
			node, _ := edge["node"].(map[string]any)
			return node
		}
		for _, row := range []struct {
			name string
			drop func(answer map[string]any)
			want string
		}{
			{"the queried node's made_by", func(answer map[string]any) {
				node, _ := answer["node"].(map[string]any)
				delete(node, "made_by")
			}, "node.made_by is missing"},
			{"made_by of the second edge's node", func(answer map[string]any) { delete(edgeNode(answer, 1), "made_by") }, "edges[1].node lacks made_by"},
			{"parent_version of the second edge's node", func(answer map[string]any) { delete(edgeNode(answer, 1), "parent_version") }, "edges[1].node lacks parent_version"},
		} {
			t.Run(row.name, func(t *testing.T) {
				dropped := answer(t, shape)
				mainShape := readMainAnswerShape(t, shape)
				if problems := mainShapeProblems(dropped, mainShape, "edges"); len(problems) != 0 {
					t.Fatalf("the answer departs from main's before the drop, so the control proves nothing: %q", problems)
				}
				row.drop(dropped)
				problems := mainShapeProblems(dropped, mainShape, "edges")
				if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, row.want) }) {
					t.Errorf("an answer without %s departs from main's by %q, want a problem that says %q", row.name, problems, row.want)
				}
			})
		}
	})

	t.Run("seeded", func(t *testing.T) {
		want := map[string]string{
			"api":      `depends_on ["delivery","store"], dependencies [{"id":"delivery","kind":"build"},{"id":"store","kind":"build"}]`,
			"delivery": `depends_on ["events","store"], dependencies [{"id":"events","kind":"runtime"},{"id":"store","kind":"build"}]`,
			"events":   `depends_on [], dependencies []`,
			"server":   `depends_on [], dependencies []`,
			"store":    `depends_on [], dependencies []`,
		}
		for _, shape := range []string{"architecture-tree.shape.json", "architecture-tree-dashboard.shape.json"} {
			tree := answer(t, shape)
			if got := treeDependencies(t, tree); !maps.Equal(got, want) {
				t.Errorf("the tree of %s answers %q, want %q", shape, got, want)
			}
			if shape != "architecture-tree-dashboard.shape.json" {
				continue
			}
			for _, component := range treeComponents(t, tree) {
				_, prose := component["prose"].(string)
				_, proseTree := component["prose_tree"].(map[string]any)
				if _, dependencies := component["dependencies"].([]any); !prose || !proseTree || !dependencies {
					t.Errorf("component %v of the dashboard's tree holds prose %t, prose_tree %t and dependencies %t, want each", component["id"], prose, proseTree, dependencies)
				}
			}
		}
		fromDelivery := []string{"depends_on out CORE/events runtime", "depends_on out CORE/store build"}
		toStore := []string{"depends_on in CORE/api build", "depends_on in CORE/delivery build"}
		unfiltered := []string{"depends_on in CORE/api build"}
		for _, key := range affects {
			unfiltered = append(unfiltered, "affects in "+key+" -")
		}
		slices.Sort(unfiltered)
		for _, row := range []struct {
			shape, list string
			trees       bool
			want        []string
		}{
			{"references-v1-from.shape.json", "edges", false, fromDelivery},
			{"references-v2-from.shape.json", "items", false, fromDelivery},
			{"references-v1-to.shape.json", "edges", false, toStore},
			{"references-v1-to-dashboard.shape.json", "edges", true, toStore},
			{"references-v1-to-unfiltered-dashboard.shape.json", "edges", true, unfiltered},
		} {
			read := answer(t, row.shape)
			if got := referenceEdgeLines(t, read, row.list); !slices.Equal(got, row.want) {
				t.Errorf("the read of %s answers the edges %q, want %q", row.shape, got, row.want)
			}
			if !row.trees {
				continue
			}
			edges, _ := read[row.list].([]any)
			for index, item := range edges {
				edge, _ := item.(map[string]any)
				excerpt, _ := edge["excerpt"].(map[string]any)
				if _, tree := excerpt["text_tree"].(map[string]any); !tree {
					t.Errorf("edge %d of the read of %s, %v %v, holds no excerpt.text_tree", index, row.shape, edge["kind"], edge["dependency_kind"])
				}
			}
		}
	})
}
