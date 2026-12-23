package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type shapeCount struct {
	name  string
	count int
}

func seedShapes(t *testing.T, database *store.Store, run *seedRun) []shapeCount {
	t.Helper()
	ctx := context.Background()
	var shapes []shapeCount
	counts, err := rowCountsOf(database)
	if err != nil {
		t.Fatal(err)
	}
	for table, count := range counts {
		shapes = append(shapes, shapeCount{"table " + table, count})
	}

	for index, arm := range graphEdgeArms(t, database) {
		name := fmt.Sprintf("graph arm %02d", index+1)
		if kind, toKind, ok := armPair(arm); ok {
			name += " " + kind + "->" + toKind
		}
		shapes = append(shapes, shapeCount{name, armRows(t, database, index, arm)})
	}

	bands := slices.Clone(sizeBands)
	for band := range run.bands {
		if !slices.Contains(bands, band) {
			bands = append(bands, band)
		}
	}
	for _, band := range bands {
		shapes = append(shapes, shapeCount{"size band " + band, run.bands[band]})
	}

	anchored := run.plan.documents[run.plan.anchored].ID
	for _, shape := range anchorShapes {
		block := firstParagraphBlock
		if shape.tableRow {
			block = run.tableRow
		}
		for _, table := range []string{"comments", "asks"} {
			var count int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from `+table+`
				where anchor->>'block_id' = $1 and (anchor->>'artifact_id' = $2) = $3
			`, block, anchored, shape.anchoredDocument).Scan(&count); err != nil {
				t.Fatalf("count the %s anchored on %s: %v", table, shape.name, err)
			}
			shapes = append(shapes, shapeCount{"anchor " + shape.name + " " + table, count})
		}
	}

	slices.SortFunc(shapes, func(a, b shapeCount) int { return strings.Compare(a.name, b.name) })
	return shapes
}

func assertSeedKeepsItsShapes(t *testing.T, shapes []shapeCount) {
	t.Helper()
	test := t.Name()
	path := filepath.Join("testdata", "seed-shapes-"+test+".txt")
	base, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the census of %s's seed at testScale: %v", test, err)
	}
	counts := make(map[string]int, len(shapes))
	for _, shape := range shapes {
		counts[shape.name] = shape.count
	}
	names, lost := 0, false
	for line := range strings.Lines(string(base)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		names++
		name, _, _ := strings.Cut(line, "\t")
		count, named := counts[name]
		switch {
		case !named:
			t.Errorf("%s's data set lost a shape its base seed held: its census no longer names %q (%s)",
				test, name, path)
			lost = true
		case count == 0:
			t.Errorf("%s's data set lost a shape its base seed held: %q holds no rows (%s)", test, name, path)
			lost = true
		}
	}
	if names == 0 {
		t.Fatalf("%s names no shape, so it holds %s's seed to nothing", path, test)
	}
	if lost {
		t.Logf("the census of %s's seed:\n%s", test, formatShapes(shapes))
	}
}

func formatShapes(shapes []shapeCount) string {
	var out strings.Builder
	for _, shape := range shapes {
		fmt.Fprintf(&out, "%s\t%d\n", shape.name, shape.count)
	}
	return out.String()
}

func graphEdgeArms(t *testing.T, database *store.Store) []string {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_get_viewdef('graph_edges', true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}
	arms := strings.Split(definition, "UNION ALL")
	for index, arm := range arms {
		arms[index] = strings.TrimSuffix(strings.TrimSpace(arm), ";")
	}
	return arms
}

func armRows(t *testing.T, database *store.Store, index int, arm string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from (`+arm+`) arm`).Scan(&rows); err != nil {
		t.Fatalf("count arm %d of graph_edges: %v\n%s", index+1, err, arm)
	}
	return rows
}

func armPair(arm string) (kind, toKind string, ok bool) {
	kindLiteral := armKindLiteral.FindStringSubmatch(arm)
	toKindLiteral := armToKindLiteral.FindStringSubmatch(arm)
	if kindLiteral == nil || toKindLiteral == nil {
		return "", "", false
	}
	return kindLiteral[1], toKindLiteral[1], true
}

var sizeBands = []string{band1To5KB, band5To10KB, band10To20KB, band100To660KB}

var anchorShapes = []struct {
	name             string
	tableRow         bool
	anchoredDocument bool
}{
	{"paragraph in the anchored document", false, true},
	{"table row in the anchored document", true, true},
	{"paragraph in another document", false, false},
	{"table row in another document", true, false},
}
