package main

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func reachPlaceRows(t *testing.T, files map[string]string) reachPlacement {
	t.Helper()
	root, worlds := reachWorlds(t, files)
	doc := document{Commit: "0123456789abcdef0123456789abcdef01234567"}
	for _, w := range worlds {
		doc.Rows = append(doc.Rows, w.sql()...)
	}
	placement, err := reachCompute(doc, worlds...).placement(root)
	if err != nil {
		t.Fatal(err)
	}
	return placement
}

// A program that runs a function does not run its row ends in a side of an if that no path in the
// program takes: fetch runs in dispatch, which passes at = 0, so its queries under at > 0 do not;
// and mode runs there with flag false, since its call with true is in that side too. The mark
// keeps the program in by_function and names the lines. rig and gir also pass a value they read
// at run time, so some visit of fetch and of mode there takes the side (in either call order),
// and neither gets a mark.
func TestReachPlacementSites(t *testing.T) {
	const bus = `package bus

import "database/sql"

func Run(db *sql.DB) { fetch(db, 0); mode(db, false) }

func Poll(db *sql.DB, at int) { fetch(db, at) }

func fetch(db *sql.DB, at int) {
	db.Exec("select 1")
	if at > 0 {
		db.Exec("select 2")
		if at > 5 {
			db.Exec("select 3")
		}
		mode(db, true)
	}
	db.Exec("select 4")
}

func mode(db *sql.DB, flag bool) {
	if flag {
		db.Exec("select 5")
	}
}
`
	both := func(first, second string) string {
		return "package main\n\nimport (\n\t\"os\"\n\n\t\"github.com/sjawhar/envoy/bus\"\n)\n\nfunc main() {\n\t" + first + "\n\t" + second + "\n}\n"
	}
	p := reachPlaceRows(t, map[string]string{
		".github/workflows/release.yaml": reachReleaseShipsDispatch,
		"packages/envoy/go.mod":          reachEnvoyMod,
		"packages/envoy/bus/bus.go":      bus,
		"packages/envoy/cmd/dispatch/main.go": `package main

import "github.com/sjawhar/envoy/bus"

func main() { bus.Run(nil) }
`,
		"packages/envoy/cmd/rig/main.go": both("bus.Run(nil)", "bus.Poll(nil, len(os.Args))"),
		"packages/envoy/cmd/gir/main.go": both("bus.Poll(nil, len(os.Args))", "bus.Run(nil)"),
	})
	const (
		pkg      = "github.com/sjawhar/envoy/bus."
		file     = "packages/envoy/bus/bus.go"
		dispatch = "prog:packages/envoy/cmd/dispatch"
	)
	for _, fn := range []string{"fetch", "mode"} {
		reachWantPlaced(t, p, pkg+fn, dispatch)
		for _, other := range []string{"prog:packages/envoy/cmd/rig", "prog:packages/envoy/cmd/gir"} {
			if mark, ok := p.Pruned[pkg+fn][other]; ok {
				t.Errorf("pruned[%s][%s] = %+v, want none: it also passes a value it reads at run time", fn, other, mark)
			}
		}
	}
	reachWantSites(t, p, pkg+"fetch", dispatch, 12, 14, 16)
	mark := p.Pruned[pkg+"fetch"][dispatch]
	if mark.Branch != (reachFileLine{file, 11}) || mark.SetAt == nil || *mark.SetAt != (reachFileLine{file, 5}) {
		t.Errorf("pruned[fetch][dispatch] = %+v, want the if at bus.go:11 and the call that passes 0 at bus.go:5", mark)
	}
	if !strings.Contains(mark.SettledWhy, "line 12, 14, 16") || !strings.Contains(mark.SettledWhy, "bus.go:11") {
		t.Errorf("pruned[fetch][dispatch].settled_why = %q, want the lines and the if", mark.SettledWhy)
	}
	reachWantSites(t, p, pkg+"mode", dispatch, 23)
	if mark := p.Pruned[pkg+"mode"][dispatch]; mark.Branch != (reachFileLine{file, 22}) {
		t.Errorf("pruned[mode][dispatch] = %+v, want the if at bus.go:22", mark)
	}
	if c := p.Counts; c.PrunedSites != 2 || c.Pruned != 2 {
		t.Errorf("counts = %+v, want pruned_site_marks 2 and pruned_placements 2", c)
	}
}

