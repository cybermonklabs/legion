package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The generated reader table. Every passing fixture is mutated once per field, per list and per
// enum, and the reader must name the exact path of the mutation: deleting a required key, nulling
// a value outside a pointer, adding a key a closed shape does not hold, giving an enum a value it
// does not list, dropping a counted list's last item and repeating a keyed item are each a gap.
// Deleting an OPTIONAL key must give NO gap, which is the control against over-refusal: a reader
// that refuses everything names no evidence either.

type readerShape struct {
	name string
	// fixture is a passing record under testdata/strict.
	fixture string
	// typ is the shape the mutations are generated from. Where a reader keeps its rows raw, the
	// test names the row shape here, so the table reaches into the rows.
	typ reflect.Type
	// closed is the decodeStrict argument the reader uses, which decides whether an unknown key
	// of a shape that names no marker is a gap.
	closed bool
	// read is the reader under test.
	read func([]byte) gaps
	// counted names each list whose length another field states, with the path of the gap that
	// dropping an item must give.
	counted map[string]string
	// keyed names each list whose items carry an identity, with the field that keys them.
	keyed       map[string]string
	absentReads map[string]string
}

// listPagesOfRuns mirrors listPages with the row shape the reader decodes, so the table reaches
// the fields inside each row.
type listPagesOfRuns struct {
	closedObject
	Source     string    `json:"source"`
	Key        string    `json:"key,omitempty"`
	Rows       []runRow  `json:"rows"`
	Total      *int      `json:"total_count"`
	Incomplete *bool     `json:"incomplete_results,omitempty"`
	Pages      int       `json:"pages"`
	Limit      int       `json:"limit,omitempty"`
	ReadAt     time.Time `json:"-"`
}

// auditLogOfRows mirrors auditLogRead with the row shape the reader decodes.
type auditLogOfRows struct {
	closedObject
	Cluster   string     `json:"cluster"`
	Project   string     `json:"project"`
	Namespace string     `json:"namespace"`
	Entries   []auditRow `json:"entries"`
}

func readerShapes() []readerShape {
	return []readerShape{
		{
			name:    "the staging route",
			fixture: "dispatch-stagings.json",
			typ:     reflect.TypeFor[dispatchStagings](),
			closed:  true,
			read:    func(raw []byte) gaps { _, g := readDispatchStagings("the staging route", raw); return g },
			keyed: map[string]string{
				"stagings":                                       "id",
				"stagings[*].pushes":                             "n",
				"stagings[*].pushes[*].build.jobs":               "run",
				"stagings[*].pushes[*].build.jobs[*].objects":    "name",
				"stagings[*].main_runs[*].build.jobs":            "run",
				"stagings[*].main_runs[*].build.jobs[*].objects": "name",
			},
			absentReads: map[string]string{"stagings[*].tester": "github"},
		},
		{
			name:    "the journal route",
			fixture: "dispatch-journal.json",
			typ:     reflect.TypeFor[dispatchJournal](),
			closed:  true,
			read:    func(raw []byte) gaps { _, g := readDispatchJournal("the journal route", raw); return g },
			keyed:   map[string]string{"entries": "id"},
		},
		{
			name:    "the target-report route",
			fixture: "target-reports.json",
			typ:     reflect.TypeFor[dispatchTargetReports](),
			closed:  true,
			read:    func(raw []byte) gaps { _, g := readTargetReports("the target-report route", raw); return g },
			keyed:   map[string]string{"batches[*].reports": "target"},
		},
		{
			name:    "a recorded GitHub list",
			fixture: "github-list.json",
			typ:     reflect.TypeFor[listPagesOfRuns](),
			closed:  true,
			read: func(raw []byte) gaps {
				page, g := decodeStrict[listPages]("a recorded GitHub list", raw, true)
				if g.whole() {
					return g
				}
				_, rows := listRowsBy(page, false, func(r runRow) int64 { return r.ID })
				return append(g, rows...)
			},
			counted: map[string]string{"rows": "total_count"},
			keyed:   map[string]string{"rows": "id"},
		},
		{
			name:    "the audit read",
			fixture: "audit-rows.json",
			typ:     reflect.TypeFor[auditLogOfRows](),
			closed:  true,
			read:    func(raw []byte) gaps { _, g := readAuditLog("the audit read", raw); return g },
		},
		{
			name:    "the query run",
			fixture: "query-run.json",
			typ:     reflect.TypeFor[queryRunFile](),
			closed:  true,
			read:    func(raw []byte) gaps { _, g := readQueryRun("the query run", raw); return g },
			counted: map[string]string{"labels": "count"},
		},
	}
}

