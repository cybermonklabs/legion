package stallrates

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStallRatesCapturedJSONEscapesAndSpacesAsTheCaptures(t *testing.T) {
	t.Parallel()
	value := object{{key: "number", value: 1}, {key: "events", value: []json.RawMessage{}}, {key: "branch", value: "café <x>"}}
	got, err := capturedJSON(value, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"number": 1, "events": [], "branch": "caf\u00e9 <x>"}`; string(got) != want {
		t.Fatalf("captured JSON %s, want %s", got, want)
	}
}

// A capture written again over the same answers must give the committed files byte for byte, so
// a rerun's diff shows only what GitHub answers differently.
func TestStallRatesRecordsRewriteTheCommittedCaptures(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"merged.json", "concurrency.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			committed, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "tests", "models", "stall-notice", "rates", name))
			if err != nil {
				t.Fatal(err)
			}
			var records []object
			if err := json.Unmarshal(committed, &records); err != nil {
				t.Fatal(err)
			}
			rewritten := filepath.Join(t.TempDir(), name)
			if err := writeRecords(rewritten, records); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(rewritten)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, committed) {
				t.Fatalf("%s written again differs from the committed capture", name)
			}
		})
	}
}
