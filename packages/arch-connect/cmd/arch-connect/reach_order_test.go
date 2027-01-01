package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A mark's set_at cites the call that passes the constant, and two calls can pass the same one.
// The walk keeps the first visit's call, so which call that is must not depend on the order in
// which a Go map gives the walk its work: the functions referred to with one signature, the types
// an interface call can reach, the interface calls a type can answer, and the stores a load of a
// package variable reads. The placement is computed 64 more times from the same load, with the
// stores of each package variable in reverse order every second time, and its marks stay the same.
// A map can give two keys in the same order most times, hence so many runs.
func TestReachPlacementStableCitations(t *testing.T) {
	const bus = `package bus

func byValue(source int) {
	if source == 1 {
		valueOnly()
	}
}

func byType(source int) {
	if source == 1 {
		typeOnly()
	}
}

func byInvoke(source int) {
	if source == 1 {
		invokeOnly()
	}
}

func byGlobal(source int) {
	if source == 1 {
		globalOnly()
	}
}

func valueOnly()  {}
func typeOnly()   {}
func invokeOnly() {}
func globalOnly() {}

// Values of one signature, called through a value: the walk takes both at that call.
func first()  { byValue(0) }
func second() { byValue(0) }

func ViaValues() {
	for _, f := range []func(){first, second} {
		f()
	}
}

// Two types seen before the interface call that reaches both.
type marker interface{ mark() }

type one struct{}

type two struct{}

func (one) mark() { byType(0) }
func (two) mark() { byType(0) }

func ViaTypes() {
	for _, m := range []marker{one{}, two{}} {
		m.mark()
	}
}

// Two interface calls seen before the type that answers both.
type left interface{ l() }

type right interface{ r() }

type both struct{}

func (both) l() { byInvoke(0) }
func (both) r() { byInvoke(0) }

func callLeft(x left)   { x.l() }
func callRight(x right) { x.r() }
func makeBoth() left    { return both{} }

func ViaInvokes() {
	_ = makeBoth()
	callLeft(nil)
	callRight(nil)
}

// A package variable two initializers store to.
var hook func()

func init() { hook = firstHook }

func init() { hook = secondHook }

func firstHook()  { byGlobal(0) }
func secondHook() { byGlobal(0) }

func ViaGlobal() { hook() }

// Values of two signatures, both of which a call through a value in generic code can reach. The
// walk takes a function named in a static call as referred to as a value too, so byGeneric has a
// signature that the generic call does not match.
func byGeneric(source int, of string) {
	if source == 1 {
		genericOnly()
	}
}

func genericOnly() {}

func intHook(int)       { byGeneric(0, "int") }
func stringHook(string) { byGeneric(0, "string") }

var (
	intSink    func(int)    = intHook
	stringSink func(string) = stringHook
)

func callThrough[T any](f func(T)) {
	var zero T
	f(zero)
}

func ViaGeneric() { callThrough(func(int) {}) }
`
	main := func(call string) string {
		return "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() {\n\tbus." + call + "()\n}\n"
	}
	root, worlds := reachWorlds(t, map[string]string{
		".github/workflows/release.yaml":     strings.ReplaceAll(reachReleaseShipsDispatch, "./cmd/dispatch", "./cmd/values ./cmd/types ./cmd/invokes ./cmd/globals ./cmd/generic"),
		"packages/envoy/go.mod":              reachEnvoyMod,
		"packages/envoy/bus/bus.go":          bus,
		"packages/envoy/cmd/values/main.go":  main("ViaValues"),
		"packages/envoy/cmd/types/main.go":   main("ViaTypes"),
		"packages/envoy/cmd/invokes/main.go": main("ViaInvokes"),
		"packages/envoy/cmd/globals/main.go": main("ViaGlobal"),
		"packages/envoy/cmd/generic/main.go": main("ViaGeneric"),
	})
	const pkg = "github.com/sjawhar/envoy/bus."
	place := func() reachPlacement {
		p, err := reachCompute(document{Commit: "0123456789abcdef0123456789abcdef01234567"}, worlds...).placement(root)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	marks := func(p reachPlacement) string {
		data, err := json.Marshal(struct {
			ByFunction map[string][]string
			Pruned     map[string]map[string]reachUnsettled
		}{p.ByFunction, p.Pruned})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	want := place()
	for fn, program := range map[string]string{"valueOnly": "values", "typeOnly": "types", "invokeOnly": "invokes", "globalOnly": "globals", "genericOnly": "generic"} {
		mark, ok := want.Pruned[pkg+fn]["prog:packages/envoy/cmd/"+program]
		if !ok || mark.SetAt == nil || !strings.Contains(mark.SettledWhy, "passes it") {
			t.Errorf("%s in %s: mark %+v (%v), want one that cites the call passing 0", fn, program, mark, ok)
		}
	}
	for run := range 64 {
		if run%2 == 0 {
			for _, w := range worlds {
				for _, stores := range w.globals {
					slices.Reverse(stores)
				}
			}
		}
		if got := place(); marks(got) != marks(want) {
			for symbol, byProgram := range got.Pruned {
				for id, mark := range byProgram {
					if was := want.Pruned[symbol][id]; mark.SettledWhy != was.SettledWhy {
						t.Errorf("run %d: %s in %s: %q, first %q", run, symbol, id, mark.SettledWhy, was.SettledWhy)
					}
				}
			}
			if !t.Failed() {
				t.Errorf("run %d: the placement differs from the first", run)
			}
			return
		}
	}
}
