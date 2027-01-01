package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A function that a program reaches only through a side of an if that its callers close with a
// constant (also when the parameter is passed on through more calls, negated, compared, or
// captured by a closure that no code lets write it) stays listed in that program and is marked
// not settled there, with the if and the call that passes the constant. A function shared by both
// paths is settled in a program that takes the open side; a run-time value settles every side; a
// program of another module, whose calls reach the shared code by its body, is held to the same;
// a function reached with no such if stays settled.
func TestReachPlacementConstantBranches(t *testing.T) {
	const bus = `package bus

import "os"

type Client struct{ hooks []func() }

func Connect() *Client { return newClient(false, "plain") }

func ConnectOwning() *Client { return newClient(true, "watch") }

func ConnectWith(owns bool) *Client { return newClient(owns, "plain") }

// patient is known only at run time, so every way of newClient is read. Each closure captures the
// parameters: one called through a value, one called at once, one handed out as a value.
var patient = len(os.Args) > 2

func newClient(owns bool, mode string) *Client {
	switch {
	case patient:
		return retry(func() *Client { return start(owns, 3, mode) })
	case len(os.Args) > 3:
		return patientStart(owns, mode)
	case len(os.Args) > 4:
		return func() *Client { return start(owns, 1, mode) }()
	case len(os.Args) > 5:
		return keep(func() *Client { return start(owns, 4, mode) })
	}
	return start(owns, 3, mode)
}

// patientStart uses its parameters only in the closure.
func patientStart(owns bool, mode string) *Client {
	return retry(func() *Client { return start(owns, 2, mode) })
}

func retry(attempt func() *Client) *Client { return attempt() }

func keep(f any) *Client { return f.(func() *Client)() }

// ConnectLater's constant does not hold: a closure writes the captured parameter.
func ConnectLater() *Client { return later(false) }

func later(owns bool) *Client {
	claim := func() { owns = true }
	claim()
	return start(owns, 3, "plain")
}

// ConnectEarly's closure reads the captured variable before its one store of the parameter.
func ConnectEarly() *Client { return early(true) }

func early(owns bool) *Client {
	var mine bool
	read := func() *Client { return start(mine, 3, "plain") }
	first := read()
	mine = owns
	_ = read()
	return first
}

// ConnectAgain's constant does not hold: the captured parameter is stored again, with another
// parameter.
func ConnectAgain() *Client { return again(false, true) }

func again(owns, other bool) *Client {
	read := func() *Client { return start(owns, 3, "plain") }
	owns = other
	return read()
}

func start(owns bool, tries int, mode string) *Client {
	c := &Client{}
	c.install(owns, true)
	show(1)
	if owns {
		c.hooks = append(c.hooks, c.ensureOn)
		c.install(true, false)
		show("owned")
	} else {
		readSubjects()
	}
	if !owns && tries > 0 {
		readAgain()
	}
	watchIf("watch" == mode)
	quiet := !owns
	if quiet {
		beQuiet()
	}
	return c
}

func (c *Client) install(ensure, dialed bool) {
	if c != nil {
		if ensure {
			ensureStream()
		}
	}
	if dialed {
		markDialed()
	}
}

func (c *Client) ensureOn() { ensureStream() }

// verbose is a constant: code behind it never runs.
const verbose = false

func ensureStream() {
	defineStream()
	if verbose {
		trace()
	}
}

func trace() {}

// show has an instance every program runs and one only the owning side runs.
func show[T any](v T) { _ = v }

func defineStream() {}

func readSubjects() {}

func readAgain() {}

// watchIf gets the comparison's result, so the call that passes "plain" is where its constant
// comes from.
func watchIf(on bool) {
	if on {
		watch()
	}
}

func watch() {}

func beQuiet() {}

func markDialed() {}
`
	main := func(call string) string {
		return "package main\n\nimport (\n\t\"os\"\n\n\t\"github.com/sjawhar/envoy/bus\"\n)\n\nfunc main() {\n\t_ = os.Args\n\t_ = " + call + "\n}\n"
	}
	release := strings.ReplaceAll(reachReleaseShipsDispatch, "./cmd/dispatch", "./cmd/dispatch ./cmd/listener ./cmd/tool ./cmd/both ./cmd/later ./cmd/early ./cmd/again") +
		"      - run: go build ./cmd/envoy-infra\n        working-directory: packages/envoy/infra\n"
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml":               release,
		"packages/envoy/go.mod":                        reachEnvoyMod,
		"packages/envoy/bus/bus.go":                    bus,
		"packages/envoy/cmd/dispatch/main.go":          main("bus.Connect()"),
		"packages/envoy/cmd/listener/main.go":          main("bus.ConnectOwning()"),
		"packages/envoy/cmd/tool/main.go":              main(`bus.ConnectWith(len(os.Args) > 1)`),
		"packages/envoy/cmd/both/main.go":              main("[]*bus.Client{bus.Connect(), bus.ConnectOwning()}"),
		"packages/envoy/cmd/later/main.go":             main("bus.ConnectLater()"),
		"packages/envoy/cmd/early/main.go":             main("bus.ConnectEarly()"),
		"packages/envoy/cmd/again/main.go":             main("bus.ConnectAgain()"),
		"packages/envoy/cmd/rig/main.go":               main("bus.Connect()"),
		"packages/envoy/infra/go.mod":                  "module github.com/sjawhar/envoy/infra\n\ngo 1.27.3\n\nrequire github.com/sjawhar/envoy v0.0.0\n\nreplace github.com/sjawhar/envoy => ../\n",
		"packages/envoy/infra/cmd/envoy-infra/main.go": main("bus.ConnectWith(false)"),
	})
	const (
		again    = "prog:packages/envoy/cmd/again"
		both     = "prog:packages/envoy/cmd/both"
		dispatch = "prog:packages/envoy/cmd/dispatch"
		early    = "prog:packages/envoy/cmd/early"
		later    = "prog:packages/envoy/cmd/later"
		listener = "prog:packages/envoy/cmd/listener"
		tool     = "prog:packages/envoy/cmd/tool"
		infra    = "prog:packages/envoy/infra/cmd/envoy-infra"
		rig      = "prog:packages/envoy/cmd/rig"
		pkg      = "github.com/sjawhar/envoy/bus."
	)
	if p.program(infra) == nil {
		t.Fatalf("no program %s; programs %+v, not loaded %+v", infra, p.Programs, p.NotLoaded)
	}
	all := []string{again, both, dispatch, early, later, listener, tool, infra}
	reachWantPlaced(t, p, pkg+"ensureStream", reachMinus(all, dispatch, infra)...)
	reachWantPruned(t, p, pkg+"ensureStream", dispatch, infra, rig)
	reachWantPlaced(t, p, pkg+"defineStream", reachMinus(all, dispatch, infra)...)
	reachWantPruned(t, p, pkg+"defineStream", dispatch, infra, rig)
	for _, fn := range []string{"readSubjects", "readAgain", "beQuiet"} {
		reachWantPlaced(t, p, pkg+fn, reachMinus(all, listener)...)
		reachWantPruned(t, p, pkg+fn, listener)
	}
	reachWantPlaced(t, p, pkg+"watch", both, listener)
	reachWantPruned(t, p, pkg+"watch", again, dispatch, early, later, tool, infra, rig)
	reachWantPlaced(t, p, pkg+"trace")
	reachWantPruned(t, p, pkg+"trace", append(slices.Clone(all), rig)...)
	if got := p.TestOnlyByFunction[pkg+"trace"]; got != nil {
		t.Errorf("test_only_by_function[trace] = %v, want none: rig does not run it either", got)
	}
	reachWantPruned(t, p, pkg+"show")
	reachWantPlaced(t, p, pkg+"show[string]", reachMinus(all, dispatch, infra)...)
	reachWantPruned(t, p, pkg+"show[string]", dispatch, infra, rig)
	reachWantPlaced(t, p, pkg+"markDialed", all...)
	reachWantPruned(t, p, pkg+"markDialed")
	reachWantPlaced(t, p, "(*"+pkg+"Client).install", all...)
	reachWantPruned(t, p, "(*"+pkg+"Client).install")

	line := func(text string) int {
		for i, l := range strings.Split(bus, "\n") {
			if strings.HasPrefix(l, text) {
				return i + 1
			}
		}
		t.Fatalf("fixture lacks %q", text)
		return 0
	}
	mark := p.Pruned[pkg+"ensureStream"][dispatch]
	wantWhy := fmt.Sprintf("runs in this program only through a side of the if at packages/envoy/bus/bus.go:%d (in (*bus.Client).install) that no path here takes: its condition reads ensure, which is false on every path here, as bus.Connect passes it (packages/envoy/bus/bus.go:%d)", line("\t\tif ensure {"), line("func Connect()"))
	if mark.SettledWhy != wantWhy {
		t.Errorf("settled_why = %q, want %q", mark.SettledWhy, wantWhy)
	}
	if mark.Branch != (reachFileLine{"packages/envoy/bus/bus.go", line("\t\tif ensure {")}) {
		t.Errorf("branch = %+v, want bus.go:%d", mark.Branch, line("\t\tif ensure {"))
	}
	if mark.SetAt == nil || *mark.SetAt != (reachFileLine{"packages/envoy/bus/bus.go", line("func Connect()")}) {
		t.Errorf("set_at = %+v, want bus.go:%d", mark.SetAt, line("func Connect()"))
	}
	if at := p.Pruned[pkg+"ensureStream"][infra].SetAt; at == nil || at.File != "packages/envoy/infra/cmd/envoy-infra/main.go" {
		t.Errorf("envoy-infra's set_at = %+v, want its main.go, which passes false", at)
	}
	if got := p.Pruned[pkg+"readAgain"][listener].Branch; got != (reachFileLine{"packages/envoy/bus/bus.go", line("\tif !owns && tries > 0 {")}) {
		t.Errorf("readAgain's branch = %+v, want bus.go:%d", got, line("\tif !owns && tries > 0 {"))
	}
	if at := p.Pruned[pkg+"watch"][dispatch].SetAt; at == nil || *at != (reachFileLine{"packages/envoy/bus/bus.go", line("func Connect()")}) {
		t.Errorf("watch's set_at in dispatch = %+v, want bus.go:%d, where bus.Connect passes \"plain\"", at, line("func Connect()"))
	}
	if got := p.Pruned[pkg+"trace"][listener].SetAt; got != nil {
		t.Errorf("trace's set_at = %+v, want none: no call passes the constant", got)
	}
	if got := p.Counts.Pruned; got != 28 {
		t.Errorf("counts.pruned_placements = %d, want 28", got)
	}
}

func reachWantPruned(t *testing.T, p reachPlacement, symbol string, want ...string) {
	t.Helper()
	marks := p.Pruned[symbol]
	got := make([]string, 0, len(marks))
	for id, mark := range marks {
		got = append(got, id)
		if mark.ProgramSettled || mark.SettledWhy == "" || mark.Branch.File == "" || mark.Branch.Line == 0 {
			t.Errorf("pruned[%s][%s] = %+v, want program_settled false, a settled_why and a branch", symbol, id, mark)
		}
		if slices.Contains(p.ByFunction[symbol], id) || slices.Contains(p.TestOnlyByFunction[symbol], id) {
			t.Errorf("pruned[%s][%s]: by_function or test_only_by_function still lists the program", symbol, id)
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("pruned[%s] = %v, want %v", symbol, got, want)
	}
}

func reachMinus(all []string, drop ...string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(id string) bool { return slices.Contains(drop, id) })
}
