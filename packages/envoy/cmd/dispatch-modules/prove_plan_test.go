package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestProvePlantsNoImportThatGosInternalRuleRefuses(t *testing.T) {
	t.Parallel()
	const tool = tables.EnvoyTree + "/cmd/tool"
	const closed, open, shared = tool + "/internal/evidence", tool + "/report", dispatchDir + "/text/words"
	root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
		"lib":  {nil, []string{dispatchDir + "/text"}},
		"tool": {nil, []string{tool}},
	}, map[string]string{
		tool + "/main.go":                "package main\n\nfunc main() {}\n",
		closed + "/evidence.go":          "package evidence\n",
		open + "/report.go":              "package report\n",
		dispatchDir + "/text/text.go":    "package text\n",
		dispatchDir + "/text/words/w.go": "package words\n",
	}))
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	pl, err := newProofPlanner(repo)
	if err != nil {
		t.Fatal(err)
	}
	pl.plan()
	planted := map[string]int{}
	for _, run := range pl.runs {
		for _, row := range run.Rows {
			for _, imp := range row.Imports {
				planted[imp]++
			}
		}
	}
	for dir, want := range map[string]bool{closed: false, open: true, shared: true} {
		if got := planted[pl.importPath(dir)] > 0; got != want {
			t.Errorf("a planted file imports %s: %v, want %v", dir, got, want)
		}
	}
	if !slices.ContainsFunc(pl.leftOut, func(l leftOut) bool {
		return l.What == closed && strings.Contains(l.Reason, "internal to "+tool+",")
	}) {
		t.Errorf("the proof lists %v as left out, want %s, internal to %s", pl.leftOut, closed, tool)
	}
}