type readerMutation struct {
	kind string
	path string
	// gapAt is the path the reader must name. An empty gapAt requires no gap at all.
	gapAt string
	tree  any
}

func TestReaderTableNamesEveryGap(t *testing.T) {
	t.Parallel()
	for _, shape := range readerShapes() {
		t.Run(shape.fixture, func(t *testing.T) {
			t.Parallel()
			tree := readStrictFixture(t, shape.fixture)
			if g := shape.read(mustJSON(t, tree)); len(g) > 0 {
				t.Fatalf("the fixture must pass clean, and it gives %v", g)
			}
			generated := generateMutations(tree, tree, shape.typ, "", shape)
			if len(generated) < 10 {
				t.Fatalf("the generator made %d mutations, which is no table", len(generated))
			}
			var caught, allowed int
			for _, mutation := range generated {
				t.Run(mutation.kind+" "+mutation.path, func(t *testing.T) {
					t.Parallel()
					read := shape.read(mustJSON(t, mutation.tree))
					if mutation.gapAt == "" {
						if len(read) > 0 {
							t.Fatalf("%s %s is optional, and the reader refuses it: %v", mutation.kind, mutation.path, read)
						}
						return
					}
					if !slices.Contains(read.paths(), mutation.gapAt) {
						t.Fatalf("%s %s must give a gap at %q; the reader gave %v", mutation.kind, mutation.path, mutation.gapAt, read)
					}
				})
				if mutation.gapAt == "" {
					allowed++
					continue
				}
				caught++
			}
			t.Logf("%d mutations: %d must give a gap, %d must give none", len(generated), caught, allowed)
		})
	}
}

// The staging route serves no tester on a row GitHub tested, and the reader reads that row as
// tested by github.
func TestAStagingRowWithNoTesterReadsGithub(t *testing.T) {
	t.Parallel()
	tree := readStrictFixture(t, "dispatch-stagings.json").(map[string]any)
	delete(tree["stagings"].([]any)[0].(map[string]any), "tester")
	stagings, g := readDispatchStagings("the staging route", mustJSON(t, tree))
	if len(g) > 0 {
		t.Fatalf("a row with no tester gives %v", g)
	}
	if stagings[0].Tester != "github" {
		t.Fatalf("a row with no tester reads tester %q, want github", stagings[0].Tester)
	}
}

func readStrictFixture(t *testing.T, name string) any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "strict", name))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

