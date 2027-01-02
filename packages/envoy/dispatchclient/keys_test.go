package dispatchclient

import "testing"

func TestDigestCanonicalCommandAndInput(t *testing.T) {
	t.Parallel()
	want := "eb494979b94a5527f29f1889c84568c0e6cb719c5c3791efaeaf219262ac651d"
	got, err := Digest("issue update", map[string]any{"label": "<x>", "n": 1.0, "file": []byte{255}})
	if err != nil || got != want {
		t.Errorf("digest %q, error %v, want %s", got, err, want)
	}
	differentCommand, err := Digest("issue create", map[string]any{"label": "<x>", "n": 1, "file": []byte{255}})
	if err != nil || differentCommand == got {
		t.Errorf("changing the command gave digest %q, error %v", differentCommand, err)
	}
}
