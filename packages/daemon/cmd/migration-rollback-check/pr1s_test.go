//go:build cgo

package main

import (
	"fmt"
	"go/types"
	"strings"
	"testing"
)

var pr1sKinds = map[originKind]string{textOrigin: "text", unknownOrigin: "unknown", baseOrigin: "base", programOrigin: "program", outsideOrigin: "outside", listOrigin: "list", functionOrigin: "function", numberOrigin: "number"}

// TestPR1sToolchainSink is a scratch run for INFRA-10310 PR 1s (not for merge): it scans the daemon
// at PR 1s's base and head with the B checker and prints each os/exec call in
// internal/capabilities, internal/leakguard and internal/lookpath with the programs it can run.
func TestPR1sToolchainSink(t *testing.T) {
	t.Chdir("../../../..")
	for _, ref := range []string{"811cbb0b48b061d1e84f0eea5eb0be3add5546aa", "24c8b02ad8580fb4bfd9a5f1179de0d64c30a5de"} {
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
		flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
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
