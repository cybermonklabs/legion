package shimwire

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Truncation must keep UTF-8 valid and preserve the original count on a second cut.
func TestACutReasonIsCutNoFurther(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"one byte past the bound", strings.Repeat("a", MaxAnswerErrorBytes+1)},
		{"a command failure far past the bound", "Command failed (exit 1): jj log\n" + strings.Repeat("jj could not read the working copy. ", 300) + "\nRemove the lock."},
		{"three-byte characters", strings.Repeat("€", MaxAnswerErrorBytes)},
		{"four-byte characters", strings.Repeat("𝄞", MaxAnswerErrorBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			once := CutAnswerError(tc.reason)
			if len(once) > MaxAnswerErrorBytes || !utf8.ValidString(once) {
				t.Errorf("CutAnswerError of %d bytes is %d bytes (valid UTF-8 %t), want at most %d valid UTF-8 bytes", len(tc.reason), len(once), utf8.ValidString(once), MaxAnswerErrorBytes)
			}
			if twice := CutAnswerError(once); twice != once {
				t.Errorf("CutAnswerError of its own %d bytes is %d bytes, want those same bytes", len(once), len(twice))
			}
		})
	}
}
