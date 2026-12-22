package leancopy

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// leanProject is the Lake project of the cores' Lean copies, from this package's directory.
const leanProject = "../../core/lean"

var update = flag.Bool("update", false, "rewrite the Lean copy's Unicode tables (unicodeTablesFile) from Go's unicode package")

// unicodeTablesFile is the Lean module of Go's case and space tables, from this package's
// directory: the close core's copy of strings.EqualFold, strings.ToLower and strings.TrimSpace
// reads them (Cores/Close/Strings.lean).
var unicodeTablesFile = filepath.Join(leanProject, "Cores", "Close", "UnicodeTables.lean")

// TestUnicodeTablesCurrent holds the Lean tables to what Go's unicode package answers today, so a
// Go release that moves a case mapping fails here until the tables are written again (-update).
// TestLean_runes then holds the Lean functions over them to Go's on every rune.
func TestUnicodeTablesCurrent(t *testing.T) {
	want := renderUnicodeTables()
	if *update {
		if err := os.WriteFile(unicodeTablesFile, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(unicodeTablesFile)
	if err != nil {
		t.Fatalf("UNKNOWN: the Lean tables could not be read, so nothing was compared: %v", err)
	}
	if string(got) != want {
		t.Fatalf("%s is not what Go's unicode tables (Unicode %s) give: run go test ./internal/record/leancopy -run TestUnicodeTablesCurrent -update", unicodeTablesFile, unicode.Version)
	}
}

// caseRun is one run of a rune map: each rune of first..last a whole number of strides past first
// maps to itself plus delta.
type caseRun struct {
	first, last, stride rune
	delta               int64
}

// caseRuns is the runs of every rune that m maps to another rune, in rune order. A run takes the
// next mapped rune while its delta is the run's and it is one stride past the run's last, the first
// two runes of a run setting its stride to 1 or 2, as Go's own CaseRanges group upper and lower
// case pairs.
func caseRuns(m func(rune) rune) []caseRun {
	var runs []caseRun
	for r := rune(0); r <= unicode.MaxRune; r++ {
		to := m(r)
		if to == r {
			continue
		}
		delta := int64(to) - int64(r)
		if n := len(runs); n > 0 {
			last := &runs[n-1]
			switch {
			case last.first == last.last && last.delta == delta && (r-last.last == 1 || r-last.last == 2):
				last.stride, last.last = r-last.last, r
				continue
			case last.first != last.last && last.delta == delta && r-last.last == last.stride:
				last.last = r
				continue
			}
		}
		runs = append(runs, caseRun{first: r, last: r, stride: 1, delta: delta})
	}
	return runs
}

// foldOrbit is the most runes any orbit of unicode.SimpleFold holds.
func foldOrbit() int {
	longest := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		n := 1
		for x := unicode.SimpleFold(r); x != r; x = unicode.SimpleFold(x) {
			n++
		}
		longest = max(longest, n)
	}
	return longest
}

func renderRuns(b *strings.Builder, name, doc string, runs []caseRun) {
	fmt.Fprintf(b, "/-- %s -/\ndef %s : Array Run := #[\n", doc, name)
	for i, run := range runs {
		sep := ","
		if i == len(runs)-1 {
			sep = ""
		}
		fmt.Fprintf(b, "  ⟨%d, %d, %d, %d⟩%s\n", run.first, run.last, run.stride, run.delta, sep)
	}
	b.WriteString("]\n\n")
}

// caseFold is unicode.SimpleFold's rule outside its orbits of three runes or more: a rune's lower
// case where that is another rune, and its upper case otherwise.
func caseFold(r rune) rune {
	if l := unicode.ToLower(r); l != r {
		return l
	}
	return unicode.ToUpper(r)
}

// renderUnicodeTables is the Lean module of Go's tables: the runs of unicode.ToLower and of
// unicode.ToUpper, each rune whose unicode.SimpleFold is not caseFold's answer (the orbits Go's
// caseOrbit lists), the longest fold orbit, and every rune unicode.IsSpace answers true of.
func renderUnicodeTables() string {
	var b strings.Builder
	fmt.Fprintf(&b, `/-!
# Close.UnicodeTables: Go's case and space tables, Unicode %s

Written by TestUnicodeTablesCurrent (internal/record/leancopy) from Go's unicode package; do not
edit it. Go test ./internal/record/leancopy -run TestUnicodeTablesCurrent -update writes it again.
-/

namespace Close.Unicode

/-- A run of a rune map: each rune of first..last a whole number of strides past first maps to
itself plus delta. -/
structure Run where
  first : Nat
  last : Nat
  stride : Nat
  delta : Int

`, unicode.Version)
	renderRuns(&b, "lowerRuns", "The runes `unicode.ToLower` changes.", caseRuns(unicode.ToLower))
	renderRuns(&b, "upperRuns", "The runes `unicode.ToUpper` changes.", caseRuns(unicode.ToUpper))
	var orbits []string
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if f := unicode.SimpleFold(r); f != caseFold(r) {
			orbits = append(orbits, fmt.Sprintf("(%d, %d)", r, f))
		}
	}
	fmt.Fprintf(&b, "/-- Each rune whose `unicode.SimpleFold` is not its lower case, or else its upper case, with its\n`SimpleFold`, in rune order. -/\ndef orbits : Array (Nat × Nat) := #[\n  %s]\n\n",
		strings.Join(orbits, ",\n  "))
	fmt.Fprintf(&b, "/-- The most runes an orbit of `unicode.SimpleFold` holds. -/\ndef foldOrbit : Nat := %d\n\n", foldOrbit())
	var spaces []string
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			spaces = append(spaces, fmt.Sprint(r))
		}
	}
	fmt.Fprintf(&b, "/-- Each rune `unicode.IsSpace` answers true of. -/\ndef spaces : Array Nat := #[%s]\n\n", strings.Join(spaces, ", "))
	b.WriteString("end Close.Unicode\n")
	return b.String()
}
