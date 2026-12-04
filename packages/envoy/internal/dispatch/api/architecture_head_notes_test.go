package api

//ci:reads .dispatch/architecture/*.md TestTheHeadsNotesImportWithTheirKinds imports every note in the checkout

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestTheHeadsNotesImportWithTheirKinds imports every architecture note of the checkout as the
// server imports a source: the notes are one repository of the GitHub fake, which project CORE
// adds as its source and syncs through the routes. The sync must take the notes, record the fake's
// commit and project exactly the notes' ids. Then each note's depends_on edges, read from its front
// matter by this test (yaml.v3 into a map, not notes.Parse), must be the edges the readers answer,
// each with its kind, compared as whole sets: every component's dependencies in GET
// /api/v1/projects/{key}/architecture, and the edges of GET /api/v1/references and GET
// /api/v2/references from each note's node with kind=depends_on. The answers keep what a client of
// main reads: the tree's depends_on is each component's target ids, sorted, and each graph edge
// keeps its kind depends_on, its direction and the other end's node.id, with dependency_kind
// beside them.
func TestTheHeadsNotesImportWithTheirKinds(t *testing.T) {
	t.Parallel()
	files, edges := headArchitectureNotes(t)
	handler, _, fake := newDependencyKindServer(t, files)
	ids := slices.Sorted(maps.Keys(edges))

	sources := listSources(t, handler, "CORE")
	if len(sources) != 1 || sources[0].LastCommit == nil || *sources[0].LastCommit != fake.repos["legion/arch"].commit {
		t.Fatalf("the source is %v, want legion/arch at the fake's commit %s", sourceStrings(sources), fake.repos["legion/arch"].commit)
	}
	tree := getJSONObject(t, handler, "/api/v1/projects/CORE/architecture")
	var projected, treeEdges, wantEdges []string
	for _, component := range treeComponents(t, tree) {
		id, _ := component["id"].(string)
		projected = append(projected, id)
		dependencies, _ := component["dependencies"].([]any)
		for _, item := range dependencies {
			dependency, _ := item.(map[string]any)
			treeEdges = append(treeEdges, fmt.Sprintf("%s -> %v %v", id, dependency["id"], dependency["kind"]))
		}
		targets := slices.AppendSeq([]string{}, maps.Keys(edges[id]))
		slices.Sort(targets)
		if got, want := compactJSON(t, component["depends_on"]), compactJSON(t, targets); got != want {
			t.Errorf("component %s answers depends_on %s, want its targets sorted, %s", id, got, want)
		}
	}
	if slices.Sort(projected); !slices.Equal(projected, ids) {
		t.Fatalf("the tree answers the components %q, want the notes' ids %q", projected, ids)
	}
	for _, from := range ids {
		for _, to := range slices.Sorted(maps.Keys(edges[from])) {
			wantEdges = append(wantEdges, fmt.Sprintf("%s -> %s %s", from, to, edges[from][to]))
		}
	}
	if slices.Sort(treeEdges); !slices.Equal(treeEdges, wantEdges) {
		t.Errorf("the tree's dependencies are not the notes' edges:\n got %q\nwant %q", treeEdges, wantEdges)
	}

	for _, read := range referencesReads {
		for _, from := range ids {
			target := referencesTarget(read.path, "from", from, url.Values{"kind": {"depends_on"}})
			want := make([]string, 0, len(edges[from]))
			for _, to := range slices.Sorted(maps.Keys(edges[from])) {
				want = append(want, "depends_on out CORE/"+to+" "+edges[from][to])
			}
			if got := referenceEdgeLines(t, getJSONObject(t, handler, target), read.list); !slices.Equal(got, want) {
				t.Errorf("GET %s answers the edges %q, want the note's %q", target, got, want)
			}
		}
	}
}

// headArchitectureNotes reads every .dispatch/architecture/*.md of the checkout: each file's text
// by its name, and each note's depends_on edges by its id, each target with the kind its front
// matter writes, decoded here with yaml.v3 rather than by the parser under test. A note whose
// depends_on is no mapping of target to kind fails the test, naming it.
func headArchitectureNotes(t *testing.T) (map[string]string, map[string]map[string]string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(repositoryRoot(t), ".dispatch", "architecture", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("list the checkout's notes: %d found, %v", len(paths), err)
	}
	files := map[string]string{}
	edges := map[string]map[string]string{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		name := filepath.Base(path)
		files[name] = string(raw)
		front, found := strings.CutPrefix(string(raw), "---\n")
		if found {
			front, _, found = strings.Cut(front, "\n---\n")
		}
		if !found {
			t.Fatalf("%s opens with no front matter between --- lines", name)
		}
		var fields map[string]any
		if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
			t.Fatalf("decode the front matter of %s: %v", name, err)
		}
		id := strings.TrimSuffix(name, ".md")
		edges[id] = map[string]string{}
		if fields["depends_on"] == nil {
			continue
		}
		targets, mapping := fields["depends_on"].(map[string]any)
		if !mapping {
			t.Errorf("%s writes depends_on as %T, not as a mapping of each target to its kind", name, fields["depends_on"])
			continue
		}
		for target, kind := range targets {
			edges[id][target] = fmt.Sprint(kind)
		}
	}
	return files, edges
}
