package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"testing"
)

var update = flag.Bool("update", false, "write testdata/refusals.json from the broker's source instead of comparing with it")

// refusalsFile is what --refusals prints from the broker's source, committed: a reader outside
// the broker, such as Dispatch's test of its broker calls, reads this one file and so does not
// depend on every Go file the generator parses.
const refusalsFile = "testdata/refusals.json"

// TestTheCommittedRefusalsAreWhatTheSourcePrints holds refusalsFile to the broker's source, byte
// for byte, so a refusal the broker adds, renames or moves to another status fails here until the
// file is written again; -update writes it.
func TestTheCommittedRefusalsAreWhatTheSourcePrints(t *testing.T) {
	a, err := readAPI(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	var printed bytes.Buffer
	if err := writeRefusals(&printed, a); err != nil {
		t.Fatalf("write refusals: %v", err)
	}
	if *update {
		if err := os.WriteFile(refusalsFile, printed.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	committed, err := os.ReadFile(refusalsFile)
	if err != nil {
		t.Fatalf("read %s: %v", refusalsFile, err)
	}
	if !bytes.Equal(committed, printed.Bytes()) {
		t.Fatalf("%s is not what --refusals prints from the broker's source (%s); write it again with:\n"+
			"\tgo -C packages/envoy test ./cmd/cipher-refgen -run '^TestTheCommittedRefusalsAreWhatTheSourcePrints$' -update",
			refusalsFile, firstDifference(committed, printed.Bytes()))
	}
}

// firstDifference names the first line where the committed file and the printed refusals differ.
func firstDifference(committed, printed []byte) string {
	was, is := bytes.Split(committed, []byte("\n")), bytes.Split(printed, []byte("\n"))
	for i := 0; i < len(was) || i < len(is); i++ {
		var w, p []byte
		if i < len(was) {
			w = was[i]
		}
		if i < len(is) {
			p = is[i]
		}
		if !bytes.Equal(w, p) {
			return fmt.Sprintf("line %d: the file holds %q, the source prints %q", i+1, w, p)
		}
	}
	return "no line differs"
}