// A start of a program in a side of an if that no path in production takes is no evidence that the
// started program runs in production, though the function holding it runs there: dispatch runs
// work with on false, so its start of helper never runs. The control passes a value read at run
// time, and helper is production, started by that code.
func TestReachPlacementSiteStarts(t *testing.T) {
	const bus = `package bus

import "os/exec"

func Work(on bool) {
	always()
	if on {
		_ = exec.Command("helper").Run()
	}
}

func always() {}
`
	place := func(arg string) reachPlacement {
		return reachPlace(t, map[string]string{
			".github/workflows/release.yaml":      reachReleaseShipsDispatch,
			"packages/envoy/go.mod":               reachEnvoyMod,
			"packages/envoy/bus/bus.go":           bus,
			"packages/envoy/cmd/dispatch/main.go": "package main\n\nimport (\n\t\"os\"\n\n\t\"github.com/sjawhar/envoy/bus\"\n)\n\nfunc main() {\n\t_ = os.Args\n\tbus.Work(" + arg + ")\n}\n",
			"packages/envoy/cmd/helper/main.go":   "package main\n\nfunc main() {}\n",
		})
	}
	const (
		helper = "prog:packages/envoy/cmd/helper"
		work   = "github.com/sjawhar/envoy/bus.Work"
	)
	start := reachLine(t, bus, "exec.Command")
	p := place("false")
	reachWantPlaced(t, p, work, "prog:packages/envoy/cmd/dispatch")
	if p.program(helper) != nil {
		t.Errorf("helper is a production program, but dispatch never takes the side that starts it")
	}
	if n := p.notProduction(helper); n == nil || !strings.Contains(n.Why, "only in a side of an if that no path in production takes (packages/envoy/bus/bus.go:"+strconv.Itoa(start)+")") {
		t.Errorf("not_production[helper] = %+v, want the start in the closed side named", n)
	}
	control := place("len(os.Args) > 1")
	if program := control.program(helper); program == nil || program.Production.StartedBy != "code" || program.Production.File != "packages/envoy/bus/bus.go" || program.Production.Line != start {
		t.Errorf("control: helper = %+v, want production, started by code at bus.go:%d", program, start)
	}
}

// The daemon module loads the envoy module (its go.mod replaces envoy with ../envoy), and a
// daemon program walks envoy code through the envoy module's one body of each function. So
// legiond's visit of fetch, with a value read at run time, reaches the side the envoy program
// dispatch never takes: dispatch gets the mark, legiond none.
func TestReachPlacementSitesTwoModules(t *testing.T) {
	const bus = `package bus

import "database/sql"

func Run(db *sql.DB) { fetch(db, 0) }

func Poll(db *sql.DB, at int) { fetch(db, at) }

func fetch(db *sql.DB, at int) {
	db.Exec("select 1")
	if at > 0 {
		db.Exec("select 2")
	}
}
`
	p := reachPlaceRows(t, map[string]string{
		".github/workflows/release.yaml":      reachReleaseShipsDispatch,
		"packages/envoy/go.mod":               reachEnvoyMod,
		"packages/envoy/bus/bus.go":           bus,
		"packages/envoy/cmd/dispatch/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() { bus.Run(nil) }\n",
		"packages/daemon/go.mod":              "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n\nrequire github.com/sjawhar/envoy v0.0.0\n\nreplace github.com/sjawhar/envoy => ../envoy\n",
		"packages/daemon/cmd/legiond/main.go": "package main\n\nimport (\n\t\"os\"\n\n\t\"github.com/sjawhar/envoy/bus\"\n)\n\nfunc main() {\n\tbus.Run(nil)\n\tbus.Poll(nil, len(os.Args))\n}\n",
	})
	const fetch = "github.com/sjawhar/envoy/bus.fetch"
	reachWantSites(t, p, fetch, "prog:packages/envoy/cmd/dispatch", 12)
	if mark, ok := p.Pruned[fetch]["prog:packages/daemon/cmd/legiond"]; ok {
		t.Errorf("pruned[fetch][legiond] = %+v, want none: legiond passes a value it reads at run time", mark)
	}
}

