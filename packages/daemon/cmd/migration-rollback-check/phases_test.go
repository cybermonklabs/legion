//go:build cgo

package main

import (
	"fmt"
	"testing"
)

// TestScanPhases is a scratch diagnosis for INFRA-10310 PR 1 (not for merge).
func TestScanPhases(t *testing.T) {
	t.Chdir("../../../..")
	sources, err := releaseSources("refs/tags/legion-v41.29.0")
	if err != nil {
		t.Fatal(err)
	}
	code, err := shippedSources(sources)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]string{}
	for _, file := range code.embedded {
		data[file.path] = file.text
	}
	debugPhase("sources")
	flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("DONE rounds=%d frozen=%d bounded=%q\n", flow.number+1, len(flow.frozen), flow.bounded)
}
