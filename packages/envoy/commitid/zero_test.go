package commitid

import (
	"strings"
	"testing"
)

func TestZeroTakesNoOtherLengthOfZeros(t *testing.T) {
	t.Parallel()
	for digits := range 129 {
		zeros := strings.Repeat("0", digits)
		if got, want := Zero(zeros), digits == 40 || digits == 64; got != want {
			t.Errorf("Zero of %d zeros = %v, want %v", digits, got, want)
		}
		if Zero(zeros + "\n") {
			t.Errorf("Zero of %d zeros and a newline = true, want false", digits)
		}
	}
}
