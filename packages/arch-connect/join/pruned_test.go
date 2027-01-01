package join

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func placementPruned(t *testing.T, prod []string, byFunction map[string][]string, pruned map[string]any, notProd ...map[string]any) (*Placement, error) {
	t.Helper()
	var programs []map[string]any
	for _, id := range prod {
		programs = append(programs, map[string]any{"id": id, "name": ProgramName(id), "kind": "go-main", "entry": map[string]any{"file": "main.go", "line": 1}, "production": map[string]any{"why": "fixture"}})
	}
	doc := map[string]any{"format": "legion-placement/1", "commit": "0123456789ab", "programs": programs, "by_function": byFunction, "by_file": map[string][]string{}, "pruned": pruned}
	if len(notProd) > 0 {
		doc["not_production"] = notProd
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "placement.json")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return ReadPlacement(p)
}

func fromPrograms(j *Joined, name string) []string {
	var out []string
	for _, l := range j.Lines {
		if l.Name == name {
			out = append(out, l.FromProgram)
		}
	}
	slices.Sort(out)
	return out
}

func TestPlacementPrunedSite(t *testing.T) {
	const (
		file = "packages/daemon/internal/clicmd/ompsessions.go"
		st   = "packages/envoy/internal/store"
		why  = "legion sessions import calls idRow with at = 0, so it never takes the side of if at > 0 that holds the query"
	)
	mark := func(settled bool, lines ...int) map[string]any {
		m := map[string]any{"program_settled": settled, "settled_why": why, "branch": map[string]any{"file": file, "line": 762}}
		if lines != nil {
			m["lines"] = lines
		}
		return m
	}
	byFunction := map[string][]string{"clicmd.idRow": {dispatchP, legiondP}, "clicmd.only": {legiondP}, "clicmd.giver": {dispatchP, legiondP}, "clicmd.helper": {dispatchP, legiondP}}
	pruned := map[string]any{
		"clicmd.idRow": map[string]any{legiondP: mark(true, 764)},
		"clicmd.only":  map[string]any{legiondP: mark(true)},
		"clicmd.giver": map[string]any{legiondP: mark(true, 40)},
	}
	f := newFixture(t)
	f.row("sql", at(file, 764, "clicmd.idRow"), nil, via("postgres", st, "ids", "read"))
	f.row("sql", at(file, 770, "clicmd.idRow"), nil, via("postgres", st, "names", "read"))
	only := f.row("sql", at(file, 20, "clicmd.only"), nil, via("postgres", st, "only", "read"))
	helper := at(file, 30, "clicmd.helper")
	helper["made_at"] = []map[string]any{{"file": file, "line": 40, "symbol": "clicmd.giver"}}
	f.row("sql", helper, nil, via("postgres", st, "made", "read"))
	rf := f.file()
	join := func(pruned map[string]any) *Joined {
		pl, err := placementPruned(t, []string{dispatchP, legiondP}, byFunction, pruned)
		if err != nil {
			t.Fatal(err)
		}
		j := Join(pl, []*RowFile{rf})
		accountingAddsUp(t, j, 4)
		return j
	}
	j := join(nil)
	for _, name := range []string{"table ids", "table names", "table made"} {
		if got := fromPrograms(j, name); !slices.Equal(got, []string{legiondP, dispatchP}) {
			t.Fatalf("control, %s: from %v", name, got)
		}
	}
	j = join(pruned)
	for name, want := range map[string][]string{"table ids": {dispatchP}, "table names": {legiondP, dispatchP}, "table made": {dispatchP}} {
		if got := fromPrograms(j, name); !slices.Equal(got, want) {
			t.Errorf("%s: from %v, want %v", name, got, want)
		}
	}
	wantHeld(t, j, only, heldNotRun, why)
	for name, bad := range map[string]map[string]any{
		"program_settled false":     {"clicmd.idRow": map[string]any{legiondP: mark(false, 764)}},
		"a program not in the list": {"clicmd.only": map[string]any{dispatchP: mark(true)}},
	} {
		if _, err := placementPruned(t, []string{dispatchP, legiondP}, byFunction, bad); err == nil || !strings.Contains(err.Error(), "pruned") {
			t.Errorf("%s: error %v", name, err)
		}
	}
}

