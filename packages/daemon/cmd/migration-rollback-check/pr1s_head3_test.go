//go:build cgo

package main

import (
	"fmt"
	"go/types"
	"os"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"
)

var pr1sKinds = map[originKind]string{textOrigin: "text", unknownOrigin: "unknown", baseOrigin: "base", programOrigin: "program", outsideOrigin: "outside", listOrigin: "list", functionOrigin: "function", numberOrigin: "number"}

// TestPR1sToolchainSink is a scratch run for INFRA-10310 PR 1s (not for merge): it scans the daemon
// at PR 1s's base and head with the B checker and prints each os/exec call in
// internal/capabilities, internal/leakguard and internal/lookpath with the programs it can run.
func TestPR1sToolchainSink(t *testing.T) {
	t.Chdir("../../../..")
	for _, ref := range []string{"5e5f78677851c70c80f0eccbc45b2efb1aaf26f2"} {
		sources, err := releaseSources(ref)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		code, err := shippedSources(sources)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		data := map[string]string{}
		for _, file := range code.embedded {
			data[file.path] = file.text
		}
		stopProfile := startProfile(9 * time.Minute)
		flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		stopProfile()
		fmt.Printf("PR1S %s mains=%v packages=%d sinks=%d bounded=%q\n", ref[:8], code.summary.Mains, code.summary.Packages, len(flow.sinks), flow.bounded)
		found := 0
		for _, sink := range flow.sinks {
			at := flow.program.position(sink.pos)
			if !sink.exec || !(strings.Contains(at, "internal/capabilities/") || strings.Contains(at, "internal/leakguard/") || strings.Contains(at, "internal/lookpath/")) {
				continue
			}
			found++
			program := "?"
			var programs []string
			if len(sink.items) > 0 {
				program = types.ExprString(sink.items[0].expr)
				for _, o := range flow.eval(sink.items[0].expr, nil).sorted() {
					kind := pr1sKinds[o.kind]
					if kind == "" {
						kind = fmt.Sprint(o.kind)
					}
					programs = append(programs, fmt.Sprintf("%s:%q", kind, o.text))
				}
			}
			var unknowns []string
			for _, o := range sink.values.sorted() {
				if o.kind == unknownOrigin {
					unknowns = append(unknowns, o.text+" at "+flow.program.position(o.pos))
				}
			}
			fmt.Printf("PR1S %s sink %s psql=%v program=%s programs=[%s] unknowns=[%s]\n", ref[:8], at, sink.psql, program, strings.Join(programs, ", "), strings.Join(unknowns, " | "))
		}
		if found == 0 {
			t.Errorf("%s: found no os/exec call in capabilities, leakguard or lookpath", ref)
		}
	}
}

// startProfile writes a CPU profile of the next d to /tmp/cpu.prof (scratch, not for merge). The
// function it gives stops it early.
func startProfile(d time.Duration) func() {
	out, err := os.Create("/tmp/cpu.prof")
	if err != nil || pprof.StartCPUProfile(out) != nil {
		fmt.Println("PROFILE not started:", err)
		return func() {}
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			pprof.StopCPUProfile()
			_ = out.Close()
			debugPhase("profile stopped")
		})
	}
	time.AfterFunc(d, stop)
	return stop
}
