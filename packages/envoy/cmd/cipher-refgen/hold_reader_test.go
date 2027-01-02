package main

import (
	"slices"
	"testing"
)

func TestReadResponseReferenceFlattensSharedWireFields(t *testing.T) {
	root := writeTree(t, map[string]string{
		apiDir + "/read.go": `package api
import "github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
type readAnswer = natsholdwire.Read
`,
		envoyDir + "/natsholdwire/read.go": `package natsholdwire
// Row carries the stored row.
type Row struct {
// The generation verified by the client.
Gen int64 ` + "`json:\"gen\"`" + `
// The signed phase, not the effective phase.
Phase string ` + "`json:\"phase\"`" + `
}
// Effective carries the transaction's phase projection.
type Effective struct {
// The phase evaluated by the broker.
Phase string ` + "`json:\"effective_phase\"`" + `
}
// Read pairs the stored row with its transaction clock.
type Read struct {
Row
// Database time in the selected row's transaction.
Now string ` + "`json:\"now\"`" + `
Effective
}
`,
	})
	g, err := newGraph(root)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := g.localStruct("readAnswer")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := g.fields(ref)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, field := range fields {
		names = append(names, field.Name)
	}
	if !slices.Equal(names, []string{"gen", "phase", "now", "effective_phase"}) {
		t.Fatalf("shared wire response fields = %v, want flat stored, clock and effective fields", names)
	}
}
