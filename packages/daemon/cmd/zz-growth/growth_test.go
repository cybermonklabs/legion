//go:build cgo

package main

import (
	"fmt"
	"os"
	"slices"
	"testing"
)

// TestGrowthAtRelease is a scratch run for INFRA-10310 PR 1 (not for merge): it scans the release
// that GROWTH_REF names and prints which nodes still grow in the late rounds of the fixed point.
func TestGrowthAtRelease(t *testing.T) {
	t.Chdir("../../../..")
	ref := os.Getenv("GROWTH_REF")
	if ref == "" {
		t.Fatal("GROWTH_REF is empty")
	}
	sources, err := releaseSources(ref)
	if err != nil {
		t.Fatalf("%s: %v", ref, err)
	}
	code, err := shippedSources(sources)
	if err != nil {
		t.Fatalf("%s: %v", ref, err)
	}
	s := code.summary
	fmt.Printf("SHIPPED %s mains=%d packages=%d files=%d images=%q unknown=%q\n", ref, len(s.Mains), s.Packages, s.Files, s.Images, s.Unknown)
	data := map[string]string{}
	for _, file := range code.embedded {
		data[file.path] = file.text
	}
	flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
	if err != nil {
		t.Fatalf("%s: %v", ref, err)
	}
	fmt.Printf("BOUND %s sinks=%d bounded=%q\n", ref, len(flow.sinks), flow.bounded)
	DebugWidenings()
	refused := 0
	for _, sink := range flow.sinks {
		var at []string
		for o := range sink.values.all() {
			if o.kind == unknownOrigin && o.text == widenedText {
				at = append(at, flow.program.position(o.pos))
			}
		}
		if len(at) > 0 {
			refused++
			slices.Sort(at)
			fmt.Printf("WIDENED-SINK %s exec=%v exempt=%q strings=%v\n", flow.program.position(sink.pos), sink.exec, sink.exempt, at)
		}
	}
	fmt.Printf("WIDENED-SINKS %d of %d\n", refused, len(flow.sinks))
}
