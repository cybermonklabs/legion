// packages/envoy/internal/cipher/requests/purpose_test.go
package requests

import (
	"slices"
	"testing"
)

// TestNormalKeyResultReadsThePurposesFromTheSet: the machine's reading of a judge key's result
// (normalKeyResult) keeps a purpose of Purposes and takes a verdict only from an ordinary one with
// no error; a purpose outside the set is kept as none. A purpose added to the set is then kept as
// written and, being reserved (IsReserved), decides nothing, as a reserved one does.
func TestNormalKeyResultReadsThePurposesFromTheSet(t *testing.T) {
	// Not parallel: it adds a purpose to Purposes, a package variable every reader of a purpose reads.
	const added Purpose = "added-purpose"
	read := func(purpose string) (string, string) {
		return normalKeyResult(JudgeKeyResult{Model: "model-1", Purpose: purpose, Verdict: "grant"})
	}
	for _, p := range Purposes {
		verdict, purpose := read(string(p))
		want := "none"
		if p == PurposeOrdinary {
			want = "grant"
		}
		if verdict != want || purpose != string(p) || p.IsReserved() != (p != PurposeOrdinary) {
			t.Errorf("purpose %s reads as verdict %q, purpose %q, reserved %t; want %q, %q, reserved %t", p, verdict, purpose, p.IsReserved(), want, p, p != PurposeOrdinary)
		}
	}
	if verdict, purpose := read(string(added)); verdict != "none" || purpose != "" || added.Known() {
		t.Fatalf("a purpose outside the set reads as verdict %q, purpose %q, known %t; want none, no purpose, unknown", verdict, purpose, added.Known())
	}

	before := Purposes
	t.Cleanup(func() { Purposes = before })
	Purposes = append(slices.Clone(before), added)
	if verdict, purpose := read(string(added)); verdict != "none" || purpose != string(added) || !added.IsReserved() {
		t.Errorf("a purpose added to the set reads as verdict %q, purpose %q, reserved %t; want none, %q, reserved", verdict, purpose, added.IsReserved(), added)
	}
	if verdict, _ := read(string(PurposeOrdinary)); verdict != "grant" {
		t.Errorf("beside an added purpose an ordinary grant reads as %q; want grant", verdict)
	}
}