// A query through a wrapper has its row end in the wrapper, and the join draws it at the
// wrapper's callers: keys calls exec at two lines, and the one under at > 0 never runs in
// dispatch, which passes 0. exec itself runs (through the other call), so it gets no mark.
func TestReachPlacementSitesCallers(t *testing.T) {
	const bus = `package bus

import "database/sql"

type pinned struct{ db *sql.DB }

func (p pinned) exec(q string) { p.db.Exec(q) }

func Run(p pinned) { keys(p, 0) }

func keys(p pinned, at int) {
	p.exec("select 1")
	if at > 0 {
		p.exec("select 2")
	}
}
`
	p := reachPlaceRows(t, map[string]string{
		".github/workflows/release.yaml":      reachReleaseShipsDispatch,
		"packages/envoy/go.mod":               reachEnvoyMod,
		"packages/envoy/bus/bus.go":           bus,
		"packages/envoy/cmd/dispatch/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() { bus.Run(bus.Pinned()) }\n",
		"packages/envoy/bus/pinned.go":        "package bus\n\nfunc Pinned() pinned { return pinned{} }\n",
	})
	const dispatch = "prog:packages/envoy/cmd/dispatch"
	reachWantSites(t, p, "github.com/sjawhar/envoy/bus.keys", dispatch, 14)
	if mark, ok := p.Pruned["(github.com/sjawhar/envoy/bus.pinned).exec"][dispatch]; ok {
		t.Errorf("pruned[exec][dispatch] = %+v, want none: dispatch runs exec's query through keys:12", mark)
	}
}

// A site two ifs close, each in a different visit, names both ifs: in one visit a is false, in
// the other b is, so neither alone closes it on every path. A line that also holds a row end the
// program runs gets no mark, since the join reads a mark by line.
func TestReachPlacementSitesTwoIfs(t *testing.T) {
	const bus = `package bus

import "database/sql"

func Run(db *sql.DB) { pick(db, false, true); pick(db, true, false) }

func pick(db *sql.DB, a, b bool) {
	if a {
		if b {
			db.Exec("select 1")
		}
	}
	if b { db.Exec("select 2") }; if a && b { db.Exec("select 3") }
}
`
	p := reachPlaceRows(t, map[string]string{
		".github/workflows/release.yaml":      reachReleaseShipsDispatch,
		"packages/envoy/go.mod":               reachEnvoyMod,
		"packages/envoy/bus/bus.go":           bus,
		"packages/envoy/cmd/dispatch/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() { bus.Run(nil) }\n",
	})
	const pick = "github.com/sjawhar/envoy/bus.pick"
	reachWantSites(t, p, pick, "prog:packages/envoy/cmd/dispatch", 10)
	mark := p.Pruned[pick]["prog:packages/envoy/cmd/dispatch"]
	for _, want := range []string{"its condition reads a, which is false on some paths here", "the if at packages/envoy/bus/bus.go:9 (in bus.pick): its condition reads b, which is false on some paths here", "on each path here one of these ifs closes"} {
		if !strings.Contains(mark.SettledWhy, want) {
			t.Errorf("pruned[pick][dispatch].settled_why = %q, want %q in it", mark.SettledWhy, want)
		}
	}
}

func reachWantSites(t *testing.T, p reachPlacement, symbol, program string, lines ...int) {
	t.Helper()
	mark, ok := p.Pruned[symbol][program]
	if !ok {
		t.Errorf("pruned[%s][%s]: no mark, want lines %v", symbol, program, lines)
		return
	}
	if !slices.Equal(mark.Lines, lines) || !mark.ProgramSettled || mark.SettledWhy == "" || mark.Branch.Line == 0 {
		t.Errorf("pruned[%s][%s] = %+v, want lines %v, program_settled true (the program runs the function), a settled_why and a branch", symbol, program, mark, lines)
	}
	if !slices.Contains(p.ByFunction[symbol], program) && !slices.Contains(p.TestOnlyByFunction[symbol], program) {
		t.Errorf("pruned[%s][%s] has lines, but no list names the program for the symbol", symbol, program)
	}
}
