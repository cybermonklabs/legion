package secretstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// TestSettingsPrintAFieldOnlyAsTheirWordsLetThem: a field prints through the settings' Words, and
// settings no address answered (no Words) print none of it, for every store alike.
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
