// packages/envoy/internal/cipher/requests/purpose_test.go
package requests

import (
	"slices"
	"testing"
)

// TestNormalKeyResultReadsThePurposesFromTheSet: the machine's reading of a judge key's result
// (normalKeyResult) keeps a purpose of Purposes and takes a verdict only from an ordinary one with
// no error; a purpose outside the set is kept as none.
func TestNormalKeyResultReadsThePurposesFromTheSet(t *testing.T) {
	t.Parallel()
	const unlisted Purpose = "unlisted-purpose"
	read := func(purpose string) (string, string) {
		return normalKeyResult(JudgeKeyResult{Model: "model-1", Purpose: purpose, Verdict: "grant"})
	}
	for _, p := range Purposes() {
		verdict, purpose := read(string(p))
		want := "none"
		if p == PurposeOrdinary {
			want = "grant"
		}
		if verdict != want || purpose != string(p) || p.IsReserved() != (p != PurposeOrdinary) {
			t.Errorf("purpose %s reads as verdict %q, purpose %q, reserved %t; want %q, %q, reserved %t", p, verdict, purpose, p.IsReserved(), want, p, p != PurposeOrdinary)
		}
	}
	if verdict, purpose := read(string(unlisted)); verdict != "none" || purpose != "" || unlisted.Known() {
		t.Fatalf("a purpose outside the set reads as verdict %q, purpose %q, known %t; want none, no purpose, unknown", verdict, purpose, unlisted.Known())
	}
}

// TestPurposesIsACopyOfTheFixedSet: Purposes answers the three purposes, ordinary first, and a
// caller that writes to its answer changes nothing Known, IsReserved or a later Purposes reads.
func TestPurposesIsACopyOfTheFixedSet(t *testing.T) {
	t.Parallel()
	want := []Purpose{PurposeOrdinary, PurposeSeedApproval, PurposeRootPRApproval}
	got := Purposes()
	if !slices.Equal(got, want) {
		t.Fatalf("Purposes is %v; want %v", got, want)
	}
	const written Purpose = "written-purpose"
	got[0], got[1] = written, written
	if again := Purposes(); !slices.Equal(again, want) || !PurposeOrdinary.Known() || !PurposeSeedApproval.IsReserved() || written.Known() {
		t.Fatalf("after a caller wrote %s into its copy, Purposes is %v, ordinary known %t, seed-approval reserved %t, the written purpose known %t; want %v, true, true, false",
			written, again, PurposeOrdinary.Known(), PurposeSeedApproval.IsReserved(), written.Known(), want)
	}
}