// The placement also writes pruned entries the join cannot apply: a
// function-level record (program_settled false, no lines) of a program it already took out of
// by_function for the function, and a site mark in a program it shows is not production. The read
// counts and skips them; any other mark by_function does not list still stops the read.
func TestPlacementPrunedRecords(t *testing.T) {
	const (
		file  = "packages/daemon/internal/clicmd/ompsessions.go"
		st    = "packages/envoy/internal/store"
		why   = "runs in this program only through a side of the if at ompsessions.go:762 that no path here takes"
		tool  = "prog:packages/envoy/cmd/natstail"
		other = "prog:packages/nowhere/cmd/none"
	)
	mark := func(settled bool, lines ...int) map[string]any {
		m := map[string]any{"program_settled": settled, "settled_why": why, "branch": map[string]any{"file": file, "line": 762}}
		if lines != nil {
			m["lines"] = lines
		}
		return m
	}
	byFunction := map[string][]string{"clicmd.idRow": {dispatchP, legiondP}, "clicmd.only": {legiondP}}
	notProd := []map[string]any{{"name": "natstail", "id": tool, "why": "a tool a person runs"}}
	applied := map[string]any{"clicmd.idRow": map[string]any{legiondP: mark(true, 764)}}
	withRecords := map[string]any{
		"clicmd.idRow": map[string]any{legiondP: mark(true, 764), tool: mark(true, 764)},
		"clicmd.only":  map[string]any{dispatchP: mark(false), tool: mark(false)},
	}
	f := newFixture(t)
	f.row("sql", at(file, 764, "clicmd.idRow"), nil, via("postgres", st, "ids", "read"))
	f.row("sql", at(file, 20, "clicmd.only"), nil, via("postgres", st, "only", "read"))
	rf := f.file()
	read := func(pruned map[string]any) *Placement {
		pl, err := placementPruned(t, []string{dispatchP, legiondP}, byFunction, pruned, notProd...)
		if err != nil {
			t.Fatal(err)
		}
		return pl
	}
	pl := read(withRecords)
	if pl.PrunedRecords != 2 || pl.PrunedNotProduction != 1 || len(pl.Pruned) != 1 || len(pl.Pruned["clicmd.idRow"]) != 1 {
		t.Fatalf("records %d, not production %d, applied %v", pl.PrunedRecords, pl.PrunedNotProduction, pl.Pruned)
	}
	j := Join(pl, []*RowFile{rf})
	accountingAddsUp(t, j, 2)
	want := Join(read(applied), []*RowFile{rf})
	for _, name := range []string{"table ids", "table only"} {
		if got, w := fromPrograms(j, name), fromPrograms(want, name); !slices.Equal(got, w) {
			t.Errorf("%s: from %v, want %v as with the applied mark alone", name, got, w)
		}
	}
	if got := fromPrograms(j, "table ids"); !slices.Equal(got, []string{dispatchP}) {
		t.Errorf("table ids: from %v, want only %s", got, dispatchP)
	}
	for name, bad := range map[string]map[string]any{
		"a record of a program the file does not know":    {"clicmd.only": map[string]any{other: mark(false)}},
		"a site mark in a program the file does not know": {"clicmd.only": map[string]any{other: mark(true)}},
		"a record with lines":                             {"clicmd.only": map[string]any{dispatchP: mark(false, 20)}},
		"a record of a program by_function lists":         {"clicmd.only": map[string]any{legiondP: mark(false)}},
		"a not-production site mark with no reason":       {"clicmd.idRow": map[string]any{tool: map[string]any{"program_settled": true, "branch": map[string]any{"file": file, "line": 762}, "lines": []int{764}}}},
	} {
		if _, err := placementPruned(t, []string{dispatchP, legiondP}, byFunction, bad, notProd...); err == nil || !strings.Contains(err.Error(), "pruned") {
			t.Errorf("%s: error %v", name, err)
		}
	}
}
