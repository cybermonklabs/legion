package claim

import "testing"

// TestIsProjectKeyAcceptsTheContractsKeys: a Dispatch project key is an uppercase letter and then 1
// to 9 uppercase letters or digits, the whole of it, as the contract's PROJECT_KEY_PATTERN writes
// it; any other word is no project key.
func TestIsProjectKeyAcceptsTheContractsKeys(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"CORE":        true,
		"A1":          true,
		"ABCDEFGHIJ":  true,
		"C":           false,
		"core":        false,
		"ABCDEFGHIJK": false,
		"1A":          false,
	} {
		if got := IsProjectKey(key); got != want {
			t.Errorf("IsProjectKey(%q) = %t, want %t", key, got, want)
		}
	}
}
