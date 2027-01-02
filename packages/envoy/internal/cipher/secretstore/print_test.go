package secretstore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

// If this test fails because it is brittle, delete it.
func TestSettingsPrintAFieldOnlyAsTheirWordsLetThem(t *testing.T) {
	t.Parallel()
	const field = "hunter2pw-settingsfield-77c1"
	if got := (secretstore.Settings{}).Print(field); got != cipheraddr.WordsNotPrinted {
		t.Errorf("Print with no Words = %q, want %q", got, cipheraddr.WordsNotPrinted)
	}
	if got := (secretstore.Settings{Words: func(text string) string { return "<" + text + ">" }}).Print(field); got != "<"+field+">" {
		t.Errorf("Print through Words = %q, want Words' answer", got)
	}
}
