package manifest

import (
	"encoding/json"
	"testing"
)

func TestQuintTestBackendDecodesNamedEvaluators(t *testing.T) {
	f := newFixture(t)
	config := f.model["quint"].(fields)
	f.valid(1)
	for _, backend := range []string{"rust", "typescript"} {
		config["test_backend"] = backend
		m := f.load().Models()[0]
		data, err := json.Marshal(m.Quint)
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ TestBackend string }
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.TestBackend != backend {
			t.Fatalf("decoded backend=%q, want %q", got.TestBackend, backend)
		}
	}
}

func TestQuintTestBackendRefusalNamesItsField(t *testing.T) {
	f := newFixture(t)
	config := f.model["quint"].(fields)
	for _, backend := range []any{"javascript", "tlc", "Rust", "", nil, 1, true} {
		config["test_backend"] = backend
		f.refused("quint.test_backend", "expected rust or typescript")
	}
}
