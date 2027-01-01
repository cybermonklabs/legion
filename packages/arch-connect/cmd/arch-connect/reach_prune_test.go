package main

import (
	"reflect"
	"strings"
	"testing"
)

// A program does not run a function that its walk reaches only through a side of an if that no
// path there takes. by_function and test_only_by_function leave the pair out and pruned records
// it; the counts read only the pairs a program runs; and a start in such a function is no evidence
// that the started program is production.
func TestReachPlacementPruned(t *testing.T) {
	const bus = `package bus

import "os/exec"

func Run(mode string) {
	if mode == "spawn" {
		spawn()
	}
	if mode == "trace" {
		trace()
	}
	always()
}

func spawn() { _ = exec.Command("helper").Run() }

func trace() {}

func always() {}
`
	main := func(mode string) string {
		return "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() { bus.Run(\"" + mode + "\") }\n"
	}
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml":      reachReleaseShipsDispatch,
		"packages/envoy/go.mod":               reachEnvoyMod,
		"packages/envoy/bus/bus.go":           bus,
		"packages/envoy/cmd/dispatch/main.go": main("plain"),
		"packages/envoy/cmd/rig/main.go":      main("trace"),
		"packages/envoy/cmd/helper/main.go":   "package main\n\nfunc main() { work() }\n\nfunc work() {}\n",
	})
	const (
		pkg      = "github.com/sjawhar/envoy/bus."
		dispatch = "prog:packages/envoy/cmd/dispatch"
		rig      = "prog:packages/envoy/cmd/rig"
		helper   = "prog:packages/envoy/cmd/helper"
	)
	reachWantPlaced(t, p, pkg+"always", dispatch)
	reachWantPlaced(t, p, pkg+"spawn")
	reachWantPruned(t, p, pkg+"spawn", dispatch, rig)
	reachWantPlaced(t, p, pkg+"trace")
	reachWantPruned(t, p, pkg+"trace", dispatch)
	if got := p.TestOnlyByFunction[pkg+"trace"]; !reflect.DeepEqual(got, []string{rig}) {
		t.Errorf("test_only_by_function[trace] = %v, want rig, which runs it", got)
	}
	if got := p.TestOnlyByFunction[pkg+"spawn"]; got != nil {
		t.Errorf("test_only_by_function[spawn] = %v, want none: no program runs it", got)
	}
	if p.program(helper) != nil {
		t.Errorf("helper is a production program, but only code dispatch does not run starts it")
	}
	if n := p.notProduction(helper); n == nil || !strings.Contains(n.Why, "no release workflow or release image builds it") {
		t.Errorf("not_production[helper] = %+v, want it listed with its reason", n)
	}
	if c := p.Counts; c.InOne != 3 || c.InSeveral != 0 || c.Pruned != 3 {
		t.Errorf("counts = %+v, want in_one_program 3, in_several_programs 0, pruned_placements 3", c)
	}
}