func mustJSON(t *testing.T, tree any) []byte {
	t.Helper()
	raw, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func generateMutations(root, tree any, typ reflect.Type, path string, shape readerShape) []readerMutation {
	var out []readerMutation
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch {
	case tree == nil, typ == reflect.TypeFor[json.RawMessage](), typ.Kind() == reflect.Interface:
		return nil
	case typ.Kind() == reflect.Struct && typ != reflect.TypeFor[time.Time]():
		fields, ok := tree.(map[string]any)
		if !ok {
			return nil
		}
		refuseUnknown := shape.closed
		switch strictOpenness(typ) {
		case shapeOpen:
			refuseUnknown = false
		case shapeClosed:
			refuseUnknown = true
		}
		if refuseUnknown {
			out = append(out, readerMutation{kind: "unknown key", path: path, gapAt: strictPath(path, "unexpected_key"),
				tree: withValue(root, path, "unexpected_key", "x")})
		}
		for _, field := range strictFields(typ) {
			value, present := fields[field.name]
			if !present {
				continue
			}
			at := strictPath(path, field.name)
			gapAt := at
			if field.optional || shape.absentReads[listPattern(at)] != "" {
				gapAt = ""
			}
			out = append(out, readerMutation{kind: "delete", path: at, gapAt: gapAt, tree: withoutKey(root, path, field.name)})
			if value != nil && field.typ.Kind() != reflect.Pointer && field.typ.Kind() != reflect.Interface && field.typ != reflect.TypeFor[json.RawMessage]() {
				out = append(out, readerMutation{kind: "null", path: at, gapAt: at, tree: withValue(root, path, field.name, nil)})
			}
			if len(field.enum) > 0 {
				out = append(out, readerMutation{kind: "enum", path: at, gapAt: at, tree: withValue(root, path, field.name, "no-such-value")})
			}
			out = append(out, generateMutations(root, value, field.typ, at, shape)...)
		}
	case typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array:
		items, ok := tree.([]any)
		if !ok || len(items) == 0 {
			return nil
		}
		pattern := listPattern(path)
		if countAt, counted := shape.counted[pattern]; counted {
			out = append(out, readerMutation{kind: "truncate", path: path, gapAt: countAt, tree: truncated(root, path)})
		}
		if _, isKeyed := shape.keyed[pattern]; isKeyed {
			out = append(out, readerMutation{kind: "duplicate", path: path,
				gapAt: fmt.Sprintf("%s[%d]", path, len(items)), tree: duplicated(root, path)})
		}
		for i, item := range items {
			out = append(out, generateMutations(root, item, typ.Elem(), fmt.Sprintf("%s[%d]", path, i), shape)...)
		}
	case typ.Kind() == reflect.Map:
		fields, ok := tree.(map[string]any)
		if !ok {
			return nil
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			out = append(out, generateMutations(root, fields[key], typ.Elem(), strictPath(path, key), shape)...)
		}
	}
	return out
}

// listPattern replaces each index with [*], so one entry of counted or keyed names every position
// of a nested list.
func listPattern(path string) string {
	var out strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] != '[' {
			out.WriteByte(path[i])
			continue
		}
		end := strings.IndexByte(path[i:], ']')
		if end < 0 {
			out.WriteByte(path[i])
			continue
		}
		out.WriteString("[*]")
		i += end
	}
	return out.String()
}

func copyTree(tree any) any {
	switch node := tree.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for key, value := range node {
			out[key] = copyTree(value)
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, value := range node {
			out[i] = copyTree(value)
		}
		return out
	}
	return tree
}

// nodeAt walks a copy of the tree to the node one JSON path names.
func nodeAt(tree any, path string) (any, any) {
	out := copyTree(tree)
	node := out
	for _, step := range pathSteps(path) {
		switch holder := node.(type) {
		case map[string]any:
			node = holder[step]
		case []any:
			index := 0
			_, _ = fmt.Sscanf(step, "%d", &index)
			node = holder[index]
		}
	}
	return out, node
}

func pathSteps(path string) []string {
	var steps []string
	for _, part := range strings.Split(path, ".") {
		if part == "" {
			continue
		}
		for {
			open := strings.IndexByte(part, '[')
			if open < 0 {
				if part != "" {
					steps = append(steps, part)
				}
				break
			}
			if open > 0 {
				steps = append(steps, part[:open])
			}
			close := strings.IndexByte(part, ']')
			steps = append(steps, part[open+1:close])
			part = part[close+1:]
		}
	}
	return steps
}

func withoutKey(tree any, path, key string) any {
	out, node := nodeAt(tree, path)
	if fields, ok := node.(map[string]any); ok {
		delete(fields, key)
	}
	return out
}

func withValue(tree any, path, key string, value any) any {
	out, node := nodeAt(tree, path)
	if fields, ok := node.(map[string]any); ok {
		fields[key] = value
	}
	return out
}

func truncated(tree any, path string) any {
	steps := pathSteps(path)
	out, holder := nodeAt(tree, strings.Join(steps[:len(steps)-1], "."))
	return replaceList(out, holder, steps[len(steps)-1], func(items []any) []any { return items[:len(items)-1] })
}

func duplicated(tree any, path string) any {
	steps := pathSteps(path)
	out, holder := nodeAt(tree, strings.Join(steps[:len(steps)-1], "."))
	return replaceList(out, holder, steps[len(steps)-1], func(items []any) []any {
		return append(items, copyTree(items[0]))
	})
}

func replaceList(out, holder any, step string, change func([]any) []any) any {
	switch owner := holder.(type) {
	case map[string]any:
		if items, ok := owner[step].([]any); ok {
			owner[step] = change(items)
		}
	case []any:
		index := 0
		_, _ = fmt.Sscanf(step, "%d", &index)
		if items, ok := owner[index].([]any); ok {
			owner[index] = change(items)
		}
	}
	return out
}
