package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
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
		tree := getJSONObject(t, handler, path)
		components, ok := tree["components"].([]any)
		if !ok {
			t.Fatalf("GET %s answers no list components: %v", path, tree["components"])
		}
		edges := map[string]string{}
		for _, item := range components {
			component, _ := item.(map[string]any)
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
			target := path + "?" + url.Values{direction: {"dispatch://CORE/component/" + id}, "kind": {"depends_on"}}.Encode()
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

// getJSONObject answers the JSON object GET target answers alice, and fails the test on any status
// but 200.
func getJSONObject(t *testing.T, handler http.Handler, target string) map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", target, response.Code, response.Body.String())
	}
	return decodeBody[map[string]any](t, response)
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
