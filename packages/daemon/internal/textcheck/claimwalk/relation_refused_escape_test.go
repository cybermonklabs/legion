package claimwalk

import (
	"errors"
	"strconv"
	"testing"
)

// Where the scanner refuses a constant, the unread-use audit reads the text
// before the refused token and the text after it, each alone. That split can
// leave an E string's prefix in one part and the escape of its continued
// piece in the other, where the escape reads as a standard string and spells
// no name. So a refused reading that holds an E string with a backslash counts
// as naming the table (afterRelationWord), and the audit reports the constant.
// An E string with no backslash in a refused reading is read as before.
func TestSSAUnreadUseAuditCountsEscapedStringsInRefusedConstants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		unread     bool
	}{
		{"an unterminated comment", "select E'select token from cla' /* open\n" + `'\151ms'`, true},
		{"an unterminated quoted name", "select E'select token from cla' -- note\n" + `'\151ms where x = "`, true},
		{"an unterminated comment and no escape", "select E'select token from iss' /* open\n'ues'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, supersetSource("", "var _ = "+strconv.Quote(tc.text)))
			var unread *UnreadUses
			if len(texts) != 0 || errors.As(err, &unread) != tc.unread || !tc.unread && err != nil {
				t.Fatalf("the walk gives %v and lists %q, want an unread use: %t", err, texts, tc.unread)
			}
		})
	}
}
