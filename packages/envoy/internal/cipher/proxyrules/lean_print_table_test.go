package proxyrules

//ci:reads packages/envoy/internal/cipher/proxyrules/lean/Airlock/PrintTable.lean TestThePrintTableIsStrconvIsPrint reads the table the Lean copy's goQuote reads and compares it with strconv.IsPrint

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// printTablePath is the Lean file that holds the code points strconv.IsPrint calls printable,
// which the Lean copy's goQuote reads to quote a string as fmt's %q does in Validate's and
// CheckKind's refusals.
const printTablePath = "lean/Airlock/PrintTable.lean"

var writePrintTable = flag.Bool("write-print-table", false, "write "+printTablePath+" from strconv.IsPrint of the Go that runs the test")

// printRanges is every code point strconv.IsPrint calls printable, as inclusive ranges in
// ascending order.
func printRanges() [][2]int {
	var ranges [][2]int
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if !strconv.IsPrint(r) {
			continue
		}
		if n := len(ranges); n > 0 && ranges[n-1][1] == int(r)-1 {
			ranges[n-1][1] = int(r)
		} else {
			ranges = append(ranges, [2]int{int(r), int(r)})
		}
	}
	return ranges
}

func printTableSource(ranges [][2]int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `/-!
# The code points Go's strconv.IsPrint calls printable

Generated from strconv.IsPrint of %s by
`+"`go test ./internal/cipher/proxyrules/ -run TestThePrintTableIsStrconvIsPrint -args -write-print-table`"+`;
the same test without the flag fails when this file and the Go that runs it disagree, so a Go
release that moves a code point fails the test until the file is written again.
-/
namespace Airlock

/-- Every code point strconv.IsPrint calls printable, as inclusive ranges in ascending order. -/
def printRanges : Array (Nat × Nat) := #[
`, runtime.Version())
	for i, r := range ranges {
		if i%8 == 0 {
			b.WriteString("  ")
		}
		fmt.Fprintf(&b, "(%d, %d)", r[0], r[1])
		switch {
		case i == len(ranges)-1:
			b.WriteString("]\n")
		case i%8 == 7:
			b.WriteString(",\n")
		default:
			b.WriteString(", ")
		}
	}
	b.WriteString("\nend Airlock\n")
	return b.String()
}

// TestThePrintTableIsStrconvIsPrint holds the table the Lean copy quotes by to strconv.IsPrint
// over every code point. It needs no Lean: it reads the file as text.
func TestThePrintTableIsStrconvIsPrint(t *testing.T) {
	want := printRanges()
	if *writePrintTable {
		if err := os.WriteFile(printTablePath, []byte(printTableSource(want)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src, err := os.ReadFile(printTablePath)
	if err != nil {
		t.Fatal(err)
	}
	var got [][2]int
	for _, m := range regexp.MustCompile(`\((\d+), (\d+)\)`).FindAllStringSubmatch(string(src), -1) {
		lo, _ := strconv.Atoi(m[1])
		hi, _ := strconv.Atoi(m[2])
		got = append(got, [2]int{lo, hi})
	}
	if len(got) == 0 {
		t.Fatalf("%s holds no range; it is unreadable rather than empty", printTablePath)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s holds %d ranges and strconv.IsPrint of %s gives %d, first difference at range %d; write it again with go test ./internal/cipher/proxyrules/ -run TestThePrintTableIsStrconvIsPrint -args -write-print-table",
			printTablePath, len(got), runtime.Version(), len(want), firstDifference(got, want))
	}
}

func firstDifference(a, b [][2]int) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}
