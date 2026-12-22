package leancopy

import (
	"fmt"
	"testing"
	"unicode"
)

// runeSpan is how many runes one call of the copy answers.
const runeSpan = 4096

// compareRunes has the copy answer every rune, 0 to unicode.MaxRune, in spans, under kind, and
// returns the first rune whose answer is not Go's unicode.ToLower, unicode.ToUpper,
// unicode.SimpleFold and unicode.IsSpace, with how many runes were compared.
func compareRunes(kind uint32) (int, error) {
	compared := 0
	for start := rune(0); start <= unicode.MaxRune; start += runeSpan {
		count := min(runeSpan, unicode.MaxRune+1-start)
		b, err := Judge.RoundTrip(kind, EncodeRuneSpan(int64(start), int64(count)))
		if err != nil {
			return compared, err
		}
		answers, err := DecodeRuneAnswers(b)
		if err != nil {
			return compared, err
		}
		if len(answers) != int(count) {
			return compared, fmt.Errorf("the copy answered %d runes from %U, want %d", len(answers), start, count)
		}
		for i, got := range answers {
			r := start + rune(i)
			want := RuneAnswer{Lower: int64(unicode.ToLower(r)), Upper: int64(unicode.ToUpper(r)),
				Fold: int64(unicode.SimpleFold(r)), Space: unicode.IsSpace(r)}
			if got != want {
				return compared, fmt.Errorf("rune %U: the copy answers %+v, Go %+v", r, got, want)
			}
			compared++
		}
	}
	return compared, nil
}

// TestRunesAgreeWithLean holds the copy's toLower, toUpper, simpleFold and isSpace equal to Go's on
// every rune. The copy's strings.EqualFold walks simpleFold's orbits for at most foldOrbit steps,
// which TestUnicodeTablesCurrent holds to the longest orbit of Go's unicode.SimpleFold.
func TestRunesAgreeWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	compared, err := compareRunes(JudgeRunes)
	if err != nil {
		t.Fatal(err)
	}
	if compared != unicode.MaxRune+1 {
		t.Fatalf("compared %d runes, want every one of %d", compared, unicode.MaxRune+1)
	}
	t.Logf("compared %d runes", compared)
}

// The comparison over a lower case table whose run of Cyrillic capitals is moved one rune
// (Cores/Close/Faults/BrokenTable.lean) fails at its first rune, so the comparison can fail.
func TestRunesAgreeWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	requireLean(t)
	t.Run("broken_lower_table", func(t *testing.T) {
		_, err := compareRunes(JudgeRunesBrokenTable)
		if err == nil {
			t.Fatal("the rune comparison passed a lower case table with one run broken")
		}
		if want := "rune U+0410:"; len(err.Error()) < len(want) || err.Error()[:len(want)] != want {
			t.Fatalf("the rune comparison failed as %q, want it to fail at U+0410", err)
		}
	})
}
