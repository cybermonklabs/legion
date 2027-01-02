package bus

import (
	"strings"
	"testing"
)

func TestTheOverlapOfSplitPatternsIsThatOfTheirText(t *testing.T) {
	t.Parallel()
	patterns := []string{""}
	for begun := 0; begun < len(patterns); begun++ {
		if strings.Count(patterns[begun], ".") == 3 {
			continue
		}
		for _, token := range []string{"a", "ab", "*", ">"} {
			patterns = append(patterns, patterns[begun]+token+".")
		}
	}
	for i, pattern := range patterns {
		patterns[i] = strings.TrimSuffix(pattern, ".")
	}
	for _, a := range patterns {
		for _, b := range patterns {
			if split, whole := TokensOverlap(strings.Split(a, "."), strings.Split(b, ".")), subjectsOverlap(a, b); split != whole {
				t.Fatalf("%q and %q overlap as tokens: %t, as text: %t", a, b, split, whole)
			}
		}
	}
}
