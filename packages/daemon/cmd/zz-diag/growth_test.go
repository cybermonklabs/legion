//go:build cgo

package main

import (
	"fmt"
	"os"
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
}
